package hubapi

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	seenThrottleSecs = 60
)

// Client represents one paired machine/user account persisted in clients.json.
type Client struct {
	ID              string          `json:"id"`
	Machine         string          `json:"machine"`
	User            string          `json:"user"`
	TokenHash       string          `json:"token_hash"`
	Paired          uint64          `json:"paired"`
	LastSeen        *uint64         `json:"last_seen"`
	Report          *catalog.Report `json:"report"`
	ClientVersion   *string         `json:"client_version,omitempty"`
	ProtocolVersion *uint32         `json:"protocol_version,omitempty"`
	savedSeen       *uint64
}

// NeedsNewerClient reports whether the client's reported protocol is behind the
// hub's current protocol version.
func (c Client) NeedsNewerClient() bool {
	if c.ProtocolVersion == nil {
		return true
	}
	return *c.ProtocolVersion < catalog.ProtocolVersion
}

// ClientBuild carries the mxtp version and protocol version extracted from request headers.
type ClientBuild struct {
	Version  *string
	Protocol *uint32
}

// ClientBuildOf parses User-Agent and X-Mixtape-Protocol headers.
func ClientBuildOf(h http.Header) ClientBuild {
	var b ClientBuild
	ua := h.Get("User-Agent")
	if rest, ok := strings.CutPrefix(ua, "mxtp/"); ok {
		if v, vok := parseVersionText(rest); vok {
			b.Version = &v
		}
	} else if rest, ok := strings.CutPrefix(ua, "mixtaped/"); ok {
		if v, vok := parseVersionText(rest); vok {
			b.Version = &v
		}
	}
	if raw := strings.TrimSpace(h.Get(catalog.ProtocolHeader)); raw != "" {
		if n, err := strconv.ParseUint(raw, 10, 32); err == nil {
			v := uint32(n)
			b.Protocol = &v
		}
	}
	return b
}

func parseVersionText(raw string) (string, bool) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return "", false
	}
	v := fields[0]
	if len(v) == 0 || len(v) > 32 || v[0] < '0' || v[0] > '9' {
		return "", false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		ok := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '.' || c == '-' || c == '+'
		if !ok {
			return "", false
		}
	}
	return v, true
}

// Paired holds the one-time token issued when pairing a machine. Its String and
// GoString methods redact Token using value receivers so it never leaks to logs.
type Paired struct {
	ID      string
	Token   string
	Machine string
}

// String redacts Token.
func (p Paired) String() string {
	return fmt.Sprintf("Paired{ID:%s, Machine:%s, Token:[REDACTED]}", p.ID, p.Machine)
}

// GoString redacts Token.
func (p Paired) GoString() string {
	return p.String()
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// sha256Hex16 returns the lowercase 32-character hex prefix of SHA-256(s)
// (first 16 bytes), matching Rust's mixtape_fs::edit::content_hash.
func sha256Hex16(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}

// matchTokenHash compares storedHash against both the 32-char Rust content_hash
// and legacy 64-char full SHA-256 hex digest in constant time, failing closed
// for empty or unexpected lengths.
func matchTokenHash(storedHash, hash32, hash64 string) bool {
	switch len(storedHash) {
	case 32:
		return webauth.SameSecret(storedHash, hash32)
	case 64:
		return webauth.SameSecret(storedHash, hash64)
	default:
		return false
	}
}

func plausibleClientToken(tok string) bool {
	if len(tok) != 64 {
		return false
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func freeMachineName(list []Client, machine, user string) string {
	taken := func(name string) bool {
		for _, c := range list {
			if c.User == user && strings.EqualFold(c.Machine, name) {
				return true
			}
		}
		return false
	}
	if !taken(machine) {
		return machine
	}
	for n := 2; n <= 10000; n++ {
		suffix := fmt.Sprintf("-%d", n)
		maxBase := 64 - len(suffix)
		base := machine
		if len(base) > maxBase {
			base = base[:maxBase]
		}
		candidate := strings.TrimRight(base, "-") + suffix
		if !taken(candidate) {
			return candidate
		}
	}
	return machine
}

func sanitizeClientReport(rep catalog.Report) catalog.Report {
	seenHooks := map[kernel.HarnessKind]int{}
	seenMCP := map[kernel.HarnessKind]int{}
	seenSubs := map[kernel.HarnessKind]int{}
	seenInstr := map[kernel.HarnessKind]int{}

	for i := range rep.Harnesses {
		h := &rep.Harnesses[i]
		remHooks := catalog.MaxOutsideHooksPerHarness - seenHooks[h.Kind]
		if remHooks < 0 {
			remHooks = 0
		}
		cleanHooks := make([]catalog.OutsideHookSummary, 0, min(len(h.HooksOutside), remHooks))
		for _, hk := range h.HooksOutside {
			if len(cleanHooks) >= remHooks {
				break
			}
			cleanHooks = append(cleanHooks, catalog.SanitizeOutsideHook(hk))
		}
		seenHooks[h.Kind] += len(cleanHooks)
		h.HooksOutside = cleanHooks

		remMCP := catalog.MaxOutsideMCPPerHarness - seenMCP[h.Kind]
		if remMCP < 0 {
			remMCP = 0
		}
		cleanMCP := make([]catalog.OutsideMCPReport, 0, min(len(h.MCPOutside), remMCP))
		for _, m := range h.MCPOutside {
			if len(cleanMCP) >= remMCP {
				break
			}
			if cleaned, ok := catalog.SanitizeOutsideMCP(m); ok {
				cleanMCP = append(cleanMCP, cleaned)
			}
		}
		seenMCP[h.Kind] += len(cleanMCP)
		h.MCPOutside = cleanMCP

		remSubs := catalog.MaxOutsideSubagentsPerHarness - seenSubs[h.Kind]
		if remSubs < 0 {
			remSubs = 0
		}
		cleanSubs := make([]catalog.OutsideSubagentSummary, 0, min(len(h.SubagentsOutside), remSubs))
		for _, sb := range h.SubagentsOutside {
			if len(cleanSubs) >= remSubs {
				break
			}
			if cleaned, ok := catalog.SanitizeOutsideSubagent(sb); ok {
				cleanSubs = append(cleanSubs, cleaned)
			}
		}
		seenSubs[h.Kind] += len(cleanSubs)
		h.SubagentsOutside = cleanSubs

		remInstr := catalog.MaxOutsideInstructionsPerHarness - seenInstr[h.Kind]
		if remInstr < 0 {
			remInstr = 0
		}
		cleanInstr := make([]catalog.OutsideInstructionSummary, 0, min(len(h.InstructionsOutside), remInstr))
		for _, ins := range h.InstructionsOutside {
			if len(cleanInstr) >= remInstr {
				break
			}
			if cleaned, ok := catalog.SanitizeOutsideInstruction(ins); ok {
				cleanInstr = append(cleanInstr, cleaned)
			}
		}
		seenInstr[h.Kind] += len(cleanInstr)
		h.InstructionsOutside = cleanInstr
	}

	cleanOutside := make([]catalog.OutsideSkill, 0, min(len(rep.Outside), catalog.MaxOutsideSkills))
	for _, sk := range rep.Outside {
		if len(cleanOutside) >= catalog.MaxOutsideSkills {
			break
		}
		if cleaned, ok := catalog.SanitizeOutsideSkill(sk); ok {
			cleanOutside = append(cleanOutside, cleaned)
		}
	}
	rep.Outside = cleanOutside
	rep.MissingRequires = catalog.SanitizeMissingRequires(rep.MissingRequires)

	cleanMem := make([]catalog.OutsideMemorySummary, 0, min(len(rep.MemoryOutside), catalog.MaxOutsideMemory))
	for _, m := range rep.MemoryOutside {
		if len(cleanMem) >= catalog.MaxOutsideMemory {
			break
		}
		if cleaned, ok := catalog.SanitizeOutsideMemory(m); ok {
			cleanMem = append(cleanMem, cleaned)
		}
	}
	rep.MemoryOutside = cleanMem
	rep.CookieDomainsDiscovered = cookies.SanitizeDiscoveredCookieDomains(rep.CookieDomainsDiscovered)
	rep.AgentsDiscovered = coreagents.SanitizeDiscoveredAgents(rep.AgentsDiscovered)
	return rep
}

func sameClientReport(a, b catalog.Report) bool {
	a.At = 0
	b.At = 0
	return reflect.DeepEqual(a, b)
}

// Clients manages paired machine credentials and last reports in `<stateDir>/clients.json`.
type Clients struct {
	file *webauth.JSONFile
	mu   sync.Mutex
	list []Client
	wake *webauth.Wake
}

// OpenClients opens `<stateDir>/clients.json`.
func OpenClients(stateDir string) *Clients {
	file := webauth.NewJSONFile(filepath.Join(stateDir, "clients.json"))
	var list []Client
	file.LoadOptional(&list)
	for i := range list {
		if list[i].LastSeen != nil {
			v := *list[i].LastSeen
			list[i].savedSeen = &v
		}
	}
	return &Clients{file: file, list: list}
}

// WithWake wires wake stream notifications when clients are removed or replaced.
func (c *Clients) WithWake(w *webauth.Wake) *Clients {
	c.wake = w
	return c
}

func (c *Clients) notifyGone(ids []string) {
	if c.wake == nil {
		return
	}
	for _, id := range ids {
		c.wake.Unpaired(id)
	}
}

func (c *Clients) saveLocked() error {
	if err := c.file.Save(c.list); err != nil {
		return err
	}
	for i := range c.list {
		if c.list[i].LastSeen != nil {
			v := *c.list[i].LastSeen
			c.list[i].savedSeen = &v
		} else {
			c.list[i].savedSeen = nil
		}
	}
	return nil
}

// Pair registers a machine login, returning its one-time token and assigned machine name.
func (c *Clients) Pair(machine, user, replaces string) (Paired, error) {
	cleanMachine := cleanControl(machine, 64)
	cleanUser := cleanControl(user, 64)
	if cleanMachine == "" || cleanUser == "" {
		return Paired{}, errors.New("machine and user are required")
	}
	token, err := randomHex(32)
	if err != nil {
		return Paired{}, err
	}
	idHex, err := randomHex(8)
	if err != nil {
		return Paired{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	var gone []string
	if plausibleClientToken(replaces) {
		oldHash32 := sha256Hex16(replaces)
		oldHash64 := sha256HexString(replaces)
		kept := c.list[:0]
		for _, cl := range c.list {
			if matchTokenHash(cl.TokenHash, oldHash32, oldHash64) {
				gone = append(gone, cl.ID)
				continue
			}
			kept = append(kept, cl)
		}
		c.list = kept
	}
	assigned := freeMachineName(c.list, cleanMachine, cleanUser)
	c.list = append(c.list, Client{
		ID:        idHex,
		Machine:   assigned,
		User:      cleanUser,
		TokenHash: sha256Hex16(token),
		Paired:    nowUnix(),
	})
	if err := c.saveLocked(); err != nil {
		return Paired{}, err
	}
	c.notifyGone(gone)
	return Paired{ID: idHex, Token: token, Machine: assigned}, nil
}

// Authenticate validates an `Authorization: Bearer <token>` header in constant time.
func (c *Clients) Authenticate(h http.Header) (Client, bool) {
	tok, ok := bearerFromHeader(h)
	if !ok || !plausibleClientToken(tok) {
		return Client{}, false
	}
	hash32 := sha256Hex16(tok)
	hash64 := sha256HexString(tok)
	c.mu.Lock()
	defer c.mu.Unlock()
	var matched *Client
	for i := range c.list {
		if matchTokenHash(c.list[i].TokenHash, hash32, hash64) {
			cp := c.list[i]
			matched = &cp
		}
	}
	if matched == nil {
		return Client{}, false
	}
	return *matched, true
}

// Record updates last_seen, build version/protocol, and optional report,
// throttling idle heartbeats to at most one disk write per 60 seconds.
func (c *Clients) Record(id string, report *catalog.Report, build ClientBuild) (bool, error) {
	return c.recordAt(id, report, build, nowUnix())
}

func (c *Clients) recordAt(id string, report *catalog.Report, build ClientBuild, now uint64) (bool, error) {
	var sanitized *catalog.Report
	if report != nil {
		cp := sanitizeClientReport(*report)
		sanitized = &cp
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	idx := -1
	for i := range c.list {
		if c.list[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false, errors.New("unknown client")
	}
	cl := &c.list[idx]
	news := false
	if sanitized != nil {
		if cl.Report == nil || !sameClientReport(*cl.Report, *sanitized) {
			news = true
		}
	}
	heard := build
	if sanitized != nil {
		if sanitized.ClientVersion != nil {
			if v, ok := parseVersionText(*sanitized.ClientVersion); ok {
				heard.Version = &v
			}
		}
		if sanitized.ProtocolVersion != nil {
			v := *sanitized.ProtocolVersion
			heard.Protocol = &v
		}
	}
	if heard.Version != nil {
		versionChanged := cl.ClientVersion == nil || *cl.ClientVersion != *heard.Version
		protoChanged := (cl.ProtocolVersion == nil) != (heard.Protocol == nil) ||
			(cl.ProtocolVersion != nil && heard.Protocol != nil && *cl.ProtocolVersion != *heard.Protocol)
		if versionChanged || protoChanged {
			cl.ClientVersion = heard.Version
			cl.ProtocolVersion = heard.Protocol
			news = true
		}
	}
	nowCopy := now
	cl.LastSeen = &nowCopy
	if sanitized != nil {
		cl.Report = sanitized
	}
	recent := cl.savedSeen != nil && now >= *cl.savedSeen && (now-*cl.savedSeen) < seenThrottleSecs
	if !news && recent {
		return false, nil
	}
	if err := c.saveLocked(); err != nil {
		return false, err
	}
	return news, nil
}

// ClearCookieDomainsDiscovered clears all discovered browser cookie domains
// from persisted client reports when Cookie Sync is turned off.
func (c *Clients) ClearCookieDomainsDiscovered() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	changed := false
	for i := range c.list {
		if c.list[i].Report != nil && len(c.list[i].Report.CookieDomainsDiscovered) > 0 {
			c.list[i].Report.CookieDomainsDiscovered = nil
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return c.saveLocked()
}

// Remove unpairs client id and terminates any open wake stream for it.
func (c *Clients) Remove(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := c.list[:0]
	for _, cl := range c.list {
		if cl.ID != id {
			kept = append(kept, cl)
		}
	}
	c.list = kept
	if err := c.saveLocked(); err != nil {
		return err
	}
	c.notifyGone([]string{id})
	return nil
}

// RemoveMachine unpairs all clients matching machine (ASCII case-insensitive).
func (c *Clients) RemoveMachine(machine string) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var gone []string
	kept := c.list[:0]
	for _, cl := range c.list {
		if strings.EqualFold(cl.Machine, machine) {
			gone = append(gone, cl.ID)
			continue
		}
		kept = append(kept, cl)
	}
	c.list = kept
	if len(gone) > 0 {
		if err := c.saveLocked(); err != nil {
			return 0, err
		}
		c.notifyGone(gone)
	}
	return len(gone), nil
}

// List returns a snapshot copy of all paired clients.
func (c *Clients) List() []Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Client, len(c.list))
	copy(out, c.list)
	return out
}

// Knows reports whether client id is currently paired.
func (c *Clients) Knows(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, cl := range c.list {
		if cl.ID == id {
			return true
		}
	}
	return false
}

// ValidateMachineName validates a hostname-style machine label.
func ValidateMachineName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("type a machine name, such as laptop")
	}
	if len(name) > 64 {
		return "", errors.New("machine names can be at most 64 characters")
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlnum {
			return "", fmt.Errorf("%q isn't a valid machine name; use letters, digits, dots, hyphens or underscores", name)
		}
		if !isAlnum && c != '.' && c != '-' && c != '_' {
			return "", fmt.Errorf("%q isn't a valid machine name; use letters, digits, dots, hyphens or underscores", name)
		}
	}
	return name, nil
}

// Machines stores tracked machine names in `<stateDir>/machines.json`.
type Machines struct {
	file      *webauth.JSONFile
	mu        sync.Mutex
	persisted bool
	names     []string
}

// OpenMachines opens `<stateDir>/machines.json`.
func OpenMachines(stateDir string) *Machines {
	file := webauth.NewJSONFile(filepath.Join(stateDir, "machines.json"))
	var names []string
	persisted := file.LoadOptional(&names) && names != nil
	return &Machines{file: file, persisted: persisted, names: names}
}

// Seed populates tracked machine names from config if machines.json does not exist yet.
func (m *Machines) Seed(initial []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.persisted || len(m.names) > 0 {
		return
	}
	for _, raw := range initial {
		name, err := ValidateMachineName(raw)
		if err != nil {
			continue
		}
		dup := false
		for _, existing := range m.names {
			if strings.EqualFold(existing, name) {
				dup = true
				break
			}
		}
		if !dup {
			m.names = append(m.names, name)
		}
	}
}

// List returns a copy of tracked machine names.
func (m *Machines) List() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.names))
	copy(out, m.names)
	return out
}

// Add registers a machine name (case-insensitive dedup) and persists machines.json.
func (m *Machines) Add(raw string) (string, error) {
	name, err := ValidateMachineName(raw)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.names {
		if strings.EqualFold(existing, name) {
			return existing, nil
		}
	}
	m.names = append(m.names, name)
	if err := m.file.Save(m.names); err != nil {
		return "", err
	}
	m.persisted = true
	return name, nil
}

// Remove deletes a tracked machine name (case-insensitive).
func (m *Machines) Remove(name string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	before := len(m.names)
	kept := m.names[:0]
	for _, n := range m.names {
		if !strings.EqualFold(n, name) {
			kept = append(kept, n)
		}
	}
	m.names = kept
	removed := len(m.names) != before
	if removed {
		if err := m.file.Save(m.names); err != nil {
			return false, err
		}
		m.persisted = true
	}
	return removed, nil
}

// DiscoveredAgents aggregates sanitized, unimported discovered agents reported
// across all paired clients, subtracting already-connected workspaces by
// (machine, provider, external_id) or slug.
func (s *State) DiscoveredAgents() []coreagents.DiscoveredAgent {
	if s == nil || s.Writer == nil || s.Writer.Clients == nil {
		return []coreagents.DiscoveredAgent{}
	}
	var workspaces []coreagents.WorkspaceView
	if cat, err := s.Catalog(); err == nil && cat != nil {
		workspaces = cat.Workspaces
	} else {
		workspaces, _ = store.LoadWorkspaces(s.Sources.Knowledge)
	}

	connectedSlugs := make(map[kernel.Slug]struct{}, len(workspaces))
	type connKey struct {
		machine    string
		provider   coreagents.ProviderKind
		externalID string
	}
	connectedKeys := make(map[connKey]struct{}, len(workspaces))
	type machineProv struct {
		machine  string
		provider coreagents.ProviderKind
	}
	connectedSingleInstance := make(map[machineProv]struct{}, len(workspaces))

	for i := range workspaces {
		cfg := workspaces[i].Config
		connectedSlugs[cfg.Slug] = struct{}{}
		mLower := strings.ToLower(strings.TrimSpace(cfg.Machine))
		extLower := strings.ToLower(strings.TrimSpace(cfg.ExternalID))
		if mLower != "" {
			connectedKeys[connKey{
				machine:    mLower,
				provider:   cfg.Provider,
				externalID: extLower,
			}] = struct{}{}
			if extLower == "" && (cfg.Provider == coreagents.ProviderGrokBot || cfg.Provider == coreagents.ProviderMuse) {
				connectedSingleInstance[machineProv{machine: mLower, provider: cfg.Provider}] = struct{}{}
			}
		}
	}

	clients := s.Writer.Clients.List()
	type dedupeKey struct {
		provider coreagents.ProviderKind
		machine  string
		identity string
	}
	seen := make(map[dedupeKey]int)
	out := make([]coreagents.DiscoveredAgent, 0)

	for _, cl := range clients {
		if cl.Report == nil || len(cl.Report.AgentsDiscovered) == 0 {
			continue
		}
		sanitized := coreagents.SanitizeDiscoveredAgents(cl.Report.AgentsDiscovered)
		for _, item := range sanitized {
			if item.Machine == "" {
				item.Machine = cl.Machine
			}
			mLower := strings.ToLower(strings.TrimSpace(item.Machine))
			extLower := strings.ToLower(strings.TrimSpace(item.ExternalID))

			if _, bySlug := connectedSlugs[item.SuggestedSlug]; bySlug {
				continue
			}
			if _, byTriple := connectedKeys[connKey{
				machine:    mLower,
				provider:   item.Provider,
				externalID: extLower,
			}]; byTriple {
				continue
			}
			if _, bySingle := connectedSingleInstance[machineProv{
				machine:  mLower,
				provider: item.Provider,
			}]; bySingle {
				continue
			}

			identity := extLower
			if identity == "" {
				identity = string(item.SuggestedSlug)
			}
			dk := dedupeKey{
				provider: item.Provider,
				machine:  mLower,
				identity: identity,
			}
			if idx, dup := seen[dk]; dup {
				if item.DetectedAt > out[idx].DetectedAt {
					out[idx] = item
				}
				continue
			}
			seen[dk] = len(out)
			out = append(out, item)
		}
	}

	slices.SortFunc(out, func(a, b coreagents.DiscoveredAgent) int {
		if c := cmp.Compare(string(a.Provider), string(b.Provider)); c != 0 {
			return c
		}
		if c := cmp.Compare(strings.ToLower(a.Machine), strings.ToLower(b.Machine)); c != 0 {
			return c
		}
		if c := cmp.Compare(string(a.SuggestedSlug), string(b.SuggestedSlug)); c != 0 {
			return c
		}
		return cmp.Compare(a.ExternalID, b.ExternalID)
	})
	return out
}
