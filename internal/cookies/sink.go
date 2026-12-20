//go:build unix

package cookies

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// TickInterval is how often mxtp daemon runs a cookie sync tick.
	TickInterval = 30 * time.Second
	// maxSinkStateBytes bounds cookies.json reads.
	maxSinkStateBytes int64 = 16 << 20
)

// InjectedCookie records metadata for one cookie this machine injected into its sink browser.
// Never holds a cookie value.
type InjectedCookie struct {
	Key       CookieKey `json:"key"`
	HostOnly  bool      `json:"host_only"`
	Expires   *int64    `json:"expires,omitempty"`
	BoundHint bool      `json:"bound_hint"`
}

// SinkState is persisted in cookies.json (0600): the last hub generation applied
// and the metadata-only keys of cookies verified as injected into the sink browser.
type SinkState struct {
	AppliedGen uint64           `json:"applied_gen"`
	Injected   []InjectedCookie `json:"injected"`
	InjectedAt *int64           `json:"injected_at,omitempty"`
}

// LoadSinkState reads SinkState from path, returning an empty state if missing or unreadable.
func LoadSinkState(path string) SinkState {
	raw, err := safefs.ReadBoundedRegular(path, maxSinkStateBytes)
	if err != nil {
		return SinkState{}
	}
	var st SinkState
	if jsonErr := json.Unmarshal(raw, &st); jsonErr != nil {
		return SinkState{}
	}
	return st
}

// Save writes SinkState atomically to path with 0600 permissions.
func (s *SinkState) Save(path string) error {
	if s == nil {
		return fmt.Errorf("can't write %s: nil sink state", path)
	}
	toWrite := *s
	if toWrite.Injected == nil {
		toWrite.Injected = []InjectedCookie{}
	}
	data, err := json.MarshalIndent(toWrite, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
		return fmt.Errorf("can't write %s: %w", path, mkErr)
	}
	if writeErr := safefs.WriteAtomicPath(path, data, 0o600); writeErr != nil {
		return fmt.Errorf("can't write %s: %w", path, writeErr)
	}
	return nil
}

// LocalConfig holds this machine's local [cookies] settings from client.toml.
type LocalConfig struct {
	Source   bool
	Sink     bool
	Browsers []string
	CDPPort  uint16
}

// EffectiveCDPPort returns CDPPort or DefaultCDPPort when unset.
func (c LocalConfig) EffectiveCDPPort() uint16 {
	if c.CDPPort == 0 {
		return DefaultCDPPort
	}
	return c.CDPPort
}

// Active reports whether either local source or local sink consent is enabled.
func (c LocalConfig) Active() bool {
	return c.Source || c.Sink
}

// Consent returns the wire Consent struct for c.
func (c LocalConfig) Consent() Consent {
	return Consent{Source: c.Source, Sink: c.Sink}
}

// SyncConfig bundles the inputs for running a cookie sync tick.
type SyncConfig struct {
	Home      string
	StatePath string // path to cookies.json
	HubURL    string
	Token     string
	Local     LocalConfig
	Now       func() int64 // optional clock override; defaults to time.Now().Unix()
}

func (c SyncConfig) nowUnix() int64 {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now().Unix()
}

// HubTransport abstracts the two cookie sync hub HTTP calls.
type HubTransport interface {
	// FetchPolicy queries GET /api/cookies/policy; returns (nil, false, nil) on 304 Not Modified.
	FetchPolicy(ctx context.Context, hubURL, token string, knownVersion *uint64) (*PolicyAnswer, bool, error)
	// PostSync posts a serialized SyncRequest body to POST /api/cookies/sync and parses SyncAnswer.
	PostSync(ctx context.Context, hubURL, token string, body *crypto.SecretBytes) (*SyncAnswer, error)
}

// HTTPHubTransport implements HubTransport over net/http.
type HTTPHubTransport struct {
	Client *http.Client
}

func (h *HTTPHubTransport) client() *http.Client {
	if h != nil && h.Client != nil {
		return h.Client
	}
	return &http.Client{Timeout: 15 * time.Second}
}

// FetchPolicy queries GET <hubURL>/api/cookies/policy.
func (h *HTTPHubTransport) FetchPolicy(ctx context.Context, hubURL, token string, knownVersion *uint64) (*PolicyAnswer, bool, error) {
	endpoint := strings.TrimRight(hubURL, "/") + "/api/cookies/policy"
	if knownVersion != nil {
		endpoint = fmt.Sprintf("%s?since=%d", endpoint, *knownVersion)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, false, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := h.client().Do(req)
	if err != nil {
		return nil, false, err
	}
	defer closeQuietly(resp.Body)

	if resp.StatusCode == http.StatusNotModified {
		return nil, false, nil
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if readErr != nil {
		return nil, false, readErr
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("hub returned HTTP %d", resp.StatusCode)
	}
	var ans PolicyAnswer
	if jsonErr := json.Unmarshal(raw, &ans); jsonErr != nil {
		return nil, false, fmt.Errorf("invalid policy response: %w", jsonErr)
	}
	return &ans, true, nil
}

// PostSync sends POST <hubURL>/api/cookies/sync and decodes the response into SyncAnswer,
// zeroing the raw response buffer immediately after parsing.
func (h *HTTPHubTransport) PostSync(ctx context.Context, hubURL, token string, body *crypto.SecretBytes) (*SyncAnswer, error) {
	endpoint := strings.TrimRight(hubURL, "/") + "/api/cookies/sync"
	var payload []byte
	if body != nil {
		payload = body.Bytes()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := h.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer closeQuietly(resp.Body)

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	defer clear(raw)
	if readErr != nil {
		return nil, readErr
	}
	if len(raw) > MaxBody {
		return nil, fmt.Errorf("hub cookie answer exceeds %d bytes", MaxBody)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hub returned HTTP %d", resp.StatusCode)
	}
	return ParseSyncAnswer(raw)
}

type pathStamp struct {
	path  string
	stamp fileStamp
}

func profileStamps(profiles []Profile) []pathStamp {
	out := make([]pathStamp, 0, len(profiles)*2)
	for _, p := range profiles {
		for _, f := range [2]string{p.DB, WALPath(p.DB)} {
			out = append(out, pathStamp{path: f, stamp: lstatStamp(f)})
		}
	}
	return out
}

// Engine retains in-memory state between sync ticks: derived Chromium keyring keys,
// cached policy version, file stamps, and per-domain salted digests of what was last pushed.
type Engine struct {
	os           OS
	keys         map[Browser]*Keys
	policy       *PolicyAnswer
	stamps       []pathStamp
	sent         map[string][32]byte
	sentPolicy   *uint64
	pushedOnce   bool
	sourceStatus *SourceStatus
}

// NewEngine creates an Engine for osKind.
func NewEngine(osKind OS) *Engine {
	return &Engine{
		os:   osKind,
		keys: make(map[Browser]*Keys),
		sent: make(map[string][32]byte),
	}
}

// Zero wipes all derived keyring keys and digests cached by Engine.
func (e *Engine) Zero() {
	if e == nil {
		return
	}
	for _, k := range e.keys {
		k.Zero()
	}
	e.keys = make(map[Browser]*Keys)
	e.sent = make(map[string][32]byte)
}

// String redacts Engine so derived keys are never formatted.
func (e *Engine) String() string {
	if e == nil {
		return "Engine(<nil>)"
	}
	return fmt.Sprintf("Engine{os=%s domains_sent=%d pushed_once=%v}", e.os, len(e.sent), e.pushedOnce)
}

// KeysFor returns the cached Chromium Keys slot for browser, creating one lazily.
func (e *Engine) KeysFor(browser Browser) *Keys {
	if e.keys == nil {
		e.keys = make(map[Browser]*Keys)
	}
	k, ok := e.keys[browser]
	if !ok {
		k = NewKeys(browser, e.os)
		e.keys[browser] = k
	}
	return k
}

// Ticked summarizes one sync tick in human-readable lines and problems (never cookie values).
type Ticked struct {
	Lines    []string
	Problems []string
}

// PreparedPush holds a filtered source cookie push ready to serialize and send.
type PreparedPush struct {
	Cookies []*Cookie
	Seen    []SeenDomain
	Digests map[string][32]byte
	Stamps  []pathStamp
	Policy  uint64
	Domains int
}

// Zero wipes all cookie values held in PreparedPush.
func (p *PreparedPush) Zero() {
	if p == nil {
		return
	}
	for _, c := range p.Cookies {
		c.Zero()
	}
	p.Cookies = nil
}

// ReadProfile reads every cookie in profile's store.
func ReadProfile(ctx context.Context, profile Profile, keys *Keys) (*Harvest, error) {
	return ReadProfileMatching(ctx, profile, keys, func(string) bool { return true })
}

// ReadProfileMatching reads cookies in profile's store whose normalized domain satisfies
// allowDomain, skipping non-matching rows before decryption.
func ReadProfileMatching(ctx context.Context, profile Profile, keys *Keys, allowDomain func(string) bool) (*Harvest, error) {
	switch profile.Browser.Family() {
	case BrowserFamilyFirefox:
		return ReadFirefoxMatching(profile.DB, allowDomain)
	case BrowserFamilyChromium:
		return ReadChromiumMatching(ctx, profile.DB, keys, allowDomain)
	case BrowserFamilySafari:
		return nil, fmt.Errorf("the Mixtape Safari Web Extension handles Safari sync")
	default:
		return nil, fmt.Errorf("unsupported browser family %q", profile.Browser.Family())
	}
}

// HubHost extracts the lowercase hostname from a hub origin URL.
func HubHost(hubURL string) (string, bool) {
	u, err := url.Parse(hubURL)
	if err != nil || u.Host == "" {
		return "", false
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if host == "" {
		return "", false
	}
	return host, true
}

// HardLists returns the deduplicated, sorted hard-blocked hosts and cookie names,
// always including this hub's own host and HubCookie regardless of what the hub sent.
func HardLists(p *PolicyAnswer, hubURL string) (hosts, names []string) {
	if p != nil {
		hosts = append(hosts, p.HardBlockHosts...)
		names = append(names, p.HardBlockNames...)
	}
	if h, ok := HubHost(hubURL); ok {
		hosts = append(hosts, h)
	}
	names = append(names, HubCookie)
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	slices.Sort(names)
	names = slices.Compact(names)
	return hosts, names
}

func hardBlockedHost(domain string, hosts []string) bool {
	for _, h := range hosts {
		if RuleMatches(h, domain) {
			return true
		}
	}
	return false
}

func hardBlockedName(name string, names []string) bool {
	for _, n := range names {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}

func harvestProfiles(
	ctx context.Context,
	profiles []Profile,
	engine *Engine,
	policy Policy,
	hosts []string,
	nowUnix int64,
) (map[CookieID]*Cookie, error) {
	all := make(map[CookieID]*Cookie)
	undecryptable := 0
	var keyringIssue *KeyringIssue

	for _, p := range profiles {
		keys := engine.KeysFor(p.Browser)
		keys.ClearMissing()
		harvest, err := ReadProfileMatching(ctx, p, keys, func(d string) bool {
			return policy.MayObserve(d, hosts)
		})
		if err != nil {
			for _, c := range all {
				c.Zero()
			}
			return nil, fmt.Errorf("%s: %w", p.Spec(), err)
		}
		undecryptable += harvest.Undecryptable
		if keyringIssue == nil && harvest.KeyringIssue != nil {
			v := *harvest.KeyringIssue
			keyringIssue = &v
		}
		for _, c := range harvest.Cookies {
			id := CookieID{Key: c.Meta.Key, HostOnly: c.Meta.HostOnly}
			if _, exists := all[id]; !exists {
				all[id] = c
			} else {
				c.Zero()
			}
		}
	}

	var undecU32 uint32
	if undecryptable > math.MaxUint32 {
		undecU32 = math.MaxUint32
	} else if undecryptable > 0 {
		//nolint:gosec // G115: undecryptable is positive and <= MaxUint32.
		undecU32 = uint32(undecryptable)
	}
	nowCopy := nowUnix
	engine.sourceStatus = &SourceStatus{
		NoBrowsers:    false,
		Undecryptable: undecU32,
		KeyringIssue:  keyringIssue,
		ReadAt:        &nowCopy,
	}
	return all, nil
}

// PrepareSourcePush reads the source's configured profiles and filters them with policy.
// Returns (nil, false, nil) when nothing changed since the last push or when the policy is an
// empty allowlist (in which case no browser DB is opened or decrypted).
func PrepareSourcePush(
	ctx context.Context,
	home string,
	hubURL string,
	local LocalConfig,
	engine *Engine,
	policy *PolicyAnswer,
	nowUnix int64,
) (*PreparedPush, bool, error) {
	if policy == nil || !policy.Policy.MayKeepAny() {
		clear(engine.sent)
		engine.stamps = nil
		if policy != nil {
			v := policy.Policy.Version
			engine.sentPolicy = &v
		}
		engine.pushedOnce = true
		engine.sourceStatus = nil
		return nil, false, nil
	}

	profiles, err := SelectProfiles(home, engine.os, local.Browsers, policy.Browser)
	if err != nil {
		return nil, false, err
	}
	if len(profiles) == 0 {
		nowCopy := nowUnix
		engine.sourceStatus = &SourceStatus{
			NoBrowsers: true,
			ReadAt:     &nowCopy,
		}
		return nil, false, fmt.Errorf("no browser with a cookie store was found on this machine")
	}

	nowStamps := profileStamps(profiles)
	if engine.pushedOnce && engine.sentPolicy != nil && *engine.sentPolicy == policy.Policy.Version && slices.Equal(engine.stamps, nowStamps) {
		return nil, false, nil
	}

	hosts, names := HardLists(policy, hubURL)
	all, err := harvestProfiles(ctx, profiles, engine, policy.Policy, hosts, nowUnix)
	if err != nil {
		return nil, false, err
	}

	// Sort keys for deterministic digest computation.
	ids := make([]CookieID, 0, len(all))
	for id := range all {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, CompareCookieID)

	seenMap := make(map[string]uint32)
	keptMap := make(map[string][]*Cookie)
	for _, id := range ids {
		c, ok := all[id]
		if !ok || c == nil {
			continue
		}
		domain := c.Meta.Key.Domain
		if !policy.Policy.MayObserve(domain, hosts) || Expired(c.Meta, nowUnix) {
			c.Zero()
			continue
		}
		seenMap[domain]++
		keep := policy.Policy.Decides(c.Meta.Key, hosts, names) == VerdictKeep && c.Meta.Validate(c.Len) == nil
		if keep {
			keptMap[domain] = append(keptMap[domain], c)
		} else {
			c.Zero()
		}
	}

	digests := make(map[string][32]byte, len(keptMap))
	keptDomains := make([]string, 0, len(keptMap))
	for d := range keptMap {
		keptDomains = append(keptDomains, d)
	}
	slices.Sort(keptDomains)
	for _, d := range keptDomains {
		h := sha256.New()
		for _, c := range keptMap[d] {
			if metaJSON, jErr := json.Marshal(c.Meta); jErr == nil {
				_, _ = h.Write(metaJSON)
			}
			_, _ = h.Write(c.digest[:])
		}
		var sum [32]byte
		h.Sum(sum[:0])
		digests[d] = sum
	}

	cold := !engine.pushedOnce || engine.sentPolicy == nil || *engine.sentPolicy != policy.Policy.Version
	emptied := make(map[string]struct{})
	for d := range engine.sent {
		if _, stillKept := digests[d]; !stillKept {
			emptied[d] = struct{}{}
		}
	}

	var pushCookies []*Cookie
	domainsChanged := 0
	for _, d := range keptDomains {
		prev, hadPrev := engine.sent[d]
		if cold || !hadPrev || prev != digests[d] {
			domainsChanged++
			pushCookies = append(pushCookies, keptMap[d]...)
		} else {
			for _, c := range keptMap[d] {
				c.Zero()
			}
		}
	}

	seenDomains := make([]string, 0, len(seenMap))
	for d := range seenMap {
		if _, isEmpty := emptied[d]; !isEmpty {
			seenDomains = append(seenDomains, d)
		}
	}
	slices.Sort(seenDomains)
	seen := make([]SeenDomain, 0, len(seenDomains))
	for _, d := range seenDomains {
		seen = append(seen, SeenDomain{Domain: d, Cookies: seenMap[d]})
	}

	return &PreparedPush{
		Cookies: pushCookies,
		Seen:    seen,
		Digests: digests,
		Stamps:  nowStamps,
		Policy:  policy.Policy.Version,
		Domains: domainsChanged,
	}, true, nil
}

func sinkBrowser(local LocalConfig, said string, home string, osKind OS) Browser {
	if said != "" {
		if b, ok := BrowserOf(said); ok {
			return b
		}
	}
	for _, spec := range local.Browsers {
		slug, _, _ := strings.Cut(spec, ":")
		if b, ok := BrowserFromSlug(slug); ok && b.Family() == BrowserFamilyChromium {
			return b
		}
	}
	for _, b := range InstalledBrowsers(home, osKind) {
		if b.Family() == BrowserFamilyChromium {
			return b
		}
	}
	return BrowserChrome
}

func buildSyncRequest(
	home string,
	local LocalConfig,
	osKind OS,
	sink *SinkState,
	sinking bool,
	since uint64,
	cdpBrowser string,
	prepared *PreparedPush,
	sourceStatus *SourceStatus,
) *SyncRequest {
	var sinkSt *SinkStatus
	if sinking || local.Sink {
		port := local.EffectiveCDPPort()
		sinkSt = &SinkStatus{
			Browser:    sinkBrowser(local, cdpBrowser, home, osKind),
			Open:       cdpBrowser != "",
			InjectedAt: sink.InjectedAt,
			CDPPort:    &port,
		}
	}
	installed := InstalledBrowsers(home, osKind)
	browserSlugs := make([]string, 0, len(installed))
	for _, b := range installed {
		browserSlugs = append(browserSlugs, b.Slug())
	}
	var seen []SeenDomain
	var pushCookies []*Cookie
	hasPush := false
	if prepared != nil {
		seen = prepared.Seen
		pushCookies = prepared.Cookies
		hasPush = true
	}
	var srcSt *SourceStatus
	if local.Source && sourceStatus != nil {
		cp := *sourceStatus
		srcSt = &cp
	}
	return &SyncRequest{
		Protocol: Protocol,
		Consent:  local.Consent(),
		Browsers: browserSlugs,
		Since:    since,
		Seen:     seen,
		Cookies:  pushCookies,
		HasPush:  hasPush,
		Sink:     sinkSt,
		Source:   srcSt,
	}
}

func isBoundCookie(domain, name string, boundHint bool) bool {
	return boundHint || MayBeDeviceBound(domain, name)
}

// HasLiveJarDrift reports true if any non-expired, non-device-bound cookie
// previously verified as injected is absent from Chrome's live cookie jar.
func HasLiveJarDrift(sink *SinkState, live map[CookieID]struct{}, nowUnix int64) bool {
	if sink == nil {
		return false
	}
	for _, c := range sink.Injected {
		if c.Expires != nil && *c.Expires <= nowUnix {
			continue
		}
		if isBoundCookie(c.Key.Domain, c.Key.Name, c.BoundHint) {
			continue
		}
		id := CookieID{Key: c.Key, HostOnly: c.HostOnly}
		if _, present := live[id]; !present {
			return true
		}
	}
	return false
}

// ComputeSince calculates the hub generation cursor to send on POST /api/cookies/sync.
// Returns 0 to force a full snapshot when reconciliation (--force, fresh launch, or
// live-jar drift) is needed or when this machine is neither sinking nor holding injected cookies.
func ComputeSince(sinking, hasInjected, reconcile bool, appliedGen uint64) uint64 {
	if (sinking && reconcile) || (!sinking && !hasInjected) {
		return 0
	}
	return appliedGen
}

func probeSinkCDP(
	ctx context.Context,
	local LocalConfig,
	sink *SinkState,
	hubSinking bool,
	hasInjected bool,
	forceFull bool,
	nowUnix int64,
) (*CDP, bool) {
	var cdpConn *CDP
	if hubSinking || hasInjected || local.Sink {
		if conn, err := ConnectCDP(ctx, local.EffectiveCDPPort()); err == nil {
			cdpConn = conn
		}
	}
	drift := false
	if hubSinking && !forceFull && sink.AppliedGen > 0 && len(sink.Injected) > 0 && cdpConn != nil {
		live, err := cdpConn.GetCookieKeys(ctx)
		if err == nil {
			drift = HasLiveJarDrift(sink, live, nowUnix)
		} else {
			closeQuietly(cdpConn)
			cdpConn = nil
		}
	}
	return cdpConn, drift
}

// SinkPlan describes the exact deletions, injections, candidate state, and
// generation derived from a hub SyncAnswer.
type SinkPlan struct {
	Delete     []CookieID
	Set        []*InCookie
	Injected   map[CookieID]InjectedCookie
	Generation uint64
}

// PlanSink computes the deletions and injections required by answer against the
// current sink state in exact protocol order: full wipe -> tombstones -> per-domain replacement.
func PlanSink(answer *SyncAnswer, sink *SinkState, hubURL string) SinkPlan {
	injected := make(map[CookieID]InjectedCookie)
	if sink != nil {
		for _, c := range sink.Injected {
			injected[CookieID{Key: c.Key, HostOnly: c.HostOnly}] = c
		}
	}
	deleteSet := make(map[CookieID]struct{})
	take := func(pick func(CookieKey) bool) {
		var gone []CookieID
		for id := range injected {
			if pick(id.Key) {
				gone = append(gone, id)
			}
		}
		for _, g := range gone {
			delete(injected, g)
			deleteSet[g] = struct{}{}
		}
	}

	if answer.Full {
		take(func(CookieKey) bool { return true })
	}
	for _, t := range answer.Delete {
		switch t.Kind {
		case TombstoneAll:
			take(func(CookieKey) bool { return true })
		case TombstoneDomain:
			dom := t.Domain
			take(func(k CookieKey) bool { return k.Domain == dom })
		case TombstoneCookie:
			ck := t.Cookie
			take(func(k CookieKey) bool { return k == ck })
		}
	}

	hosts, names := HardLists(&answer.Policy, hubURL)
	var set []*InCookie
	for _, d := range answer.Domains {
		var incoming []*InCookie
		for _, c := range answer.Cookies {
			if c == nil || c.Meta.Key.Domain != d {
				continue
			}
			if c.Meta.Validate(c.Len) != nil || hardBlockedHost(d, hosts) || hardBlockedName(c.Meta.Key.Name, names) {
				continue
			}
			incoming = append(incoming, c)
		}
		take(func(k CookieKey) bool { return k.Domain == d })
		for _, c := range incoming {
			id := CookieID{Key: c.Meta.Key, HostOnly: c.Meta.HostOnly}
			injected[id] = InjectedCookie{
				Key:       c.Meta.Key,
				HostOnly:  c.Meta.HostOnly,
				Expires:   c.Meta.Expires,
				BoundHint: isBoundCookie(c.Meta.Key.Domain, c.Meta.Key.Name, c.Meta.BoundHint),
			}
		}
		set = append(set, incoming...)
	}

	// A cookie being set again replaces the old one directly; no prior delete needed.
	for _, c := range set {
		delete(deleteSet, CookieID{Key: c.Meta.Key, HostOnly: c.Meta.HostOnly})
	}

	delList := make([]CookieID, 0, len(deleteSet))
	for id := range deleteSet {
		delList = append(delList, id)
	}
	slices.SortFunc(delList, CompareCookieID)

	var gen uint64
	if answer.Enabled && answer.Role.Sinks() {
		gen = answer.Generation
	}
	return SinkPlan{
		Delete:     delList,
		Set:        set,
		Injected:   injected,
		Generation: gen,
	}
}

// VerifiedApply holds the post-injection live-jar verification results.
type VerifiedApply struct {
	// Injected contains strictly the cookies confirmed present in Chrome's live jar.
	Injected []InjectedCookie
	// Landed is the count of cookies from plan.Set confirmed present and not rejected.
	Landed int
	// Missing lists non-expired, non-device-bound cookies from plan.Set that failed to land.
	Missing []CookieKey
}

// VerifyInjection compares planned injections against Chrome's live cookie jar.
// Persisting only live cookies prevents infinite full-pull drift loops when Chrome
// refuses or drops a cookie.
func VerifyInjection(
	planned map[CookieID]InjectedCookie,
	set []*InCookie,
	rejected []RejectedCookie,
	live map[CookieID]struct{},
	nowUnix int64,
) VerifiedApply {
	rejectedKeys := make(map[CookieID]struct{}, len(rejected))
	for _, r := range rejected {
		rejectedKeys[CookieID{Key: r.Key, HostOnly: r.HostOnly}] = struct{}{}
	}

	plannedIDs := make([]CookieID, 0, len(planned))
	for id := range planned {
		if _, ok := live[id]; ok {
			plannedIDs = append(plannedIDs, id)
		}
	}
	slices.SortFunc(plannedIDs, CompareCookieID)

	injected := make([]InjectedCookie, 0, len(plannedIDs))
	for _, id := range plannedIDs {
		injected = append(injected, planned[id])
	}

	landed := 0
	var missing []CookieKey
	for _, c := range set {
		if c == nil {
			continue
		}
		id := CookieID{Key: c.Meta.Key, HostOnly: c.Meta.HostOnly}
		_, inLive := live[id]
		_, wasRejected := rejectedKeys[id]
		if inLive && !wasRejected {
			landed++
		} else if !Expired(c.Meta, nowUnix) && !isBoundCookie(c.Meta.Key.Domain, c.Meta.Key.Name, c.Meta.BoundHint) {
			missing = append(missing, c.Meta.Key)
		}
	}
	return VerifiedApply{
		Injected: injected,
		Landed:   landed,
		Missing:  missing,
	}
}

// ApplySinkAnswer executes a SinkPlan over CDP (reusing cdpConn if provided),
// verifies the resulting live jar, and persists only verified keys to statePath.
func ApplySinkAnswer(
	ctx context.Context,
	cdpPort uint16,
	hubURL string,
	answer *SyncAnswer,
	sink *SinkState,
	statePath string,
	nowUnix int64,
	cdpConn *CDP,
	ticked *Ticked,
) {
	defer closeQuietly(cdpConn)

	p := PlanSink(answer, sink, hubURL)
	if len(p.Delete) == 0 && len(p.Set) == 0 {
		if sink.AppliedGen != p.Generation {
			sink.AppliedGen = p.Generation
			if err := sink.Save(statePath); err != nil {
				ticked.Problems = append(ticked.Problems, err.Error())
			}
		}
		return
	}

	if cdpConn == nil {
		conn, err := ConnectCDP(ctx, cdpPort)
		if err != nil {
			ticked.Problems = append(ticked.Problems, fmt.Sprintf(
				"cookies weren't injected: %s. Run `mxtp cookies launch` (or start Chromium with --remote-debugging-port=%d)",
				err.Error(), cdpPort,
			))
			return
		}
		cdpConn = conn
		defer closeQuietly(cdpConn)
	}

	if err := cdpConn.DeleteCookies(ctx, p.Delete); err != nil {
		ticked.Problems = append(ticked.Problems, fmt.Sprintf("cookies weren't injected: %s", err.Error()))
		return
	}
	rejected, err := cdpConn.SetCookies(ctx, p.Set)
	if err != nil {
		ticked.Problems = append(ticked.Problems, fmt.Sprintf("cookies weren't injected: %s", err.Error()))
		return
	}

	var verified VerifiedApply
	if len(p.Injected) > 0 || len(p.Set) > 0 {
		live, getErr := cdpConn.GetCookieKeys(ctx)
		if getErr != nil {
			ticked.Problems = append(ticked.Problems, fmt.Sprintf("cookies couldn't be verified in the browser: %s", getErr.Error()))
			return
		}
		verified = VerifyInjection(p.Injected, p.Set, rejected, live, nowUnix)
	}

	sink.Injected = verified.Injected
	sink.AppliedGen = p.Generation
	nowCopy := nowUnix
	sink.InjectedAt = &nowCopy
	if saveErr := sink.Save(statePath); saveErr != nil {
		ticked.Problems = append(ticked.Problems, saveErr.Error())
	}

	ticked.Lines = append(ticked.Lines, fmt.Sprintf(
		"Cookies: injected %d into %s, removed %d.",
		verified.Landed, cdpConn.Browser, len(p.Delete),
	))

	if len(verified.Missing) > 0 {
		sampleCount := min(len(verified.Missing), 5)
		sample := make([]string, 0, sampleCount)
		for _, k := range verified.Missing[:sampleCount] {
			sample = append(sample, fmt.Sprintf("%s/%s", k.Domain, k.Name))
		}
		more := len(verified.Missing) - sampleCount
		suffix := ""
		if more > 0 {
			suffix = fmt.Sprintf(", and %d more", more)
		}
		plural := "s"
		if len(verified.Missing) == 1 {
			plural = ""
		}
		ticked.Problems = append(ticked.Problems, fmt.Sprintf(
			"%d cookie%s didn't land in %s (%s%s)",
			len(verified.Missing), plural, cdpConn.Browser, strings.Join(sample, ", "), suffix,
		))
	}
}

// Tick runs one background cookie sync cycle.
func Tick(ctx context.Context, cfg SyncConfig, transport HubTransport, engine *Engine) Ticked {
	return tickInner(ctx, cfg, transport, engine, false, false)
}

// TickExplicit runs one explicit cookie sync cycle (reporting hub errors even when idle).
func TickExplicit(ctx context.Context, cfg SyncConfig, transport HubTransport, engine *Engine) Ticked {
	return tickInner(ctx, cfg, transport, engine, true, false)
}

// TickForce forces a full reconciliation (since = 0) against the hub without clearing
// cookies.json before injection succeeds.
func TickForce(ctx context.Context, cfg SyncConfig, transport HubTransport, engine *Engine, reportWhenIdle bool) Ticked {
	return tickInner(ctx, cfg, transport, engine, reportWhenIdle, true)
}

func tickInner(
	ctx context.Context,
	cfg SyncConfig,
	transport HubTransport,
	engine *Engine,
	reportWhenIdle bool,
	forceFull bool,
) Ticked {
	var t Ticked
	nowUnix := cfg.nowUnix()
	sink := LoadSinkState(cfg.StatePath)
	hasInjected := len(sink.Injected) > 0 || sink.AppliedGen > 0

	var knownVersion *uint64
	if engine.policy != nil {
		v := engine.policy.Policy.Version
		knownVersion = &v
	}
	pol, polChanged, polErr := transport.FetchPolicy(ctx, cfg.HubURL, cfg.Token, knownVersion)
	if polErr != nil {
		interested := reportWhenIdle || cfg.Local.Active() || hasInjected ||
			(engine.policy != nil && engine.policy.Enabled && engine.policy.Role.Sinks())
		if interested {
			t.Problems = append(t.Problems, fmt.Sprintf("cookie sync couldn't reach the hub: %s", polErr.Error()))
		}
		return t
	}
	if polChanged && pol != nil {
		engine.policy = pol
	}

	hubSinking := engine.policy != nil && engine.policy.Enabled && engine.policy.Role.Sinks()
	capture := cfg.Local.Source && engine.policy != nil && engine.policy.Enabled && engine.policy.Role.Sources()

	if !cfg.Local.Active() && !hubSinking && !hasInjected {
		return t
	}

	var prepared *PreparedPush
	if capture && engine.policy != nil {
		polCopy := *engine.policy
		prep, hasPrep, prepErr := PrepareSourcePush(ctx, cfg.Home, cfg.HubURL, cfg.Local, engine, &polCopy, nowUnix)
		if prepErr != nil {
			t.Problems = append(t.Problems, fmt.Sprintf("cookies weren't read: %s", prepErr.Error()))
		} else {
			if engine.sourceStatus != nil && engine.sourceStatus.Undecryptable > 0 && engine.sourceStatus.KeyringIssue != nil {
				t.Problems = append(t.Problems, fmt.Sprintf(
					"%d cookies couldn't be decrypted: %s",
					engine.sourceStatus.Undecryptable,
					KeyringHint(*engine.sourceStatus.KeyringIssue),
				))
			}
			if hasPrep {
				prepared = prep
			}
		}
	}
	defer prepared.Zero()

	cdpConn, drift := probeSinkCDP(ctx, cfg.Local, &sink, hubSinking, hasInjected, forceFull, nowUnix)
	since := ComputeSince(hubSinking, hasInjected, forceFull || drift, sink.AppliedGen)

	cdpBrowser := ""
	if cdpConn != nil {
		cdpBrowser = cdpConn.Browser
	}
	req := buildSyncRequest(
		cfg.Home, cfg.Local, engine.os, &sink, hubSinking, since, cdpBrowser, prepared, engine.sourceStatus,
	)
	body, jsonErr := req.ToJSON()
	if jsonErr != nil {
		closeQuietly(cdpConn)
		t.Problems = append(t.Problems, "the cookie sync request couldn't be written")
		return t
	}
	answer, syncErr := transport.PostSync(ctx, cfg.HubURL, cfg.Token, body)
	body.Zero()
	if syncErr != nil {
		closeQuietly(cdpConn)
		t.Problems = append(t.Problems, fmt.Sprintf("cookie sync couldn't reach the hub: %s", syncErr.Error()))
		return t
	}
	defer answer.Zero()

	if prepared != nil {
		n := len(prepared.Cookies)
		if n > 0 || prepared.Domains > 0 {
			plural := "s"
			if prepared.Domains == 1 {
				plural = ""
			}
			t.Lines = append(t.Lines, fmt.Sprintf(
				"Cookies: sent %d for %d site%s (the hub kept %d, dropped %d).",
				n, prepared.Domains, plural, answer.Accepted, answer.Dropped,
			))
		}
		engine.sent = prepared.Digests
		engine.stamps = prepared.Stamps
		pv := prepared.Policy
		engine.sentPolicy = &pv
		engine.pushedOnce = true
	}

	if engine.policy == nil || engine.policy.Policy.Version != answer.Policy.Policy.Version {
		engine.pushedOnce = false
	}
	ansPol := answer.Policy
	engine.policy = &ansPol

	if (answer.Enabled && answer.Role.Sinks()) || hasInjected {
		ApplySinkAnswer(ctx, cfg.Local.EffectiveCDPPort(), cfg.HubURL, answer, &sink, cfg.StatePath, nowUnix, cdpConn, &t)
	} else {
		closeQuietly(cdpConn)
	}
	return t
}

// ReportConsent sends this machine's updated local consent and installed browser
// list to POST /api/cookies/sync without pushing any cookies, so the hub UI
// reflects `mxtp cookies enable` / `disable` immediately.
func ReportConsent(ctx context.Context, cfg SyncConfig, transport HubTransport) {
	if transport == nil || cfg.HubURL == "" || cfg.Token == "" {
		return
	}
	sink := LoadSinkState(cfg.StatePath)
	req := buildSyncRequest(
		cfg.Home, cfg.Local, CurrentOS(), &sink, false, sink.AppliedGen, "", nil, nil,
	)
	body, err := req.ToJSON()
	if err != nil {
		return
	}
	defer body.Zero()
	if ans, pErr := transport.PostSync(ctx, cfg.HubURL, cfg.Token, body); pErr == nil {
		ans.Zero()
	}
}

// RemoveInjected deletes every cookie recorded in statePath through CDP and clears the state file.
func RemoveInjected(ctx context.Context, statePath string, port uint16) (int, error) {
	sink := LoadSinkState(statePath)
	if len(sink.Injected) == 0 {
		return 0, nil
	}
	keys := make([]CookieID, 0, len(sink.Injected))
	for _, c := range sink.Injected {
		keys = append(keys, CookieID{Key: c.Key, HostOnly: c.HostOnly})
	}
	cdp, err := ConnectCDP(ctx, port)
	if err != nil {
		return 0, err
	}
	defer closeQuietly(cdp)

	if delErr := cdp.DeleteCookies(ctx, keys); delErr != nil {
		return 0, delErr
	}
	sink.Injected = nil
	sink.AppliedGen = 0
	if saveErr := sink.Save(statePath); saveErr != nil {
		return 0, saveErr
	}
	return len(keys), nil
}
