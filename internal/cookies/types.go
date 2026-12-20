//go:build unix

// Package cookies implements Mixtape's pure-Go, zero-CGO client cookie sync
// engine: read-only SQLite + WAL parsing, browser profile and domain discovery,
// OS keyring lookup, Chromium AES-128-CBC / PBKDF2-HMAC-SHA1 decryption,
// Firefox moz_cookies reading, RFC 6455 loopback WebSocket with socket-owner
// verification, Chromium DevTools Protocol (CDP) injection/verification, and
// loop-safe live-jar drift healing.
package cookies

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/crypto"
)

const (
	// Protocol is the cookie sync protocol version spoken on /api/cookies/*.
	Protocol uint32 = 1
	// MaxValue is the longest cookie name + value combined, in bytes.
	MaxValue = 4096
	// MaxName is the longest cookie name, in bytes.
	MaxName = 256
	// MaxPath is the longest cookie path, in bytes.
	MaxPath = 1024
	// MaxDomain is the longest domain, in bytes (DNS limit).
	MaxDomain = 253
	// MaxCookiesPerPush is the most cookies one push may carry.
	MaxCookiesPerPush = 5000
	// MaxDomains is the most domains one push may name (cookies and seen together).
	MaxDomains = 2000
	// MaxBody is the largest request body /api/cookies/sync reads.
	MaxBody = 4 << 20
	// MaxDiscoveredCookieDomains is the cap on discovered browser cookie domains per machine.
	MaxDiscoveredCookieDomains = 200
	// HubCookie is the hub's own session cookie: never captured or injected.
	HubCookie = "__Host-mixtape"
	// DefaultCDPPort is the default loopback CDP port used by Mixtape's sink browser.
	DefaultCDPPort uint16 = 9223
)

var (
	// ErrBadDomain reports an invalid cookie domain.
	ErrBadDomain = errors.New("that isn't a valid domain")
	// ErrIPLiteral reports an IP address or loopback hostname.
	ErrIPLiteral = errors.New("an IP address or loopback host can't have synced cookies")
	// ErrBadName reports an invalid cookie name.
	ErrBadName = fmt.Errorf("a cookie name is 1 to %d bytes without spaces, ';', '=' or control characters", MaxName)
	// ErrBadPath reports an invalid cookie path.
	ErrBadPath = fmt.Errorf("a cookie path starts with '/', is at most %d bytes and has no control characters", MaxPath)
	// ErrTooLong reports a cookie whose name + value exceeds MaxValue bytes.
	ErrTooLong = fmt.Errorf("a cookie's name and value together are at most %d bytes", MaxValue)
	// ErrInsecureSameSiteNone reports a SameSite=None cookie without Secure.
	ErrInsecureSameSiteNone = errors.New("a SameSite=None cookie must be Secure")
	// ErrBadPrefix reports a __Secure- or __Host- cookie violating its prefix rules.
	ErrBadPrefix = errors.New("a __Secure- or __Host- cookie doesn't meet its prefix's rules")
)

// OS selects platform-specific browser profile paths and keyring commands.
type OS uint8

const (
	// OSLinux selects Linux paths and Secret Service / KWallet keyring lookups.
	OSLinux OS = iota
	// OSMacOS selects macOS Application Support paths and Keychain lookups.
	OSMacOS
)

// CurrentOS returns the OS constant for the running binary.
func CurrentOS() OS {
	if runtime.GOOS == "darwin" {
		return OSMacOS
	}
	return OSLinux
}

// String formats OS for diagnostics.
func (o OS) String() string {
	switch o {
	case OSLinux:
		return "linux"
	case OSMacOS:
		return "macos"
	default:
		return "unknown"
	}
}

// BrowserFamily classifies how a browser stores and syncs cookies.
type BrowserFamily string

const (
	// BrowserFamilyFirefox reads cookies.sqlite (plain values).
	BrowserFamilyFirefox BrowserFamily = "firefox"
	// BrowserFamilyChromium reads Chromium Cookies (OS keyring AES-128-CBC) and injects over CDP.
	BrowserFamilyChromium BrowserFamily = "chromium"
	// BrowserFamilySafari syncs from the Mixtape Safari Web Extension (and discovers .binarycookies domains).
	BrowserFamilySafari BrowserFamily = "safari"
)

// Browser identifies a supported browser.
type Browser string

const (
	// BrowserChrome is Google Chrome.
	BrowserChrome Browser = "chrome"
	// BrowserChromium is Chromium.
	BrowserChromium Browser = "chromium"
	// BrowserBrave is Brave Browser.
	BrowserBrave Browser = "brave"
	// BrowserEdge is Microsoft Edge.
	BrowserEdge Browser = "edge"
	// BrowserArc is Arc Browser.
	BrowserArc Browser = "arc"
	// BrowserDia is Dia Browser.
	BrowserDia Browser = "dia"
	// BrowserArdia is Ardia Browser.
	BrowserArdia Browser = "ardia"
	// BrowserFirefox is Mozilla Firefox.
	BrowserFirefox Browser = "firefox"
	// BrowserZen is Zen Browser.
	BrowserZen Browser = "zen"
	// BrowserLibreWolf is LibreWolf.
	BrowserLibreWolf Browser = "librewolf"
	// BrowserFloorp is Floorp.
	BrowserFloorp Browser = "floorp"
	// BrowserSafari is Apple Safari.
	BrowserSafari Browser = "safari"
)

// AllBrowsers lists every supported browser in canonical UI order.
var AllBrowsers = [...]Browser{
	BrowserChrome,
	BrowserChromium,
	BrowserBrave,
	BrowserEdge,
	BrowserArc,
	BrowserDia,
	BrowserArdia,
	BrowserFirefox,
	BrowserZen,
	BrowserLibreWolf,
	BrowserFloorp,
	BrowserSafari,
}

// Family returns the cookie storage family for b.
func (b Browser) Family() BrowserFamily {
	switch b {
	case BrowserFirefox, BrowserZen, BrowserLibreWolf, BrowserFloorp:
		return BrowserFamilyFirefox
	case BrowserChrome, BrowserChromium, BrowserBrave, BrowserEdge, BrowserArc, BrowserDia, BrowserArdia:
		return BrowserFamilyChromium
	case BrowserSafari:
		return BrowserFamilySafari
	default:
		return BrowserFamilyChromium
	}
}

// DisplayName returns the human-readable name for b.
func (b Browser) DisplayName() string {
	switch b {
	case BrowserFirefox:
		return "Firefox"
	case BrowserZen:
		return "Zen"
	case BrowserLibreWolf:
		return "LibreWolf"
	case BrowserFloorp:
		return "Floorp"
	case BrowserChrome:
		return "Chrome"
	case BrowserChromium:
		return "Chromium"
	case BrowserBrave:
		return "Brave"
	case BrowserEdge:
		return "Edge"
	case BrowserArc:
		return "Arc"
	case BrowserDia:
		return "Dia"
	case BrowserArdia:
		return "Ardia"
	case BrowserSafari:
		return "Safari"
	default:
		return string(b)
	}
}

// Slug returns the wire/config identifier for b.
func (b Browser) Slug() string {
	return string(b)
}

// BrowserFromSlug parses a browser slug.
func BrowserFromSlug(slug string) (Browser, bool) {
	for _, b := range AllBrowsers {
		if b.Slug() == slug {
			return b, true
		}
	}
	return "", false
}

// SameSite represents a cookie's SameSite attribute.
type SameSite string

const (
	// SameSiteUnspecified means no SameSite attribute was set.
	SameSiteUnspecified SameSite = "unspecified"
	// SameSiteNone represents SameSite=None.
	SameSiteNone SameSite = "none"
	// SameSiteLax represents SameSite=Lax.
	SameSiteLax SameSite = "lax"
	// SameSiteStrict represents SameSite=Strict.
	SameSiteStrict SameSite = "strict"
)

// Label returns the CDP SameSite label ("None", "Lax", "Strict") or "" when unspecified.
func (s SameSite) Label() string {
	switch s {
	case SameSiteUnspecified:
		return ""
	case SameSiteNone:
		return "None"
	case SameSiteLax:
		return "Lax"
	case SameSiteStrict:
		return "Strict"
	default:
		return ""
	}
}

// Normalized returns s, defaulting empty string to SameSiteUnspecified.
func (s SameSite) Normalized() SameSite {
	if s == "" {
		return SameSiteUnspecified
	}
	return s
}

// SourceScheme records which scheme originally set a cookie (Chromium's source_scheme column).
type SourceScheme string

const (
	// SourceSchemeUnspecified means the source scheme was unknown or not recorded.
	SourceSchemeUnspecified SourceScheme = "unspecified"
	// SourceSchemeNonSecure means the cookie was set over HTTP.
	SourceSchemeNonSecure SourceScheme = "non_secure"
	// SourceSchemeSecure means the cookie was set over HTTPS.
	SourceSchemeSecure SourceScheme = "secure"
)

// Normalized returns s, defaulting empty string to SourceSchemeUnspecified.
func (s SourceScheme) Normalized() SourceScheme {
	if s == "" {
		return SourceSchemeUnspecified
	}
	return s
}

// Role describes what the hub permits a machine to do with cookies.
type Role string

const (
	// RoleOff disables cookie sync for the machine.
	RoleOff Role = "off"
	// RoleSource allows reading and uploading cookies (with local source consent).
	RoleSource Role = "source"
	// RoleSink allows pulling and injecting cookies into the sink browser.
	RoleSink Role = "sink"
	// RoleBoth allows both source and sink roles.
	RoleBoth Role = "both"
)

// Sources reports whether the role includes sourcing cookies.
func (r Role) Sources() bool {
	return r == RoleSource || r == RoleBoth
}

// Sinks reports whether the role includes receiving cookies as a sink.
func (r Role) Sinks() bool {
	return r == RoleSink || r == RoleBoth
}

// Slug returns the wire representation of r.
func (r Role) Slug() string {
	if r == "" {
		return string(RoleOff)
	}
	return string(r)
}

// Consent records local machine opt-in reported on each sync.
type Consent struct {
	Source bool `json:"source"`
	Sink   bool `json:"sink"`
}

// Mode controls how a policy handles domains not matched by any rule.
type Mode string

const (
	// ModeAllowlist syncs only domains matched by a Keep rule.
	ModeAllowlist Mode = "allowlist"
	// ModeBlocklist syncs every domain unless revoked or hard-blocked.
	ModeBlocklist Mode = "blocklist"
)

// Verdict is a rule's decision for a domain or cookie.
type Verdict string

const (
	// VerdictKeep keeps/syncs matching cookies.
	VerdictKeep Verdict = "keep"
	// VerdictRevoke blocks/revokes matching cookies.
	VerdictRevoke Verdict = "revoke"
)

// Status describes a domain's effective sync state.
type Status string

const (
	// StatusKept means the domain is synced.
	StatusKept Status = "kept"
	// StatusRevoked means the domain is blocked/revoked.
	StatusRevoked Status = "revoked"
	// StatusNotSynced means the domain is neither kept nor blocked.
	StatusNotSynced Status = "not_synced"
)

// KeyringIssue describes why a Chromium Safe Storage keyring lookup failed.
type KeyringIssue string

const (
	// KeyringIssueToolMissing means neither secret-tool nor kwallet-query is installed on Linux.
	KeyringIssueToolMissing KeyringIssue = "tool_missing"
	// KeyringIssueUnavailable means the Linux keyring tool ran but found no unlocked password.
	KeyringIssueUnavailable KeyringIssue = "unavailable"
	// KeyringIssueKeychainDenied means macOS Keychain denied or timed out the lookup.
	KeyringIssueKeychainDenied KeyringIssue = "keychain_denied"
)

// CookieKey uniquely identifies a cookie by normalized domain, name, and path.
type CookieKey struct {
	Domain string `json:"domain"`
	Name   string `json:"name"`
	Path   string `json:"path"`
}

// CookieID pairs a CookieKey with its host-only flag, matching Rust's (CookieKey, bool).
type CookieID struct {
	Key      CookieKey
	HostOnly bool
}

// CompareCookieID orders two CookieIDs deterministically (domain, name, path, host_only).
func CompareCookieID(a, b CookieID) int {
	if c := strings.Compare(a.Key.Domain, b.Key.Domain); c != 0 {
		return c
	}
	if c := strings.Compare(a.Key.Name, b.Key.Name); c != 0 {
		return c
	}
	if c := strings.Compare(a.Key.Path, b.Key.Path); c != 0 {
		return c
	}
	if a.HostOnly == b.HostOnly {
		return 0
	}
	if !a.HostOnly {
		return -1
	}
	return 1
}

// CookieMeta holds every cookie attribute except its secret value.
type CookieMeta struct {
	Key          CookieKey    `json:"-"`
	HostOnly     bool         `json:"host_only"`
	Secure       bool         `json:"secure"`
	HTTPOnly     bool         `json:"http_only"`
	SameSite     SameSite     `json:"same_site"`
	Expires      *int64       `json:"expires"`
	BoundHint    bool         `json:"bound_hint"`
	SourceScheme SourceScheme `json:"source_scheme"`
}

type cookieMetaWire struct {
	Domain       string       `json:"domain"`
	Name         string       `json:"name"`
	Path         string       `json:"path"`
	HostOnly     bool         `json:"host_only"`
	Secure       bool         `json:"secure"`
	HTTPOnly     bool         `json:"http_only"`
	SameSite     SameSite     `json:"same_site"`
	Expires      *int64       `json:"expires"`
	BoundHint    bool         `json:"bound_hint"`
	SourceScheme SourceScheme `json:"source_scheme"`
}

// MarshalJSON flattens CookieKey into CookieMeta matching Rust's #[serde(flatten)].
func (m CookieMeta) MarshalJSON() ([]byte, error) {
	w := cookieMetaWire{
		Domain:       m.Key.Domain,
		Name:         m.Key.Name,
		Path:         m.Key.Path,
		HostOnly:     m.HostOnly,
		Secure:       m.Secure,
		HTTPOnly:     m.HTTPOnly,
		SameSite:     m.SameSite.Normalized(),
		Expires:      m.Expires,
		BoundHint:    m.BoundHint,
		SourceScheme: m.SourceScheme.Normalized(),
	}
	return json.Marshal(w)
}

// UnmarshalJSON parses flattened CookieMeta wire JSON, defaulting omitted
// same_site and source_scheme to unspecified for backwards compatibility.
func (m *CookieMeta) UnmarshalJSON(data []byte) error {
	var w cookieMetaWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	m.Key = CookieKey{
		Domain: w.Domain,
		Name:   w.Name,
		Path:   w.Path,
	}
	m.HostOnly = w.HostOnly
	m.Secure = w.Secure
	m.HTTPOnly = w.HTTPOnly
	m.SameSite = w.SameSite.Normalized()
	m.Expires = w.Expires
	m.BoundHint = w.BoundHint
	m.SourceScheme = w.SourceScheme.Normalized()
	return nil
}

// Validate checks cookie metadata and value length without inspecting the value itself.
func (m CookieMeta) Validate(valueLen int) error {
	k := m.Key
	if len(k.Domain) > MaxDomain {
		return ErrBadDomain
	}
	norm, err := NormalizeDomain(k.Domain)
	if err != nil {
		return err
	}
	if norm != k.Domain {
		return ErrBadDomain
	}
	if len(k.Name) == 0 || len(k.Name) > MaxName {
		return ErrBadName
	}
	for _, r := range k.Name {
		if isCTL(r) || r == ';' || r == '=' || isRustWhitespace(r) {
			return ErrBadName
		}
	}
	if !strings.HasPrefix(k.Path, "/") || len(k.Path) > MaxPath {
		return ErrBadPath
	}
	for _, r := range k.Path {
		if isCTL(r) || r == ';' {
			return ErrBadPath
		}
	}
	if len(k.Name)+valueLen > MaxValue {
		return ErrTooLong
	}
	if m.SameSite.Normalized() == SameSiteNone && !m.Secure {
		return ErrInsecureSameSiteNone
	}
	lower := strings.ToLower(k.Name)
	securePrefix := strings.HasPrefix(lower, "__secure-") && !m.Secure
	hostPrefix := strings.HasPrefix(lower, "__host-") && (!m.Secure || !m.HostOnly || k.Path != "/")
	if securePrefix || hostPrefix {
		return fmt.Errorf("%w: %s", ErrBadPrefix, k.Domain)
	}
	return nil
}

// Rule matches a domain pattern and applies a Verdict.
type Rule struct {
	Pattern string  `json:"pattern"`
	Verdict Verdict `json:"verdict"`
}

// Policy holds the owner's cookie sync rules and version.
type Policy struct {
	Mode    Mode        `json:"mode"`
	Rules   []Rule      `json:"rules"`
	Revoked []CookieKey `json:"revoked"`
	Version uint64      `json:"version"`
}

// EffectiveMode returns p.Mode, defaulting empty to ModeAllowlist.
func (p Policy) EffectiveMode() Mode {
	if p.Mode == "" {
		return ModeAllowlist
	}
	return p.Mode
}

// TombstoneKind discriminates Tombstone variants.
type TombstoneKind uint8

const (
	// TombstoneAll deletes every cookie this sink injected.
	TombstoneAll TombstoneKind = iota
	// TombstoneDomain deletes every injected cookie for Domain.
	TombstoneDomain
	// TombstoneCookie deletes one injected cookie by Key.
	TombstoneCookie
)

// Tombstone instructs a sink to remove previously injected cookies.
type Tombstone struct {
	Kind   TombstoneKind
	Domain string
	Cookie CookieKey
}

// MarshalJSON encodes Tombstone in Rust's externally-tagged enum JSON format.
func (t Tombstone) MarshalJSON() ([]byte, error) {
	switch t.Kind {
	case TombstoneAll:
		return json.Marshal("all")
	case TombstoneDomain:
		return json.Marshal(struct {
			Domain string `json:"domain"`
		}{Domain: t.Domain})
	case TombstoneCookie:
		return json.Marshal(struct {
			Cookie CookieKey `json:"cookie"`
		}{Cookie: t.Cookie})
	default:
		return nil, fmt.Errorf("unknown tombstone kind %d", t.Kind)
	}
}

// UnmarshalJSON decodes Rust's externally-tagged Tombstone JSON format.
func (t *Tombstone) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		if s == "all" {
			*t = Tombstone{Kind: TombstoneAll}
			return nil
		}
		return fmt.Errorf("unknown tombstone string %q", s)
	}
	var obj struct {
		Domain *string    `json:"domain"`
		Cookie *CookieKey `json:"cookie"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	if obj.Domain != nil {
		*t = Tombstone{Kind: TombstoneDomain, Domain: *obj.Domain}
		return nil
	}
	if obj.Cookie != nil {
		*t = Tombstone{Kind: TombstoneCookie, Cookie: *obj.Cookie}
		return nil
	}
	return errors.New("invalid tombstone object")
}

// SeenDomain reports a domain a source machine holds cookies for and their count.
type SeenDomain struct {
	Domain  string `json:"domain"`
	Cookies uint32 `json:"cookies"`
}

// SourceStatus reports safe source-read status counts (never cookie names or values).
type SourceStatus struct {
	NoBrowsers    bool          `json:"no_browsers"`
	Undecryptable uint32        `json:"undecryptable"`
	KeyringIssue  *KeyringIssue `json:"keyring_issue,omitempty"`
	ReadAt        *int64        `json:"read_at,omitempty"`
}

// SinkStatus reports safe sink browser status to the hub.
type SinkStatus struct {
	Browser    Browser `json:"browser"`
	Open       bool    `json:"open"`
	InjectedAt *int64  `json:"injected_at"`
	CDPPort    *uint16 `json:"cdp_port,omitempty"`
}

// PolicyAnswer is the hub's response to GET /api/cookies/policy (also embedded in SyncAnswer).
type PolicyAnswer struct {
	Protocol       uint32   `json:"protocol"`
	Enabled        bool     `json:"enabled"`
	Role           Role     `json:"role"`
	Browser        *Browser `json:"browser"`
	Policy         Policy   `json:"policy"`
	HardBlockHosts []string `json:"hard_block_hosts"`
	HardBlockNames []string `json:"hard_block_names"`
}

// DiscoveredCookieDomain is a single domain discovered without decryption.
type DiscoveredCookieDomain struct {
	Domain   string    `json:"domain"`
	Browsers []Browser `json:"browsers,omitempty"`
}

var (
	processSaltOnce sync.Once
	processSalt     [16]byte
)

func getProcessSalt() [16]byte {
	processSaltOnce.Do(func() {
		if _, err := rand.Read(processSalt[:]); err != nil {
			// Fallback to deterministic zero only if CSPRNG fails (should never happen on Unix).
			clear(processSalt[:])
		}
	})
	return processSalt
}

// Cookie holds one cookie read from a browser store: its metadata, its secret value,
// its byte length, and a process-salted SHA-256 digest for in-memory change detection.
type Cookie struct {
	Meta   CookieMeta
	Value  *crypto.SecretBytes
	Len    int
	digest [32]byte
}

// NewCookie validates UTF-8 and builds a Cookie holding a copy of raw in SecretBytes.
// Returns (nil, false) if raw is not valid UTF-8.
func NewCookie(meta CookieMeta, raw []byte) (*Cookie, bool) {
	if !utf8.Valid(raw) {
		return nil, false
	}
	salt := getProcessSalt()
	h := sha256.New()
	_, _ = h.Write(salt[:])
	_, _ = h.Write(raw)
	var digest [32]byte
	h.Sum(digest[:0])
	return &Cookie{
		Meta:   meta,
		Value:  crypto.NewSecretBytes(raw),
		Len:    len(raw),
		digest: digest,
	}, true
}

// Zero wipes the cookie's secret value from memory.
func (c *Cookie) Zero() {
	if c == nil {
		return
	}
	c.Value.Zero()
	clear(c.digest[:])
}

// String redacts Cookie so values can never leak into logs or format strings.
func (c Cookie) String() string {
	return fmt.Sprintf("Cookie{%s/%s len=%d}", c.Meta.Key.Domain, c.Meta.Key.Name, c.Len)
}

// GoString redacts Cookie in %#v formatting.
func (c Cookie) GoString() string {
	return c.String()
}

// Harvest is the result of reading one browser cookie store.
type Harvest struct {
	Cookies       []*Cookie
	Skipped       int
	Undecryptable int
	KeyringIssue  *KeyringIssue
	Schema        int64
	Kinds         map[Kind]int
}

// Zero wipes every cookie value held in the Harvest.
func (h *Harvest) Zero() {
	if h == nil {
		return
	}
	for _, c := range h.Cookies {
		c.Zero()
	}
	h.Cookies = nil
}

// NormalizeDomain normalizes a cookie host to lowercase ASCII without a leading dot,
// rejecting IP literals, localhost, non-ASCII, and malformed labels.
func NormalizeDomain(raw string) (string, error) {
	if strings.HasPrefix(raw, "[") || strings.ContainsRune(raw, ':') {
		return "", ErrIPLiteral
	}
	d := strings.TrimPrefix(raw, ".")
	if len(d) == 0 || len(d) > MaxDomain || !isASCII(d) {
		return "", ErrBadDomain
	}
	d = strings.ToLower(d)
	labels := strings.Split(d, ".")
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return "", ErrBadDomain
		}
		for i := range len(l) {
			b := l[i]
			validByte := (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-'
			if !validByte {
				return "", ErrBadDomain
			}
		}
	}
	last := labels[len(labels)-1]
	if isAllASCIIDigits(last) {
		return "", ErrIPLiteral
	}
	if addr, err := netip.ParseAddr(d); err == nil && addr.Is4() {
		return "", ErrIPLiteral
	}
	if d == "localhost" || strings.HasSuffix(d, ".localhost") {
		return "", ErrIPLiteral
	}
	return d, nil
}

func patternOf(pattern string) string {
	p := strings.TrimSpace(pattern)
	p = strings.TrimPrefix(p, "*.")
	p = strings.TrimPrefix(p, ".")
	return strings.ToLower(p)
}

func within(domain, host string) bool {
	if host == "" {
		return false
	}
	if domain == host {
		return true
	}
	return len(domain) > len(host) &&
		strings.HasSuffix(domain, host) &&
		domain[len(domain)-len(host)-1] == '.'
}

// RuleMatches reports whether pattern ("github.com", "*.github.com", or ".github.com")
// covers domain or any subdomain of it.
func RuleMatches(pattern, domain string) bool {
	return within(strings.ToLower(domain), patternOf(pattern))
}

// Decides returns the policy verdict for one cookie key.
func (p Policy) Decides(key CookieKey, hardBlockHosts, hardBlockNames []string) Verdict {
	domain := strings.ToLower(key.Domain)
	for _, h := range hardBlockHosts {
		if within(domain, strings.ToLower(h)) {
			return VerdictRevoke
		}
	}
	for _, n := range hardBlockNames {
		if strings.EqualFold(n, key.Name) {
			return VerdictRevoke
		}
	}
	for _, r := range p.Revoked {
		if strings.EqualFold(r.Domain, domain) && r.Name == key.Name && r.Path == key.Path {
			return VerdictRevoke
		}
	}
	if v, ok := p.RuleFor(domain); ok {
		return v
	}
	if p.EffectiveMode() == ModeBlocklist {
		return VerdictKeep
	}
	return VerdictRevoke
}

// RuleFor returns the most specific rule's verdict for domain, if any matches.
// Longer pattern wins; VerdictRevoke wins ties.
func (p Policy) RuleFor(domain string) (Verdict, bool) {
	found := false
	bestLen := -1
	var bestVerdict Verdict
	for _, r := range p.Rules {
		if !RuleMatches(r.Pattern, domain) {
			continue
		}
		plen := len(patternOf(r.Pattern))
		if !found || plen > bestLen || (plen == bestLen && r.Verdict == VerdictRevoke && bestVerdict != VerdictRevoke) {
			found = true
			bestLen = plen
			bestVerdict = r.Verdict
		}
	}
	return bestVerdict, found
}

// MayKeepAny reports whether any domain can match this policy.
func (p Policy) MayKeepAny() bool {
	if p.EffectiveMode() == ModeBlocklist {
		return true
	}
	for _, r := range p.Rules {
		if r.Verdict == VerdictKeep {
			return true
		}
	}
	return false
}

// MayObserve reports whether domain may be read or reported in seen under this policy.
func (p Policy) MayObserve(domain string, hardBlockHosts []string) bool {
	lower := strings.ToLower(domain)
	for _, h := range hardBlockHosts {
		if within(lower, strings.ToLower(h)) {
			return false
		}
	}
	if p.EffectiveMode() == ModeBlocklist {
		return true
	}
	return p.DomainStatus(lower, hardBlockHosts) == StatusKept
}

// DomainStatus returns the effective Status for domain.
func (p Policy) DomainStatus(domain string, hardBlockHosts []string) Status {
	lower := strings.ToLower(domain)
	for _, h := range hardBlockHosts {
		if within(lower, strings.ToLower(h)) {
			return StatusRevoked
		}
	}
	v, hasRule := p.RuleFor(lower)
	if hasRule {
		if v == VerdictRevoke {
			return StatusRevoked
		}
		return StatusKept
	}
	if p.EffectiveMode() == ModeBlocklist {
		return StatusKept
	}
	return StatusNotSynced
}

// MayBeDeviceBound reports whether a cookie may be device-bound (DBSC).
func MayBeDeviceBound(domain, name string) bool {
	return (name == "__Secure-1PSIDTS" || name == "__Secure-3PSIDTS") &&
		within(strings.ToLower(domain), "google.com")
}

// FirefoxExpiry converts Firefox moz_cookies.expiry to Unix seconds (nil for session cookies).
func FirefoxExpiry(raw int64) *int64 {
	if raw <= 0 {
		return nil
	}
	v := raw
	if v > 100_000_000_000 {
		v /= 1000
	}
	return &v
}

// ChromiumExpiry converts Chromium expires_utc (microseconds since 1601) to Unix seconds.
func ChromiumExpiry(usSince1601 int64, hasExpires bool) *int64 {
	if !hasExpires || usSince1601 <= 0 {
		return nil
	}
	v := usSince1601/1_000_000 - 11_644_473_600
	return &v
}

// Expired reports whether meta has expired at nowUnix. Session cookies never expire.
func Expired(meta CookieMeta, nowUnix int64) bool {
	return meta.Expires != nil && *meta.Expires <= nowUnix
}

var discoveryInternalSuffixes = [...]string{
	"local",
	"internal",
	"lan",
	"home",
	"corp",
	"intranet",
	"arpa",
	"onion",
	"invalid",
	"localdomain",
	"ts.net",
}

var twoLabelPublicSuffixes = [...]string{
	"co.uk",
	"org.uk",
	"ac.uk",
	"gov.uk",
	"com.au",
	"net.au",
	"org.au",
	"gov.au",
	"co.jp",
	"ne.jp",
	"or.jp",
	"go.jp",
	"co.nz",
	"co.za",
	"com.br",
	"com.cn",
	"com.mx",
	"co.kr",
	"com.sg",
	"com.hk",
	"com.tw",
	"co.in",
	"com.tr",
	"com.ar",
	"co.il",
	"com.pl",
	"com.ua",
	"gc.ca",
	"gov.ca",
	"github.io",
	"pages.dev",
	"vercel.app",
	"netlify.app",
	"workers.dev",
	"fly.dev",
	"web.app",
	"firebaseapp.com",
	"herokuapp.com",
	"onrender.com",
}

var defaultBlockedCookieDomains = [...]string{
	// Banking, cards & brokerages
	"chase.com",
	"bankofamerica.com",
	"wellsfargo.com",
	"citi.com",
	"citibank.com",
	"capitalone.com",
	"usbank.com",
	"pnc.com",
	"tdbank.com",
	"td.com",
	"schwab.com",
	"fidelity.com",
	"vanguard.com",
	"morganstanley.com",
	"goldmansachs.com",
	"americanexpress.com",
	"amex.com",
	"discover.com",
	"ally.com",
	"sofi.com",
	"chime.com",
	"mercury.com",
	"brex.com",
	"ramp.com",
	"hsbc.com",
	"barclays.co.uk",
	"lloydsbank.co.uk",
	"natwest.com",
	"monzo.com",
	"revolut.com",
	"wise.com",
	"paypal.com",
	"venmo.com",
	"cash.app",
	"stripe.com",
	"plaid.com",
	"robinhood.com",
	"coinbase.com",
	"kraken.com",
	"binance.com",
	"interactivebrokers.com",
	"etrade.com",
	"wealthfront.com",
	"betterment.com",
	"intuit.com",
	"turbotax.com",
	"creditkarma.com",
	"experian.com",
	"equifax.com",
	"transunion.com",
	// Password managers, email vaults & SSO/identity providers
	"1password.com",
	"1password.eu",
	"1password.ca",
	"bitwarden.com",
	"bitwarden.eu",
	"lastpass.com",
	"dashlane.com",
	"nordpass.com",
	"proton.me",
	"protonmail.com",
	"okta.com",
	"auth0.com",
	"duosecurity.com",
	"duo.com",
	"yubico.com",
	"login.gov",
	"id.me",
	// Health
	"mychart.com",
	"healthcare.gov",
}

// IsSensitiveCookieDomain reports whether domain is on the default sensitive-domain
// blocklist and must never be surfaced by browser cookie discovery.
func IsSensitiveCookieDomain(domain string) bool {
	d := strings.TrimPrefix(strings.TrimSpace(domain), ".")
	if d == "" {
		return true
	}
	lower := strings.ToLower(d)
	for _, blocked := range defaultBlockedCookieDomains {
		if within(lower, blocked) {
			return true
		}
	}
	labels := strings.Split(lower, ".")
	if len(labels) > 0 {
		tld := labels[len(labels)-1]
		if tld == "gov" || tld == "mil" {
			return true
		}
	}
	if len(labels) >= 2 && labels[len(labels)-2] == "gov" {
		return true
	}
	for _, label := range labels {
		if label == "bank" || label == "banking" || label == "creditunion" || label == "onlinebanking" {
			return true
		}
		for part := range strings.SplitSeq(label, "-") {
			if part == "bank" || part == "banking" || part == "creditunion" {
				return true
			}
		}
	}
	return false
}

func registrableSiteDomain(normalized string) string {
	stripped := strings.TrimPrefix(normalized, "www.")
	labels := strings.Split(stripped, ".")
	if len(labels) <= 2 {
		return stripped
	}
	lastTwo := labels[len(labels)-2] + "." + labels[len(labels)-1]
	if slices.Contains(twoLabelPublicSuffixes[:], lastTwo) {
		return labels[len(labels)-3] + "." + lastTwo
	}
	return lastTwo
}

// NormalizeDiscoveredCookieDomain normalizes and validates a raw browser cookie host
// for zero-decryption discovery.
func NormalizeDiscoveredCookieDomain(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	for _, r := range trimmed {
		if isCTL(r) || isRustWhitespace(r) {
			return "", false
		}
	}
	if secret.LooksLikeSecret(trimmed) || secret.KeyLikeName(trimmed) {
		return "", false
	}
	normalized, err := NormalizeDomain(trimmed)
	if err != nil || !strings.ContainsRune(normalized, '.') {
		return "", false
	}
	for _, suffix := range discoveryInternalSuffixes {
		if within(normalized, suffix) {
			return "", false
		}
	}
	if IsSensitiveCookieDomain(normalized) {
		return "", false
	}
	site := registrableSiteDomain(normalized)
	if !strings.ContainsRune(site, '.') || len(site) > MaxDomain {
		return "", false
	}
	for _, suffix := range discoveryInternalSuffixes {
		if within(site, suffix) {
			return "", false
		}
	}
	if IsSensitiveCookieDomain(site) || secret.LooksLikeSecret(site) || secret.KeyLikeName(site) {
		return "", false
	}
	return site, true
}

// SanitizeDiscoveredCookieDomains normalizes, deduplicates, sorts, and caps discovered domains.
func SanitizeDiscoveredCookieDomains(raw []DiscoveredCookieDomain) []DiscoveredCookieDomain {
	byDomain := make(map[string]map[Browser]struct{})
	for _, item := range raw {
		domain, ok := NormalizeDiscoveredCookieDomain(item.Domain)
		if !ok {
			continue
		}
		bset, exists := byDomain[domain]
		if !exists {
			if len(byDomain) >= MaxDiscoveredCookieDomains {
				continue
			}
			bset = make(map[Browser]struct{})
			byDomain[domain] = bset
		}
		limit := min(len(item.Browsers), len(AllBrowsers))
		for _, b := range item.Browsers[:limit] {
			bset[b] = struct{}{}
		}
	}
	domains := make([]string, 0, len(byDomain))
	for d := range byDomain {
		domains = append(domains, d)
	}
	slices.Sort(domains)
	if len(domains) > MaxDiscoveredCookieDomains {
		domains = domains[:MaxDiscoveredCookieDomains]
	}
	out := make([]DiscoveredCookieDomain, 0, len(domains))
	for _, d := range domains {
		browsers := make([]Browser, 0, len(byDomain[d]))
		for b := range byDomain[d] {
			browsers = append(browsers, b)
		}
		slices.SortFunc(browsers, compareBrowserOrder)
		out = append(out, DiscoveredCookieDomain{
			Domain:   d,
			Browsers: browsers,
		})
	}
	return out
}

func browserRank(b Browser) int {
	// Match Rust Browser enum declaration order (Firefox, Zen, LibreWolf, Floorp, Chrome, Chromium, Brave, Edge, Arc, Dia, Ardia, Safari).
	switch b {
	case BrowserFirefox:
		return 0
	case BrowserZen:
		return 1
	case BrowserLibreWolf:
		return 2
	case BrowserFloorp:
		return 3
	case BrowserChrome:
		return 4
	case BrowserChromium:
		return 5
	case BrowserBrave:
		return 6
	case BrowserEdge:
		return 7
	case BrowserArc:
		return 8
	case BrowserDia:
		return 9
	case BrowserArdia:
		return 10
	case BrowserSafari:
		return 11
	default:
		return 99
	}
}

func compareBrowserOrder(a, b Browser) int {
	ra, rb := browserRank(a), browserRank(b)
	if ra < rb {
		return -1
	}
	if ra > rb {
		return 1
	}
	return strings.Compare(string(a), string(b))
}

func isCTL(r rune) bool {
	return r < 0x20 || r == 0x7f
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isRustWhitespace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' ||
		r == 0x85 || r == 0xA0 || r == 0x1680 ||
		(r >= 0x2000 && r <= 0x200A) || r == 0x2028 || r == 0x2029 || r == 0x202F ||
		r == 0x205F || r == 0x3000
}
