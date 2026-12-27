// Package cookies implements Mixtape's pure cookie sync rules, policy engine,
// domain normalization and discovery filtering, wire DTOs, and the CookieStore port
// (Decision 0110).
//
// Metadata types (CookieMeta, CookieIndex, Policy, CookieStore) never hold cookie
// values. Wire transfer envelopes (WireCookie) wrap cookie values in kernel.SecretString
// so they cannot leak into fmt formatting or metadata persistence.
package cookies

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/secret"
)

const (
	// Protocol is the cookie protocol version spoken on /api/cookies/*.
	Protocol uint32 = 1
	// MaxValue is the maximum combined name + value length in bytes.
	MaxValue = 4096
	// MaxName is the maximum cookie name length in bytes.
	MaxName = 256
	// MaxPath is the maximum cookie path length in bytes.
	MaxPath = 1024
	// MaxDomain is the maximum domain length in bytes (DNS limit).
	MaxDomain = 253
	// MaxCookiesPerPush is the maximum cookies one sync push may carry.
	MaxCookiesPerPush = 5000
	// MaxDomains is the maximum domains one push may name (cookies and seen together).
	MaxDomains = 2000
	// MaxBody is the maximum request body size /api/cookies/sync reads.
	MaxBody = 4 << 20
	// MaxDiscoveredCookieDomains is the cap on discovered browser cookie domains per machine.
	MaxDiscoveredCookieDomains = 200
)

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
	"co.uk", "org.uk", "ac.uk", "gov.uk",
	"com.au", "net.au", "org.au", "gov.au",
	"co.jp", "ne.jp", "or.jp", "go.jp",
	"co.nz", "co.za", "com.br", "com.cn",
	"com.mx", "co.kr", "com.sg", "com.hk",
	"com.tw", "co.in", "com.tr", "com.ar",
	"co.il", "com.pl", "com.ua", "gc.ca", "gov.ca",
	"github.io", "pages.dev", "vercel.app", "netlify.app",
	"workers.dev", "fly.dev", "web.app", "firebaseapp.com",
	"herokuapp.com", "onrender.com",
}

var defaultBlockedCookieDomains = [...]string{
	// Banking, cards & brokerages
	"chase.com", "bankofamerica.com", "wellsfargo.com", "citi.com", "citibank.com",
	"capitalone.com", "usbank.com", "pnc.com", "tdbank.com", "td.com",
	"schwab.com", "fidelity.com", "vanguard.com", "morganstanley.com", "goldmansachs.com",
	"americanexpress.com", "amex.com", "discover.com", "ally.com", "sofi.com",
	"chime.com", "mercury.com", "brex.com", "ramp.com", "hsbc.com",
	"barclays.co.uk", "lloydsbank.co.uk", "natwest.com", "monzo.com", "revolut.com",
	"wise.com", "paypal.com", "venmo.com", "cash.app", "stripe.com",
	"plaid.com", "robinhood.com", "coinbase.com", "kraken.com", "binance.com",
	"interactivebrokers.com", "etrade.com", "wealthfront.com", "betterment.com",
	"intuit.com", "turbotax.com", "creditkarma.com", "experian.com", "equifax.com",
	"transunion.com",
	// Password managers, email vaults & SSO/identity providers
	"1password.com", "1password.eu", "1password.ca", "bitwarden.com", "bitwarden.eu",
	"lastpass.com", "dashlane.com", "nordpass.com", "proton.me", "protonmail.com",
	"okta.com", "auth0.com", "duosecurity.com", "duo.com", "yubico.com",
	"login.gov", "id.me",
	// Health
	"mychart.com", "healthcare.gov",
}

// DiscoveredCookieDomain is one domain discovered read-only (zero decryption)
// from a machine's local browser cookie stores.
type DiscoveredCookieDomain struct {
	Domain   string    `json:"domain"`
	Browsers []Browser `json:"browsers,omitempty"`
}

// BrowserFamily classifies how a browser stores cookies.
type BrowserFamily string

const (
	// BrowserFamilyFirefox stores plain cookie values in cookies.sqlite.
	BrowserFamilyFirefox BrowserFamily = "firefox"
	// BrowserFamilyChromium stores keyring-encrypted cookie values and injects via CDP.
	BrowserFamilyChromium BrowserFamily = "chromium"
	// BrowserFamilySafari pushes cookies site-by-site via the Mixtape Safari Web Extension.
	BrowserFamilySafari BrowserFamily = "safari"
)

// Browser identifies a browser supported by cookie sync.
type Browser string

const (
	// BrowserFirefox is Mozilla Firefox.
	BrowserFirefox Browser = "firefox"
	// BrowserZen is Zen Browser.
	BrowserZen Browser = "zen"
	// BrowserLibreWolf is LibreWolf.
	BrowserLibreWolf Browser = "librewolf"
	// BrowserFloorp is Floorp.
	BrowserFloorp Browser = "floorp"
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
	// BrowserSafari is Apple Safari.
	BrowserSafari Browser = "safari"
)

// AllBrowsers returns every browser in canonical UI listing order.
func AllBrowsers() [12]Browser {
	return [12]Browser{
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
}

// Family returns the cookie store family for b.
func (b Browser) Family() BrowserFamily {
	switch b {
	case BrowserFirefox, BrowserZen, BrowserLibreWolf, BrowserFloorp:
		return BrowserFamilyFirefox
	case BrowserChrome, BrowserChromium, BrowserBrave, BrowserEdge,
		BrowserArc, BrowserDia, BrowserArdia:
		return BrowserFamilyChromium
	case BrowserSafari:
		return BrowserFamilySafari
	}
	return ""
}

// Name returns the display name of b ("Chrome", "LibreWolf", "Safari").
func (b Browser) Name() string {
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
	}
	return ""
}

// Slug returns the lowercase wire identifier of b.
func (b Browser) Slug() string {
	switch b {
	case BrowserFirefox:
		return "firefox"
	case BrowserZen:
		return "zen"
	case BrowserLibreWolf:
		return "librewolf"
	case BrowserFloorp:
		return "floorp"
	case BrowserChrome:
		return "chrome"
	case BrowserChromium:
		return "chromium"
	case BrowserBrave:
		return "brave"
	case BrowserEdge:
		return "edge"
	case BrowserArc:
		return "arc"
	case BrowserDia:
		return "dia"
	case BrowserArdia:
		return "ardia"
	case BrowserSafari:
		return "safari"
	}
	return ""
}

// Rank returns the canonical enum ordering matching Rust's derived Ord on Browser
// (Firefox family first, then Chromium family, then Safari).
func (b Browser) Rank() int {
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
	}
	return 100
}

// BrowserFromSlug parses a lowercase wire browser slug.
func BrowserFromSlug(slug string) (Browser, bool) {
	for _, b := range AllBrowsers() {
		if b.Slug() == slug {
			return b, true
		}
	}
	return "", false
}

// UnmarshalJSON validates that a browser slug is known.
func (b *Browser) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, ok := BrowserFromSlug(raw)
	if !ok {
		return fmt.Errorf("unknown browser %q", raw)
	}
	*b = parsed
	return nil
}

// SameSite is a cookie's SameSite attribute.
type SameSite string

const (
	// SameSiteUnspecified indicates no SameSite attribute was set.
	SameSiteUnspecified SameSite = "unspecified"
	// SameSiteNone sends the cookie on cross-site requests (requires Secure).
	SameSiteNone SameSite = "none"
	// SameSiteLax is the default modern browser behavior.
	SameSiteLax SameSite = "lax"
	// SameSiteStrict restricts cookies to first-party contexts only.
	SameSiteStrict SameSite = "strict"
)

// Label returns the capitalized label ("Lax", "Strict", "None") or "" when unspecified.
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
	}
	return ""
}

// MarshalJSON defaults an empty zero value to "unspecified".
func (s SameSite) MarshalJSON() ([]byte, error) {
	if s == "" {
		return json.Marshal(string(SameSiteUnspecified))
	}
	return json.Marshal(string(s))
}

// UnmarshalJSON validates the SameSite wire string.
func (s *SameSite) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch SameSite(raw) {
	case SameSiteUnspecified:
		*s = SameSiteUnspecified
	case SameSiteNone:
		*s = SameSiteNone
	case SameSiteLax:
		*s = SameSiteLax
	case SameSiteStrict:
		*s = SameSiteStrict
	default:
		return fmt.Errorf("unknown same_site %q", raw)
	}
	return nil
}

// Role describes what the owner lets one machine do with cookies.
type Role string

const (
	// RoleOff disables cookie sync for this machine.
	RoleOff Role = "off"
	// RoleSource reads cookies from this machine's browser and sends them to the hub.
	RoleSource Role = "source"
	// RoleSink injects the hub's kept cookies into this machine's sink browser.
	RoleSink Role = "sink"
	// RoleBoth enables both source and sink roles.
	RoleBoth Role = "both"
)

// Sources returns true if this role reads cookies from the machine.
func (r Role) Sources() bool {
	switch r {
	case RoleSource, RoleBoth:
		return true
	case RoleOff, RoleSink:
		return false
	}
	return false
}

// Sinks returns true if this role injects cookies into the machine.
func (r Role) Sinks() bool {
	switch r {
	case RoleSink, RoleBoth:
		return true
	case RoleOff, RoleSource:
		return false
	}
	return false
}

// Slug returns the canonical wire string for r.
func (r Role) Slug() string {
	switch r {
	case RoleOff:
		return "off"
	case RoleSource:
		return "source"
	case RoleSink:
		return "sink"
	case RoleBoth:
		return "both"
	}
	return "off"
}

// RoleFromSlug parses a canonical wire role string.
func RoleFromSlug(slug string) (Role, bool) {
	switch Role(slug) {
	case RoleOff:
		return RoleOff, true
	case RoleSource:
		return RoleSource, true
	case RoleSink:
		return RoleSink, true
	case RoleBoth:
		return RoleBoth, true
	default:
		return "", false
	}
}

// MarshalJSON defaults the zero value to "off".
func (r Role) MarshalJSON() ([]byte, error) {
	return json.Marshal(r.Slug())
}

// UnmarshalJSON validates the wire role string.
func (r *Role) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, ok := RoleFromSlug(raw)
	if !ok {
		return fmt.Errorf("unknown role %q", raw)
	}
	*r = parsed
	return nil
}

// Consent records local machine opt-in flags reported with every sync.
type Consent struct {
	Source bool `json:"source"`
	Sink   bool `json:"sink"`
}

// Mode controls what a Policy does with a domain that no rule names.
type Mode string

const (
	// ModeAllowlist syncs only domains explicitly kept by a rule.
	ModeAllowlist Mode = "allowlist"
	// ModeBlocklist syncs every non-hard-blocked domain unless revoked.
	ModeBlocklist Mode = "blocklist"
)

// MarshalJSON defaults the zero value to "allowlist".
func (m Mode) MarshalJSON() ([]byte, error) {
	if m == "" {
		return json.Marshal(string(ModeAllowlist))
	}
	return json.Marshal(string(m))
}

// UnmarshalJSON validates the wire mode string.
func (m *Mode) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch Mode(raw) {
	case ModeAllowlist:
		*m = ModeAllowlist
	case ModeBlocklist:
		*m = ModeBlocklist
	default:
		return fmt.Errorf("unknown cookie policy mode %q", raw)
	}
	return nil
}

// Verdict is a policy rule's decision for a cookie or domain.
type Verdict string

const (
	// VerdictKeep allows syncing.
	VerdictKeep Verdict = "keep"
	// VerdictRevoke blocks or purges syncing.
	VerdictRevoke Verdict = "revoke"
)

// UnmarshalJSON validates the wire verdict string.
func (v *Verdict) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch Verdict(raw) {
	case VerdictKeep:
		*v = VerdictKeep
	case VerdictRevoke:
		*v = VerdictRevoke
	default:
		return fmt.Errorf("unknown verdict %q", raw)
	}
	return nil
}

// Status summarizes where a domain stands for UI pages.
type Status string

const (
	// StatusKept means the domain syncs.
	StatusKept Status = "kept"
	// StatusRevoked means the domain is blocked or hard-blocked.
	StatusRevoked Status = "revoked"
	// StatusNotSynced means the domain is neither kept nor explicitly revoked.
	StatusNotSynced Status = "not_synced"
)

// Label returns the human-readable UI label for s.
func (s Status) Label() string {
	switch s {
	case StatusKept:
		return "Synced"
	case StatusRevoked:
		return "Blocked"
	case StatusNotSynced:
		return "Not synced"
	}
	return ""
}

// Slug returns the short filter slug for s ("kept", "revoked", "not").
func (s Status) Slug() string {
	switch s {
	case StatusKept:
		return "kept"
	case StatusRevoked:
		return "revoked"
	case StatusNotSynced:
		return "not"
	}
	return ""
}

// CookieKey uniquely identifies one cookie within a browser store (never its value).
type CookieKey struct {
	Domain string `json:"domain"`
	Name   string `json:"name"`
	Path   string `json:"path"`
}

// Compare orders two CookieKeys lexicographically by (Domain, Name, Path).
func (k CookieKey) Compare(other CookieKey) int {
	if c := cmp.Compare(k.Domain, other.Domain); c != 0 {
		return c
	}
	if c := cmp.Compare(k.Name, other.Name); c != 0 {
		return c
	}
	return cmp.Compare(k.Path, other.Path)
}

// SourceScheme preserves which scheme originally created a cookie (Chromium's
// source_scheme column) for Schemeful SameSite fidelity over CDP injection.
type SourceScheme string

const (
	// SourceSchemeUnspecified indicates the original scheme was not recorded.
	SourceSchemeUnspecified SourceScheme = "unspecified"
	// SourceSchemeNonSecure indicates the cookie was set over plain HTTP.
	SourceSchemeNonSecure SourceScheme = "non_secure"
	// SourceSchemeSecure indicates the cookie was set over HTTPS.
	SourceSchemeSecure SourceScheme = "secure"
)

// MarshalJSON defaults the zero value to "unspecified".
func (s SourceScheme) MarshalJSON() ([]byte, error) {
	if s == "" {
		return json.Marshal(string(SourceSchemeUnspecified))
	}
	return json.Marshal(string(s))
}

// UnmarshalJSON validates the wire source_scheme string.
func (s *SourceScheme) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch SourceScheme(raw) {
	case SourceSchemeUnspecified:
		*s = SourceSchemeUnspecified
	case SourceSchemeNonSecure:
		*s = SourceSchemeNonSecure
	case SourceSchemeSecure:
		*s = SourceSchemeSecure
	default:
		return fmt.Errorf("unknown source_scheme %q", raw)
	}
	return nil
}

// CookieMeta holds every attribute of a cookie except its value.
// CookieKey is embedded so domain, name, and path serialize flat at the top level.
type CookieMeta struct {
	CookieKey
	HostOnly     bool         `json:"host_only"`
	Secure       bool         `json:"secure"`
	HTTPOnly     bool         `json:"http_only"`
	SameSite     SameSite     `json:"same_site"`
	Expires      *int64       `json:"expires"`
	BoundHint    bool         `json:"bound_hint"`
	SourceScheme SourceScheme `json:"source_scheme"`
}

// UnmarshalJSON deserializes CookieMeta with Rust-compatible defaults when optional
// fields (such as source_scheme from older clients) are omitted.
func (m *CookieMeta) UnmarshalJSON(data []byte) error {
	type alias CookieMeta
	aux := alias{
		SameSite:     SameSiteUnspecified,
		SourceScheme: SourceSchemeUnspecified,
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.SameSite == "" {
		aux.SameSite = SameSiteUnspecified
	}
	if aux.SourceScheme == "" {
		aux.SourceScheme = SourceSchemeUnspecified
	}
	*m = CookieMeta(aux)
	return nil
}

// Rule matches a domain pattern ("github.com" covers github.com and *.github.com).
type Rule struct {
	Pattern string  `json:"pattern"`
	Verdict Verdict `json:"verdict"`
}

// Policy holds the owner's cookie sync rules and monotonic policy version.
type Policy struct {
	Mode    Mode        `json:"mode"`
	Rules   []Rule      `json:"rules"`
	Revoked []CookieKey `json:"revoked"`
	Version uint64      `json:"version"`
}

// EffectiveMode returns the policy mode, defaulting zero-value Policy to ModeAllowlist.
func (p Policy) EffectiveMode() Mode {
	if p.Mode == "" {
		return ModeAllowlist
	}
	return p.Mode
}

// MarshalJSON ensures empty slices marshal as [] rather than null and zero Mode as allowlist.
func (p Policy) MarshalJSON() ([]byte, error) {
	rules := p.Rules
	if rules == nil {
		rules = []Rule{}
	}
	revoked := p.Revoked
	if revoked == nil {
		revoked = []CookieKey{}
	}
	return json.Marshal(struct {
		Mode    Mode        `json:"mode"`
		Rules   []Rule      `json:"rules"`
		Revoked []CookieKey `json:"revoked"`
		Version uint64      `json:"version"`
	}{
		Mode:    p.EffectiveMode(),
		Rules:   rules,
		Revoked: revoked,
		Version: p.Version,
	})
}

// UnmarshalJSON defaults omitted Mode to ModeAllowlist and nil slices to empty slices.
func (p *Policy) UnmarshalJSON(data []byte) error {
	type wirePolicy struct {
		Mode    Mode        `json:"mode"`
		Rules   []Rule      `json:"rules"`
		Revoked []CookieKey `json:"revoked"`
		Version uint64      `json:"version"`
	}
	aux := wirePolicy{Mode: ModeAllowlist}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.Mode == "" {
		aux.Mode = ModeAllowlist
	}
	if aux.Rules == nil {
		aux.Rules = []Rule{}
	}
	if aux.Revoked == nil {
		aux.Revoked = []CookieKey{}
	}
	*p = Policy(aux)
	return nil
}

// TombstoneVariant is the sealed sum type describing what a sink must remove.
//
//sumtype:decl
type TombstoneVariant interface {
	isTombstoneVariant()
}

// TombstoneCookie removes one specific cookie.
type TombstoneCookie struct {
	Key CookieKey
}

func (TombstoneCookie) isTombstoneVariant() {}

// TombstoneDomain removes every cookie for a domain.
type TombstoneDomain struct {
	Domain string
}

func (TombstoneDomain) isTombstoneVariant() {}

// TombstoneAll removes every injected cookie on the sink.
type TombstoneAll struct{}

func (TombstoneAll) isTombstoneVariant() {}

// Tombstone wraps a TombstoneVariant with Rust-compatible JSON encoding
// ("all", {"domain":"a.com"}, or {"cookie":{...}}).
type Tombstone struct {
	Value TombstoneVariant
}

// NewTombstoneCookie constructs a single-cookie Tombstone.
func NewTombstoneCookie(k CookieKey) Tombstone {
	return Tombstone{Value: TombstoneCookie{Key: k}}
}

// NewTombstoneDomain constructs a whole-domain Tombstone.
func NewTombstoneDomain(domain string) Tombstone {
	return Tombstone{Value: TombstoneDomain{Domain: domain}}
}

// NewTombstoneAll constructs a clear-all Tombstone.
func NewTombstoneAll() Tombstone {
	return Tombstone{Value: TombstoneAll{}}
}

// MarshalJSON encodes Tombstone matching Rust's externally tagged enum representation.
func (t Tombstone) MarshalJSON() ([]byte, error) {
	switch v := t.Value.(type) {
	case TombstoneAll:
		return json.Marshal("all")
	case TombstoneDomain:
		return json.Marshal(struct {
			Domain string `json:"domain"`
		}{Domain: v.Domain})
	case TombstoneCookie:
		return json.Marshal(struct {
			Cookie CookieKey `json:"cookie"`
		}{Cookie: v.Key})
	default:
		return nil, errors.New("empty tombstone")
	}
}

// UnmarshalJSON decodes Rust's externally tagged Tombstone JSON.
func (t *Tombstone) UnmarshalJSON(data []byte) error {
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		if str == "all" {
			t.Value = TombstoneAll{}
			return nil
		}
		return fmt.Errorf("unknown tombstone string %q", str)
	}
	var obj struct {
		Cookie *CookieKey `json:"cookie"`
		Domain *string    `json:"domain"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	switch {
	case obj.Cookie != nil && obj.Domain == nil:
		t.Value = TombstoneCookie{Key: *obj.Cookie}
		return nil
	case obj.Domain != nil && obj.Cookie == nil:
		t.Value = TombstoneDomain{Domain: *obj.Domain}
		return nil
	default:
		return errors.New("invalid tombstone object")
	}
}

// SeenDomain reports a domain a source machine holds cookies for and its count (no names/values).
type SeenDomain struct {
	Domain  string `json:"domain"`
	Cookies uint32 `json:"cookies"`
}

// KeyringIssue explains why a Chromium OS keyring password could not be read.
type KeyringIssue string

const (
	// KeyringToolMissing means neither secret-tool nor kwallet-query is installed on Linux.
	KeyringToolMissing KeyringIssue = "tool_missing"
	// KeyringUnavailable means the keyring tool ran but found no unlocked password.
	KeyringUnavailable KeyringIssue = "unavailable"
	// KeyringKeychainDenied means macOS Keychain lookup was denied or timed out.
	KeyringKeychainDenied KeyringIssue = "keychain_denied"
)

// SourceStatus reports safe counters and keyring diagnostics from a source machine.
type SourceStatus struct {
	NoBrowsers    bool          `json:"no_browsers"`
	Undecryptable uint32        `json:"undecryptable"`
	KeyringIssue  *KeyringIssue `json:"keyring_issue,omitempty"`
	ReadAt        *int64        `json:"read_at,omitempty"`
}

// SinkStatus reports a sink machine's browser injection readiness.
type SinkStatus struct {
	Browser    Browser `json:"browser"`
	Open       bool    `json:"open"`
	InjectedAt *int64  `json:"injected_at"`
	CDPPort    *uint16 `json:"cdp_port,omitempty"`
}

// PolicyAnswer is returned by GET /api/cookies/policy and embedded in SyncAnswer.
type PolicyAnswer struct {
	Protocol       uint32   `json:"protocol"`
	Enabled        bool     `json:"enabled"`
	Role           Role     `json:"role"`
	Browser        *Browser `json:"browser"`
	Policy         Policy   `json:"policy"`
	HardBlockHosts []string `json:"hard_block_hosts"`
	HardBlockNames []string `json:"hard_block_names"`
}

// MarshalJSON ensures nil hard-block slices serialize as [] rather than null.
func (p PolicyAnswer) MarshalJSON() ([]byte, error) {
	type alias PolicyAnswer
	cp := alias(p)
	if cp.HardBlockHosts == nil {
		cp.HardBlockHosts = []string{}
	}
	if cp.HardBlockNames == nil {
		cp.HardBlockNames = []string{}
	}
	return json.Marshal(cp)
}

// ErrorKind categorizes why a cookie or domain was refused.
type ErrorKind uint8

const (
	// ErrKindBadDomain indicates a syntactically invalid domain.
	ErrKindBadDomain ErrorKind = iota + 1
	// ErrKindIPLiteral indicates an IP address or localhost name.
	ErrKindIPLiteral
	// ErrKindBadName indicates an invalid cookie name.
	ErrKindBadName
	// ErrKindBadPath indicates an invalid cookie path.
	ErrKindBadPath
	// ErrKindTooLong indicates name + value exceeded MaxValue bytes.
	ErrKindTooLong
	// ErrKindInsecureSameSiteNone indicates SameSite=None without Secure.
	ErrKindInsecureSameSiteNone
	// ErrKindBadPrefix indicates a __Secure- or __Host- prefix violation.
	ErrKindBadPrefix
)

// CookieError explains why a cookie or domain was refused. Never carries a value.
type CookieError struct {
	Kind   ErrorKind
	Domain string
}

func (e CookieError) Error() string {
	switch e.Kind {
	case ErrKindBadDomain:
		return "that isn't a valid domain"
	case ErrKindIPLiteral:
		return "an IP address or loopback host can't have synced cookies"
	case ErrKindBadName:
		return fmt.Sprintf("a cookie name is 1 to %d bytes without spaces, ';', '=' or control characters", MaxName)
	case ErrKindBadPath:
		return fmt.Sprintf("a cookie path starts with '/', is at most %d bytes and has no control characters", MaxPath)
	case ErrKindTooLong:
		return fmt.Sprintf("a cookie's name and value together are at most %d bytes", MaxValue)
	case ErrKindInsecureSameSiteNone:
		return "a SameSite=None cookie must be Secure"
	case ErrKindBadPrefix:
		return fmt.Sprintf("a __Secure- or __Host- cookie on %s doesn't meet its prefix's rules", e.Domain)
	}
	return "invalid cookie"
}

func isCTL(r rune) bool {
	return r < 0x20 || r == 0x7f
}

func isASCIISpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r'
}

func isAllASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isAllDigits(s string) bool {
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

// NormalizeDomain normalizes a domain as cookie sync keys it: lowercase ASCII,
// at most one leading dot stripped, 1..=253 bytes of LDH labels (1..=63 bytes).
// Rejects IP addresses and localhost / *.localhost.
func NormalizeDomain(raw string) (string, error) {
	if strings.HasPrefix(raw, "[") || strings.Contains(raw, ":") {
		return "", CookieError{Kind: ErrKindIPLiteral}
	}
	d := strings.TrimPrefix(raw, ".")
	if d == "" || len(d) > MaxDomain || !isAllASCII(d) {
		return "", CookieError{Kind: ErrKindBadDomain}
	}
	d = strings.ToLower(d)
	labels := strings.Split(d, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return "", CookieError{Kind: ErrKindBadDomain}
		}
		for i := range len(l) {
			b := l[i]
			ok := (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-'
			if !ok {
				return "", CookieError{Kind: ErrKindBadDomain}
			}
		}
	}
	last := labels[len(labels)-1]
	if isAllDigits(last) {
		return "", CookieError{Kind: ErrKindIPLiteral}
	}
	if d == "localhost" || strings.HasSuffix(d, ".localhost") {
		return "", CookieError{Kind: ErrKindIPLiteral}
	}
	return d, nil
}

// Validate checks metadata invariants and combined name+value byte length
// without ever needing the cookie's value.
func (m CookieMeta) Validate(valueLen int) error {
	if len(m.Domain) > MaxDomain {
		return CookieError{Kind: ErrKindBadDomain}
	}
	norm, err := NormalizeDomain(m.Domain)
	if err != nil {
		return err
	}
	if norm != m.Domain {
		return CookieError{Kind: ErrKindBadDomain}
	}
	if m.Name == "" || len(m.Name) > MaxName {
		return CookieError{Kind: ErrKindBadName}
	}
	for _, r := range m.Name {
		if isCTL(r) || r == ';' || r == '=' || isASCIISpace(r) {
			return CookieError{Kind: ErrKindBadName}
		}
	}
	if !strings.HasPrefix(m.Path, "/") || len(m.Path) > MaxPath {
		return CookieError{Kind: ErrKindBadPath}
	}
	for _, r := range m.Path {
		if isCTL(r) || r == ';' {
			return CookieError{Kind: ErrKindBadPath}
		}
	}
	if valueLen < 0 || len(m.Name) > MaxValue-valueLen {
		return CookieError{Kind: ErrKindTooLong}
	}
	if m.SameSite == SameSiteNone && !m.Secure {
		return CookieError{Kind: ErrKindInsecureSameSiteNone}
	}
	lower := strings.ToLower(m.Name)
	securePrefix := strings.HasPrefix(lower, "__secure-") && !m.Secure
	hostPrefix := strings.HasPrefix(lower, "__host-") && (!m.Secure || !m.HostOnly || m.Path != "/")
	if securePrefix || hostPrefix {
		return CookieError{Kind: ErrKindBadPrefix, Domain: m.Domain}
	}
	return nil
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
// covers domain (exact match or any subdomain).
func RuleMatches(pattern, domain string) bool {
	return within(strings.ToLower(domain), patternOf(pattern))
}

// Decides evaluates p for one cookie key in strict precedence order:
// 1. hard-blocked host or cookie name -> Revoke
// 2. individually revoked CookieKey -> Revoke
// 3. most specific matching rule (longest pattern; Revoke wins a tie)
// 4. mode default (Allowlist -> Revoke, Blocklist -> Keep)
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
	switch p.EffectiveMode() {
	case ModeAllowlist:
		return VerdictRevoke
	case ModeBlocklist:
		return VerdictKeep
	}
	return VerdictRevoke
}

// RuleFor returns the most specific matching rule's verdict for domain.
func (p Policy) RuleFor(domain string) (Verdict, bool) {
	bestLen := -1
	bestRevoke := false
	var bestVerdict Verdict
	found := false
	for _, r := range p.Rules {
		if !RuleMatches(r.Pattern, domain) {
			continue
		}
		plen := len(patternOf(r.Pattern))
		isRev := r.Verdict == VerdictRevoke
		if !found || plen > bestLen || (plen == bestLen && isRev && !bestRevoke) {
			bestLen = plen
			bestRevoke = isRev
			bestVerdict = r.Verdict
			found = true
		}
	}
	return bestVerdict, found
}

// MayKeepAny reports whether any domain can match this policy.
// In Allowlist mode, returns false when there are no Keep rules so a source
// machine does not open or decrypt its browser cookie store.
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

// MayObserve reports whether domain may be observed or stored in seen under p.
// Hard-blocked hosts are never observed; Allowlist mode observes only Kept domains.
func (p Policy) MayObserve(domain string, hardBlockHosts []string) bool {
	lower := strings.ToLower(domain)
	for _, h := range hardBlockHosts {
		if within(lower, strings.ToLower(h)) {
			return false
		}
	}
	switch p.EffectiveMode() {
	case ModeAllowlist:
		return p.DomainStatus(lower, hardBlockHosts) == StatusKept
	case ModeBlocklist:
		return true
	}
	return false
}

// DomainStatus reports where a whole domain stands under p.
func (p Policy) DomainStatus(domain string, hardBlockHosts []string) Status {
	lower := strings.ToLower(domain)
	for _, h := range hardBlockHosts {
		if within(lower, strings.ToLower(h)) {
			return StatusRevoked
		}
	}
	if v, ok := p.RuleFor(lower); ok {
		switch v {
		case VerdictRevoke:
			return StatusRevoked
		case VerdictKeep:
			return StatusKept
		}
	}
	switch p.EffectiveMode() {
	case ModeBlocklist:
		return StatusKept
	case ModeAllowlist:
		return StatusNotSynced
	}
	return StatusNotSynced
}

// DomainUniverse returns the sorted unique set of domains referenced by idx
// across vault entries (Domains), observed domains (Seen), and non-wildcard
// policy rules (Policy.Rules).
func DomainUniverse(idx CookieIndex) []string {
	set := make(map[string]struct{}, len(idx.Domains)+len(idx.Seen)+len(idx.Policy.Rules))
	for domain := range idx.Domains {
		set[domain] = struct{}{}
	}
	for domain := range idx.Seen {
		set[domain] = struct{}{}
	}
	for _, rule := range idx.Policy.Rules {
		if !strings.HasPrefix(rule.Pattern, "*") {
			set[rule.Pattern] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	slices.Sort(out)
	return out
}

// CountSyncedDomains counts domains in DomainUniverse(idx) whose effective
// policy status is StatusKept (excluding hard-blocked hubHost).
func CountSyncedDomains(idx CookieIndex, hubHost string) int {
	var hardHosts []string
	if hubHost != "" {
		hardHosts = []string{hubHost}
	}
	kept := 0
	for _, domain := range DomainUniverse(idx) {
		if idx.Policy.DomainStatus(domain, hardHosts) == StatusKept {
			kept++
		}
	}
	return kept
}

// MayBeDeviceBound reports whether a cookie may be bound to its originating device
// (Google DBSC short-lived session timestamp cookies).
func MayBeDeviceBound(domain, name string) bool {
	return (name == "__Secure-1PSIDTS" || name == "__Secure-3PSIDTS") &&
		within(strings.ToLower(domain), "google.com")
}

// FirefoxExpiry converts Firefox's moz_cookies.expiry to Unix seconds (nil for session cookies).
func FirefoxExpiry(raw int64) *int64 {
	if raw <= 0 {
		return nil
	}
	v := raw
	if raw > 100_000_000_000 {
		v = raw / 1000
	}
	return &v
}

// ChromiumExpiry converts Chromium's expires_utc (microseconds since 1601) to Unix seconds.
func ChromiumExpiry(usSince1601 int64, hasExpires bool) *int64 {
	if !hasExpires || usSince1601 <= 0 {
		return nil
	}
	v := usSince1601/1_000_000 - 11_644_473_600
	return &v
}

// Expired reports whether meta had expired by nowUnix (session cookies never expire).
func Expired(meta CookieMeta, nowUnix int64) bool {
	return meta.Expires != nil && *meta.Expires <= nowUnix
}

// IsSensitiveCookieDomain reports whether domain is on the default sensitive-domain
// blocklist (banking, payments, brokerages, password managers, SSO, .gov/.mil, or
// bank-named hosts) and must never be surfaced by zero-decryption browser discovery.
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
	tld := labels[len(labels)-1]
	if tld == "gov" || tld == "mil" {
		return true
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
	stripped := StripWWW(normalized)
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

func hasInternalDiscoverySuffix(domain string) bool {
	for _, suffix := range discoveryInternalSuffixes {
		if within(domain, suffix) {
			return true
		}
	}
	return false
}

// NormalizeDiscoveredCookieDomain normalizes and validates a raw browser cookie host
// for zero-decryption discovery, rejecting IPs, localhost, single-label/internal hosts,
// .ts.net hosts, secret-shaped strings, and sensitive domains.
func NormalizeDiscoveredCookieDomain(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	for _, r := range trimmed {
		if isCTL(r) || isASCIISpace(r) {
			return "", false
		}
	}
	if secret.LooksLikeSecret(trimmed) || secret.KeyLikeName(trimmed) {
		return "", false
	}
	normalized, err := NormalizeDomain(trimmed)
	if err != nil || !strings.Contains(normalized, ".") {
		return "", false
	}
	if hasInternalDiscoverySuffix(normalized) || IsSensitiveCookieDomain(normalized) {
		return "", false
	}
	site := registrableSiteDomain(normalized)
	if !strings.Contains(site, ".") ||
		len(site) > MaxDomain ||
		hasInternalDiscoverySuffix(site) ||
		IsSensitiveCookieDomain(site) ||
		secret.LooksLikeSecret(site) ||
		secret.KeyLikeName(site) {
		return "", false
	}
	return site, true
}

// SanitizeDiscoveredCookieDomains sanitizes, deduplicates, sorts, and caps a list
// of discovered browser cookie domains before hub persistence or UI display.
func SanitizeDiscoveredCookieDomains(raw []DiscoveredCookieDomain) []DiscoveredCookieDomain {
	byDomain := make(map[string]map[Browser]struct{})
	for _, item := range raw {
		domain, ok := NormalizeDiscoveredCookieDomain(item.Domain)
		if !ok {
			continue
		}
		if _, exists := byDomain[domain]; !exists {
			if len(byDomain) >= MaxDiscoveredCookieDomains {
				continue
			}
			byDomain[domain] = make(map[Browser]struct{})
		}
		const browserCount = 12
		limit := min(len(item.Browsers), browserCount)
		for _, b := range item.Browsers[:limit] {
			byDomain[domain][b] = struct{}{}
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
		bmap := byDomain[d]
		browsers := make([]Browser, 0, len(bmap))
		for b := range bmap {
			browsers = append(browsers, b)
		}
		slices.SortFunc(browsers, func(a, b Browser) int {
			return cmp.Compare(a.Rank(), b.Rank())
		})
		out = append(out, DiscoveredCookieDomain{
			Domain:   d,
			Browsers: browsers,
		})
	}
	return out
}
