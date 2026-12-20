package cookies

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	// StoneAge is how long tombstones are retained (30 days, in seconds).
	StoneAge int64 = 30 * 86400
	// StoneCount is the maximum number of newest tombstones retained before advancing Floor.
	StoneCount = 1000
)

// StoreErrorKind distinguishes bad/refused requests from internal store failures.
type StoreErrorKind uint8

const (
	// StoreErrorBad indicates an invalid or policy-refused request.
	StoreErrorBad StoreErrorKind = iota + 1
	// StoreErrorFailed indicates a vault, persistence, or internal store error.
	StoreErrorFailed
)

// StoreError explains why a CookieStore operation failed. Never carries a cookie value.
type StoreError struct {
	Kind    StoreErrorKind
	Message string
}

func (e StoreError) Error() string {
	return e.Message
}

func badStoreError(msg string) StoreError {
	return StoreError{Kind: StoreErrorBad, Message: msg}
}

// CookieTarget identifies one cookie within a domain by name and path (never its value).
type CookieTarget struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// MachineState stores what the owner configured for a paired client and what it last reported.
type MachineState struct {
	Role     Role          `json:"role"`
	Browser  *Browser      `json:"browser"`
	Consent  Consent       `json:"consent"`
	Browsers []Browser     `json:"browsers"`
	LastPush *int64        `json:"last_push"`
	LastSync *int64        `json:"last_sync"`
	Applied  uint64        `json:"applied"`
	Sink     *SinkStatus   `json:"sink"`
	Source   *SourceStatus `json:"source,omitempty"`
}

// DomainEntry holds metadata for one domain in the cookie store (never cookie values).
type DomainEntry struct {
	Cookies    []CookieMeta `json:"cookies"`
	Source     string       `json:"source"`
	Updated    int64        `json:"updated"`
	Generation uint64       `json:"generation"`
}

// Seen tracks which source machines observed cookies for a domain and how many.
type Seen struct {
	By       map[string]uint32 `json:"by"`
	First    int64             `json:"first"`
	Last     int64             `json:"last"`
	Reviewed bool              `json:"reviewed"`
}

// Stone is a timestamped removal record sinks still need to hear of.
type Stone struct {
	Generation uint64    `json:"generation"`
	At         int64     `json:"at"`
	What       Tombstone `json:"what"`
}

// CookieIndex is the cookie store's metadata index (index.json). Never holds cookie values.
type CookieIndex struct {
	Generation uint64                  `json:"generation"`
	Policy     Policy                  `json:"policy"`
	Machines   map[string]MachineState `json:"machines"`
	Domains    map[string]DomainEntry  `json:"domains"`
	Seen       map[string]Seen         `json:"seen"`
	Tombstones []Stone                 `json:"tombstones"`
	Floor      uint64                  `json:"floor"`
}

// NewCookieIndex returns an initialized empty CookieIndex.
func NewCookieIndex() CookieIndex {
	return CookieIndex{
		Policy: Policy{
			Mode:    ModeAllowlist,
			Rules:   []Rule{},
			Revoked: []CookieKey{},
		},
		Machines:   make(map[string]MachineState),
		Domains:    make(map[string]DomainEntry),
		Seen:       make(map[string]Seen),
		Tombstones: []Stone{},
	}
}

func (idx *CookieIndex) ensureMaps() {
	if idx.Machines == nil {
		idx.Machines = make(map[string]MachineState)
	}
	if idx.Domains == nil {
		idx.Domains = make(map[string]DomainEntry)
	}
	if idx.Seen == nil {
		idx.Seen = make(map[string]Seen)
	}
	if idx.Policy.Mode == "" {
		idx.Policy.Mode = ModeAllowlist
	}
	if idx.Policy.Rules == nil {
		idx.Policy.Rules = []Rule{}
	}
	if idx.Policy.Revoked == nil {
		idx.Policy.Revoked = []CookieKey{}
	}
	if idx.Tombstones == nil {
		idx.Tombstones = []Stone{}
	}
}

func cloneIndex(idx CookieIndex) CookieIndex {
	out := NewCookieIndex()
	out.Generation = idx.Generation
	out.Floor = idx.Floor
	out.Policy = Policy{
		Mode:    idx.Policy.EffectiveMode(),
		Rules:   slices.Clone(idx.Policy.Rules),
		Revoked: slices.Clone(idx.Policy.Revoked),
		Version: idx.Policy.Version,
	}
	if out.Policy.Rules == nil {
		out.Policy.Rules = []Rule{}
	}
	if out.Policy.Revoked == nil {
		out.Policy.Revoked = []CookieKey{}
	}
	for k, m := range idx.Machines {
		mc := m
		mc.Browsers = slices.Clone(m.Browsers)
		if m.Browser != nil {
			b := *m.Browser
			mc.Browser = &b
		}
		if m.LastPush != nil {
			v := *m.LastPush
			mc.LastPush = &v
		}
		if m.LastSync != nil {
			v := *m.LastSync
			mc.LastSync = &v
		}
		if m.Sink != nil {
			s := *m.Sink
			if s.InjectedAt != nil {
				v := *s.InjectedAt
				s.InjectedAt = &v
			}
			if s.CDPPort != nil {
				v := *s.CDPPort
				s.CDPPort = &v
			}
			mc.Sink = &s
		}
		if m.Source != nil {
			s := *m.Source
			if s.KeyringIssue != nil {
				v := *s.KeyringIssue
				s.KeyringIssue = &v
			}
			if s.ReadAt != nil {
				v := *s.ReadAt
				s.ReadAt = &v
			}
			mc.Source = &s
		}
		out.Machines[k] = mc
	}
	for k, d := range idx.Domains {
		dc := d
		dc.Cookies = make([]CookieMeta, len(d.Cookies))
		for i, c := range d.Cookies {
			cc := c
			if c.Expires != nil {
				v := *c.Expires
				cc.Expires = &v
			}
			dc.Cookies[i] = cc
		}
		out.Domains[k] = dc
	}
	for k, s := range idx.Seen {
		sc := s
		sc.By = maps.Clone(s.By)
		out.Seen[k] = sc
	}
	out.Tombstones = slices.Clone(idx.Tombstones)
	if out.Tombstones == nil {
		out.Tombstones = []Stone{}
	}
	return out
}

// NormalizeSiteInput normalizes a domain or pasted website URL
// ("https://github.com/settings" -> "github.com").
func NormalizeSiteInput(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	for _, prefix := range []string{"https://", "http://", "HTTPS://", "HTTP://"} {
		if rest, ok := strings.CutPrefix(s, prefix); ok {
			s = rest
			break
		}
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		host := s[:i]
		port := s[i+1:]
		if port != "" && isAllDigits(port) {
			s = host
		}
	}
	return NormalizeDomain(s)
}

// StripWWW strips a leading "www." when a parent domain remains behind it
// ("www.example.com" -> "example.com", while "www.com" stays "www.com").
func StripWWW(domain string) string {
	if rest, ok := strings.CutPrefix(domain, "www."); ok && strings.Contains(rest, ".") {
		return rest
	}
	return domain
}

// PolicyAnswer builds what GET /api/cookies/policy answers client.
func (idx *CookieIndex) PolicyAnswer(client string, enabled bool, hardBlockHosts, hardBlockNames []string) PolicyAnswer {
	m := idx.Machines[client]
	role := RoleOff
	if enabled {
		role = m.Role
		if role == "" {
			role = RoleOff
		}
	}
	var browserCopy *Browser
	if m.Browser != nil {
		b := *m.Browser
		browserCopy = &b
	}
	return PolicyAnswer{
		Protocol: Protocol,
		Enabled:  enabled,
		Role:     role,
		Browser:  browserCopy,
		Policy: Policy{
			Mode:    idx.Policy.EffectiveMode(),
			Rules:   slices.Clone(idx.Policy.Rules),
			Revoked: slices.Clone(idx.Policy.Revoked),
			Version: idx.Policy.Version,
		},
		HardBlockHosts: slices.Clone(hardBlockHosts),
		HardBlockNames: slices.Clone(hardBlockNames),
	}
}

// BumpGeneration increments Generation by one and returns the new value.
func (idx *CookieIndex) BumpGeneration() uint64 {
	idx.Generation++
	return idx.Generation
}

// BumpPolicy increments Policy.Version by one.
func (idx *CookieIndex) BumpPolicy() {
	idx.Policy.Version++
}

// PushTombstone appends a tombstone at the current Generation.
func (idx *CookieIndex) PushTombstone(at int64, what Tombstone) {
	idx.Tombstones = append(idx.Tombstones, Stone{
		Generation: idx.Generation,
		At:         at,
		What:       what,
	})
}

// PruneTombstones drops tombstones older than StoneAge or beyond the newest StoneCount,
// advancing Floor to the highest pruned generation.
func (idx *CookieIndex) PruneTombstones(now int64) {
	cut := max(len(idx.Tombstones)-StoneCount, 0)
	floor := idx.Floor
	kept := make([]Stone, 0, len(idx.Tombstones))
	for i, s := range idx.Tombstones {
		if i < cut || now-s.At > StoneAge {
			if s.Generation > floor {
				floor = s.Generation
			}
		} else {
			kept = append(kept, s)
		}
	}
	idx.Tombstones = kept
	idx.Floor = floor
}

// SetRule replaces or inserts the policy rule for pattern and keeps rules sorted.
func (idx *CookieIndex) SetRule(pattern string, verdict Verdict) {
	filtered := idx.Policy.Rules[:0]
	for _, r := range idx.Policy.Rules {
		norm, err := NormalizeDomain(strings.TrimPrefix(r.Pattern, "*."))
		if err == nil && norm == pattern {
			continue
		}
		filtered = append(filtered, r)
	}
	filtered = append(filtered, Rule{Pattern: pattern, Verdict: verdict})
	slices.SortFunc(filtered, func(a, b Rule) int {
		return cmp.Compare(a.Pattern, b.Pattern)
	})
	idx.Policy.Rules = filtered
}

// MarkReviewed marks every seen domain matched by pattern as reviewed.
func (idx *CookieIndex) MarkReviewed(pattern string) {
	for d, s := range idx.Seen {
		if RuleMatches(pattern, d) {
			s.Reviewed = true
			idx.Seen[d] = s
		}
	}
}

// PruneSeenForPolicy drops any seen entry the current policy forbids observing.
// Returns true if any entry was removed.
func (idx *CookieIndex) PruneSeenForPolicy(hardBlockHosts []string) bool {
	before := len(idx.Seen)
	for d := range idx.Seen {
		if !idx.Policy.MayObserve(d, hardBlockHosts) {
			delete(idx.Seen, d)
		}
	}
	return len(idx.Seen) != before
}

// ApplyKeep performs the pure index mutation for CookieStore.Keep.
func (idx *CookieIndex) ApplyKeep(domain string, cookie *CookieTarget, hardBlockHosts []string) error {
	idx.ensureMaps()
	norm, err := NormalizeSiteInput(domain)
	if err != nil {
		return badStoreError(err.Error())
	}
	if cookie == nil {
		norm = StripWWW(norm)
	}
	for _, h := range hardBlockHosts {
		if RuleMatches(h, norm) {
			return badStoreError("That is this hub's own address: its cookies never sync.")
		}
	}
	if cookie != nil {
		kept := idx.Policy.Revoked[:0]
		for _, k := range idx.Policy.Revoked {
			if k.Domain == norm && k.Name == cookie.Name && k.Path == cookie.Path {
				continue
			}
			kept = append(kept, k)
		}
		idx.Policy.Revoked = kept
		if idx.Policy.DomainStatus(norm, hardBlockHosts) != StatusKept {
			idx.SetRule(norm, VerdictKeep)
		}
	} else {
		idx.SetRule(norm, VerdictKeep)
	}
	idx.MarkReviewed(norm)
	idx.BumpPolicy()
	idx.BumpGeneration()
	return nil
}

// ApplyOn performs the pure index mutation for CookieStore.On.
func (idx *CookieIndex) ApplyOn(hardBlockHosts []string) {
	idx.ensureMaps()
	idx.BumpGeneration()
	idx.BumpPolicy()
	idx.PruneSeenForPolicy(hardBlockHosts)
}

// CookieStore is the hexagonal metadata and policy store port for cookie sync.
// Implementations never accept or return raw cookie values through this port.
type CookieStore interface {
	Index() (CookieIndex, error)
	HubHost() string
	HardBlockHosts() []string
	PolicyAnswer(client string, enabled bool) (PolicyAnswer, error)
	Keep(domain string, cookie *CookieTarget) error
	Revoke(domain string, cookie *CookieTarget) error
	Remove(domain string) (bool, error)
	RevokeAll() (int, error)
	SetRole(client string, role Role, browser *Browser) error
	SetMode(mode Mode) error
	On() error
	Off() error
}

// MemoryCookieStore is a pure, thread-safe in-memory CookieStore fake (zero I/O,
// zero cookie values) for contract tests and decoupled domain verification.
type MemoryCookieStore struct {
	mu             sync.Mutex
	index          CookieIndex
	hardBlockHosts []string
	hardBlockNames []string
	now            atomic.Int64
}

// NewMemoryCookieStore creates an empty in-memory CookieStore with explicit hard blocks.
func NewMemoryCookieStore(hardBlockHosts, hardBlockNames []string) *MemoryCookieStore {
	s := &MemoryCookieStore{
		index:          NewCookieIndex(),
		hardBlockHosts: slices.Clone(hardBlockHosts),
		hardBlockNames: slices.Clone(hardBlockNames),
	}
	s.now.Store(1_000_000)
	return s
}

// NewMemoryCookieStoreWithHubHost creates an empty store hard-blocking hubHost and __Host-mixtape.
func NewMemoryCookieStoreWithHubHost(hubHost string) *MemoryCookieStore {
	var hosts []string
	if hubHost != "" {
		hosts = []string{hubHost}
	}
	return NewMemoryCookieStore(hosts, []string{"__Host-mixtape"})
}

// SetNow sets the deterministic Unix timestamp clock used for tombstones and updates.
func (s *MemoryCookieStore) SetNow(now int64) {
	s.now.Store(now)
}

// SeedDomain seeds a metadata-only DomainEntry for contract testing.
func (s *MemoryCookieStore) SeedDomain(domain string, entry DomainEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.index.ensureMaps()
	s.index.Domains[domain] = entry
}

// SeedSeen seeds a Seen entry for contract testing.
func (s *MemoryCookieStore) SeedSeen(domain string, seen Seen) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.index.ensureMaps()
	s.index.Seen[domain] = seen
}

func purgeWhere(idx *CookieIndex, now int64, drop func(domain string, entry DomainEntry) bool) int {
	gone := make([]string, 0)
	for d, e := range idx.Domains {
		if drop(d, e) {
			gone = append(gone, d)
		}
	}
	slices.Sort(gone)
	for _, d := range gone {
		delete(idx.Domains, d)
		idx.PushTombstone(now, NewTombstoneDomain(d))
	}
	return len(gone)
}

// Index returns a deep snapshot of the metadata index.
func (s *MemoryCookieStore) Index() (CookieIndex, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneIndex(s.index), nil
}

// HubHost returns the hub's own hard-blocked host (empty if unset).
func (s *MemoryCookieStore) HubHost() string {
	if len(s.hardBlockHosts) == 0 {
		return ""
	}
	return s.hardBlockHosts[0]
}

// HardBlockHosts returns a copy of all hard-blocked hosts.
func (s *MemoryCookieStore) HardBlockHosts() []string {
	return slices.Clone(s.hardBlockHosts)
}

// PolicyAnswer builds the policy answer for client.
func (s *MemoryCookieStore) PolicyAnswer(client string, enabled bool) (PolicyAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.index.PolicyAnswer(client, enabled, s.hardBlockHosts, s.hardBlockNames), nil
}

// Keep keeps a domain or un-revokes one specific cookie.
func (s *MemoryCookieStore) Keep(domain string, cookie *CookieTarget) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.index.ApplyKeep(domain, cookie, s.hardBlockHosts)
}

// Revoke revokes a domain (purging stored bundles) or one specific cookie.
func (s *MemoryCookieStore) Revoke(domain string, cookie *CookieTarget) error {
	raw, err := NormalizeSiteInput(domain)
	if err != nil {
		return badStoreError(err.Error())
	}
	targetDomain := raw
	if cookie == nil {
		targetDomain = StripWWW(raw)
	}
	now := s.now.Load()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.index.ensureMaps()
	s.index.BumpGeneration()
	s.index.BumpPolicy()

	if cookie != nil {
		key := CookieKey{Domain: targetDomain, Name: cookie.Name, Path: cookie.Path}
		if !slices.Contains(s.index.Policy.Revoked, key) {
			s.index.Policy.Revoked = append(s.index.Policy.Revoked, key)
			slices.SortFunc(s.index.Policy.Revoked, CookieKey.Compare)
		}
		if entry, exists := s.index.Domains[targetDomain]; exists {
			remaining := entry.Cookies[:0]
			for _, m := range entry.Cookies {
				if m.CookieKey != key {
					remaining = append(remaining, m)
				}
			}
			if len(remaining) == 0 {
				delete(s.index.Domains, targetDomain)
				s.index.PushTombstone(now, NewTombstoneDomain(targetDomain))
			} else {
				entry.Cookies = remaining
				entry.Generation = s.index.Generation
				entry.Updated = now
				s.index.Domains[targetDomain] = entry
			}
		}
		s.index.PushTombstone(now, NewTombstoneCookie(key))
	} else {
		if raw != targetDomain {
			filtered := s.index.Policy.Rules[:0]
			for _, r := range s.index.Policy.Rules {
				norm, normErr := NormalizeDomain(strings.TrimPrefix(r.Pattern, "*."))
				if normErr == nil && norm == raw {
					continue
				}
				filtered = append(filtered, r)
			}
			s.index.Policy.Rules = filtered
		}
		s.index.SetRule(targetDomain, VerdictRevoke)
		purgeWhere(&s.index, now, func(d string, _ DomainEntry) bool {
			return RuleMatches(targetDomain, d)
		})
		s.index.MarkReviewed(targetDomain)
	}
	s.index.PruneSeenForPolicy(s.hardBlockHosts)
	s.index.PruneTombstones(now)
	return nil
}

// Remove deletes explicit rules and per-cookie revocations for domain, purging any
// stored domains no longer kept. Returns true if anything changed.
func (s *MemoryCookieStore) Remove(domain string) (bool, error) {
	exact, err := NormalizeSiteInput(domain)
	if err != nil {
		return false, badStoreError(err.Error())
	}
	now := s.now.Load()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.index.ensureMaps()

	has := func(d string) bool {
		for _, r := range s.index.Policy.Rules {
			if r.Pattern == d {
				return true
			}
		}
		for _, k := range s.index.Policy.Revoked {
			if k.Domain == d {
				return true
			}
		}
		_, ok := s.index.Domains[d]
		return ok
	}

	targetDomain := exact
	if !has(exact) {
		stripped := StripWWW(exact)
		if !has(stripped) {
			return false, nil
		}
		targetDomain = stripped
	}

	keptRules := s.index.Policy.Rules[:0]
	for _, r := range s.index.Policy.Rules {
		if r.Pattern != targetDomain {
			keptRules = append(keptRules, r)
		}
	}
	s.index.Policy.Rules = keptRules

	keptRevoked := s.index.Policy.Revoked[:0]
	for _, k := range s.index.Policy.Revoked {
		if k.Domain != targetDomain {
			keptRevoked = append(keptRevoked, k)
		}
	}
	s.index.Policy.Revoked = keptRevoked

	s.index.MarkReviewed(targetDomain)
	s.index.BumpGeneration()
	s.index.BumpPolicy()

	policySnapshot := s.index.Policy
	purgeWhere(&s.index, now, func(d string, _ DomainEntry) bool {
		return RuleMatches(targetDomain, d) && policySnapshot.DomainStatus(d, s.hardBlockHosts) != StatusKept
	})
	s.index.PruneSeenForPolicy(s.hardBlockHosts)
	s.index.PruneTombstones(now)
	return true, nil
}

// RevokeAll purges all stored domains, converts all keep rules to revoke, resets to
// Allowlist mode, and emits TombstoneAll.
func (s *MemoryCookieStore) RevokeAll() (int, error) {
	now := s.now.Load()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.index.ensureMaps()
	s.index.BumpGeneration()
	s.index.BumpPolicy()
	n := len(s.index.Domains)
	clear(s.index.Domains)
	s.index.PushTombstone(now, NewTombstoneAll())
	s.index.Policy.Mode = ModeAllowlist
	for i := range s.index.Policy.Rules {
		s.index.Policy.Rules[i].Verdict = VerdictRevoke
	}
	s.index.PruneSeenForPolicy(s.hardBlockHosts)
	s.index.PruneTombstones(now)
	return n, nil
}

// SetRole sets a paired machine's role and optional source browser.
func (s *MemoryCookieStore) SetRole(client string, role Role, browser *Browser) error {
	now := s.now.Load()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.index.ensureMaps()
	m := s.index.Machines[client]
	m.Role = role
	if browser != nil {
		b := *browser
		m.Browser = &b
	} else {
		m.Browser = nil
	}
	if !role.Sinks() {
		m.Sink = nil
	}
	s.index.Machines[client] = m
	s.index.BumpGeneration()
	s.index.BumpPolicy()
	if !role.Sources() {
		purgeWhere(&s.index, now, func(_ string, e DomainEntry) bool {
			return e.Source == client
		})
	}
	s.index.PruneTombstones(now)
	return nil
}

// SetMode switches between Allowlist and Blocklist modes.
func (s *MemoryCookieStore) SetMode(mode Mode) error {
	now := s.now.Load()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.index.ensureMaps()
	s.index.Policy.Mode = mode
	s.index.BumpGeneration()
	s.index.BumpPolicy()
	if mode == ModeAllowlist {
		policySnapshot := s.index.Policy
		purgeWhere(&s.index, now, func(d string, _ DomainEntry) bool {
			return policySnapshot.DomainStatus(d, s.hardBlockHosts) != StatusKept
		})
		s.index.PruneSeenForPolicy(s.hardBlockHosts)
	}
	s.index.PruneTombstones(now)
	return nil
}

// On advances generation and policy version and prunes disallowed seen entries.
func (s *MemoryCookieStore) On() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.index.ApplyOn(s.hardBlockHosts)
	return nil
}

// Off clears stored domains, resets all machine roles to Off, clears sink state,
// and emits TombstoneAll while preserving policy rules.
func (s *MemoryCookieStore) Off() error {
	now := s.now.Load()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.index.ensureMaps()
	s.index.BumpGeneration()
	s.index.BumpPolicy()
	clear(s.index.Domains)
	s.index.PushTombstone(now, NewTombstoneAll())
	for k, m := range s.index.Machines {
		m.Role = RoleOff
		m.Sink = nil
		s.index.Machines[k] = m
	}
	s.index.PruneSeenForPolicy(s.hardBlockHosts)
	s.index.PruneTombstones(now)
	return nil
}

// IsBadStoreError reports whether err is a StoreError with Kind == StoreErrorBad.
func IsBadStoreError(err error) bool {
	var se StoreError
	return errors.As(err, &se) && se.Kind == StoreErrorBad
}
