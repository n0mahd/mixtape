package webviews

import (
	"fmt"
	"html/template"
	"net/url"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
)

// SyncState represents the hub's background-sync delegation state shown in the
// transport rail and Settings -> Background sync.
type SyncState string

const (
	// SyncStateSynced means background sync is active and idle.
	SyncStateSynced SyncState = "synced"
	// SyncStateSyncing means a background sync round is running.
	SyncStateSyncing SyncState = "syncing"
	// SyncStateHeld means the last round could not push or requires an owner passkey tap.
	SyncStateHeld SyncState = "held"
	// SyncStatePaused means the owner explicitly paused background sync.
	SyncStatePaused SyncState = "paused"
	// SyncStateOff means background sync has not been turned on yet.
	SyncStateOff SyncState = "off"
)

// Word returns the short label shown beside the sync LED.
func (s SyncState) Word() string {
	switch s {
	case SyncStateSynced:
		return "Synced"
	case SyncStateSyncing:
		return "Syncing…"
	case SyncStateHeld:
		return "Not synced"
	case SyncStatePaused, SyncStateOff:
		return "Paused"
	default:
		return "Paused"
	}
}

// LED returns the CSS class for the sync LED dot.
func (s SyncState) LED() string {
	switch s {
	case SyncStateSynced:
		return "live"
	case SyncStateSyncing:
		return "syncing"
	case SyncStateHeld, SyncStatePaused, SyncStateOff:
		return "locked"
	default:
		return "locked"
	}
}

// Key returns the data-sync attribute value used by CSS and E2E selectors.
func (s SyncState) Key() string {
	switch s {
	case SyncStateSynced:
		return "synced"
	case SyncStateSyncing:
		return "syncing"
	case SyncStateHeld:
		return "held"
	case SyncStatePaused:
		return "paused"
	case SyncStateOff:
		return "off"
	default:
		return "off"
	}
}

// Title returns the tooltip description for the sync state pill.
func (s SyncState) Title() string {
	switch s {
	case SyncStateSynced:
		return "Background sync is on: every change you save reaches your machines"
	case SyncStateSyncing:
		return "Background sync is sending your latest changes"
	case SyncStateHeld:
		return "Background sync couldn't send the latest changes yet"
	case SyncStatePaused:
		return "Background sync is paused"
	case SyncStateOff:
		return "Background sync needs one passkey check"
	default:
		return "Background sync needs one passkey check"
	}
}

// On reports whether background sync signs updates automatically.
func (s SyncState) On() bool {
	return s == SyncStateSynced || s == SyncStateSyncing || s == SyncStateHeld
}

// Stripe returns the CSS stripe token for a hub section path (matching documents/design.md).
func Stripe(section string) string {
	switch section {
	case "/board":
		return "board"
	case "/skills":
		return "skills"
	case "/subagents":
		return "subagents"
	case "/instructions":
		return "instructions"
	case "/memory":
		return "memory"
	case "/hooks":
		return "hooks"
	case "/mcp":
		return "mcp"
	case "/cookies":
		return "cookies"
	default:
		return ""
	}
}

// NavItem is one entry in the left navigation rail.
type NavItem struct {
	Stripe string
	Icon   template.HTML
	Label  string
	Href   string
	Active bool
	Sep    bool
	Badge  int
}

// Choice is one <option> or selectable choice in scope/machine pickers.
type Choice struct {
	Value    string
	Label    string
	Checked  bool
	Disabled bool
}

// ChoiceGroup groups related select options under one <optgroup> heading.
type ChoiceGroup struct {
	Label   string
	Choices []Choice
}

// OthersView summarizes extra store changes bundled into a sent update.
type OthersView struct {
	Line  string
	Names []string
}

// OverlayBase is the reserved loopback prefix used when serving shared Mixtape
// views inside the local T3 Code / Herdr overlay (`/__mixtape__/board`).
const OverlayBase = "/__mixtape__"

// OverlayHubBoardBase is the reserved loopback prefix used when the T3 Code /
// Herdr overlay proxies Mixtape Hub's live embedded Work Board (`/__mixtape__/hub-board`).
const OverlayHubBoardBase = "/__mixtape__/hub-board"

// Page holds the shared frame data rendered by base.html on every page.
type Page struct {
	Title              string
	Section            string
	Totals             string
	Hub                string
	Nav                []NavItem
	Problems           int
	Scope              string
	Scopes             []Choice
	ScopeGroups        []ChoiceGroup
	ShowScope          bool
	Machines           []Choice
	CanSignIn          bool
	SignedIn           bool
	CSRF               string
	EditHref           string
	BackHref           string
	Flash              string
	Notice             string
	FlashAction        string
	FlashMore          *OthersView
	Sync               *SyncState
	IsDetail           bool
	PasskeyOnly        bool
	UIGen              *uint64
	RemoteOutsideHooks []RemoteOutsideHookRow

	// Embed renders the page chromeless for same-origin iframe embedding (e.g.
	// `/board?embed=1` or `/__mixtape__/board?embed=1`).
	Embed      bool
	EmbedTheme string

	// LocalMode fields for prefix-safe read-only local serving under LocalOrigin.
	// Base must be "", OverlayBase (`/__mixtape__`), OverlayHubBoardBase (`/__mixtape__/hub-board`),
	// or `/<64-lowercase-hex>`; invalid values are ignored.
	Base             string
	LocalMode        bool
	LocalOnline      bool
	LocalStatusTitle string
	HubOrigin        string
	LiveHref         string
}

// IsValidBase reports whether base is empty, OverlayBase (`/__mixtape__`),
// OverlayHubBoardBase (`/__mixtape__/hub-board`), or matches `/<64-lowercase-hex>`.
func IsValidBase(base string) bool {
	if base == "" || base == OverlayBase || base == OverlayHubBoardBase {
		return true
	}
	if len(base) != 65 || base[0] != '/' {
		return false
	}
	for i := 1; i < len(base); i++ {
		c := base[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// NormalizeBase returns base if it is valid (`/__mixtape__`, `/__mixtape__/hub-board`, or `/<64-lowercase-hex>`), or "" otherwise.
func NormalizeBase(base string) string {
	if base != "" && IsValidBase(base) {
		return base
	}
	return ""
}

func hasASCIIControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func isProtocolRelative(path string) bool {
	trimmed := strings.TrimSpace(path)
	return strings.HasPrefix(trimmed, "//") ||
		strings.HasPrefix(trimmed, `/\`) ||
		strings.HasPrefix(trimmed, `\/`) ||
		strings.HasPrefix(trimmed, `\\`)
}

// isSafeHTTPURL reports whether raw is a well-formed http:// or https:// URL
// with a non-empty hostname and no ASCII control bytes or surrounding whitespace.
func isSafeHTTPURL(raw string) bool {
	if raw == "" || hasASCIIControl(raw) || strings.TrimSpace(raw) != raw {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return u.Hostname() != ""
}

// NormalizeHubOrigin validates and trims a Hub origin (`http://...` or `https://...`
// with non-empty host and no path/query/fragment/userinfo/control bytes). Returns "" if invalid.
func NormalizeHubOrigin(origin string) string {
	if hasASCIIControl(origin) {
		return ""
	}
	trimmed := strings.TrimRight(strings.TrimSpace(origin), "/")
	if trimmed == "" || strings.ContainsAny(trimmed, "?#") {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	if u.Host == "" || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// Route prefixes a root-relative path with base when base is a valid `/<64-lowercase-hex>`.
// Allows only root-relative paths starting with `/` (not protocol-relative or backslash-leading),
// fragment-only `#...`, or valid `http://`/`https://` URLs with a non-empty hostname.
// Rejects ASCII control bytes and all other schemes/forms, returning "".
func Route(base, path string) string {
	if path == "" || hasASCIIControl(path) || isProtocolRelative(path) {
		return ""
	}
	if strings.HasPrefix(path, "#") {
		return path
	}
	if strings.HasPrefix(path, "/") {
		safeBase := NormalizeBase(base)
		if safeBase == "" {
			return path
		}
		if path == safeBase ||
			strings.HasPrefix(path, safeBase+"/") ||
			strings.HasPrefix(path, safeBase+"?") ||
			strings.HasPrefix(path, safeBase+"#") {
			return path
		}
		return safeBase + path
	}
	if isSafeHTTPURL(path) {
		return path
	}
	return ""
}

// HubURL resolves a root-relative path against hubOrigin (`hubOrigin + path`).
// Returns "" if hubOrigin is invalid/empty, contains ASCII control bytes, or path does not
// start with `/` or is protocol-relative/backslash-leading.
func HubURL(hubOrigin, path string) string {
	if hasASCIIControl(hubOrigin) || hasASCIIControl(path) {
		return ""
	}
	if isProtocolRelative(path) || !strings.HasPrefix(path, "/") {
		return ""
	}
	origin := NormalizeHubOrigin(hubOrigin)
	if origin == "" {
		return ""
	}
	return origin + path
}

// SafeArtifactHref validates an artifact open/file link.
// In LocalMode, it NEVER prefixes Page.Base and only allows valid http:// or https:// URLs.
// In Hub mode, it resolves via Route(base, href).
func SafeArtifactHref(localMode bool, base, href string) string {
	if localMode {
		if isSafeHTTPURL(href) {
			return href
		}
		return ""
	}
	return Route(base, href)
}

// SafeArtifactFrameSrc validates an artifact preview iframe src.
// Allows valid http:// or https:// URLs in any mode, and `/a/...` paths in Hub mode only.
func SafeArtifactFrameSrc(localMode bool, src string) string {
	if src == "" || hasASCIIControl(src) || isProtocolRelative(src) || strings.TrimSpace(src) != src {
		return ""
	}
	if isSafeHTTPURL(src) {
		return src
	}
	if !localMode && strings.HasPrefix(src, "/a/") {
		return src
	}
	return ""
}

// IsHubOnlyRoute reports whether a root-relative href belongs to a Hub-only rail section
// (`/board`, `/machines`, `/cookies`, `/settings`).
func IsHubOnlyRoute(href string) bool {
	if hasASCIIControl(href) || isProtocolRelative(href) || !strings.HasPrefix(href, "/") {
		return false
	}
	path := href
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	for _, prefix := range []string{"/board", "/machines", "/cookies", "/settings"} {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// SafeBase returns Base if it matches `/<64-lowercase-hex>`, or "" otherwise.
func (p Page) SafeBase() string {
	return NormalizeBase(p.Base)
}

// StaticBase returns the validated Base prefix used for versioned static assets.
func (p Page) StaticBase() string {
	return NormalizeBase(p.Base)
}

// NavHref resolves a rail or overview link: in LocalMode (or when a Hub-only route is
// paired with a non-empty Base and HubOrigin), Hub-only routes point to HubOrigin,
// while local-first routes are prefixed with Base via Route.
func (p Page) NavHref(href string) string {
	if hasASCIIControl(href) || isProtocolRelative(href) {
		return ""
	}
	if IsHubOnlyRoute(href) && (p.LocalMode || (p.SafeBase() != "" && p.HubOrigin != "")) {
		return HubURL(p.HubOrigin, href)
	}
	return Route(p.Base, href)
}

// HasSelectableMachines reports whether more than one non-disabled machine is in the scope picker.
func (p Page) HasSelectableMachines() bool {
	count := 0
	for _, m := range p.Machines {
		if !m.Disabled {
			count++
		}
	}
	return count > 1
}

// PageStripe returns the stripe colour for this page's section (sub-pages included).
func (p Page) PageStripe() string {
	for _, n := range p.Nav {
		if n.Active {
			return n.Stripe
		}
	}
	return Stripe(p.Section)
}

// TitleStripe returns the stripe dash before the masthead title on top-level section pages.
func (p Page) TitleStripe() string {
	if p.BackHref != "" {
		return ""
	}
	for _, n := range p.Nav {
		if n.Active && n.Label == p.Title {
			return n.Stripe
		}
	}
	if (p.Section == "/cookies" && p.Title == "Cookies") ||
		(p.Section == "/subagents" && p.Title == "Subagents") {
		return Stripe(p.Section)
	}
	return ""
}

// Risk holds content-scanner findings for one item, plus optional dismissal metadata.
type Risk struct {
	Summary   string
	Items     []RiskLine
	Dismissed bool
	AckKey    string
	AckBack   string
}

// RiskLine is a single content-scanner finding.
type RiskLine struct {
	Place  string
	Label  string
	Reason string
}

// RiskOf builds a Risk view model from a slice of core scanner flags.
func RiskOf(flags []scan.Flag) Risk {
	var labels []string
	seen := make(map[string]struct{}, len(flags))
	for _, f := range flags {
		if _, ok := seen[f.Label]; !ok {
			seen[f.Label] = struct{}{}
			labels = append(labels, f.Label)
		}
	}
	var summary string
	switch len(labels) {
	case 0:
		summary = ""
	case 1:
		summary = labels[0]
	default:
		summary = fmt.Sprintf("%s and %d more", labels[0], len(labels)-1)
	}
	items := make([]RiskLine, 0, len(flags))
	for _, f := range flags {
		items = append(items, RiskLine{
			Place:  f.Place(),
			Label:  f.Label,
			Reason: f.Reason,
		})
	}
	return Risk{
		Summary: summary,
		Items:   items,
	}
}

// RiskForItem builds a catalog item's Risk, suppressing active display when dismissed.
func RiskForItem(flags []scan.Flag, ackKey, ackBack string, dismissedFlags map[string]struct{}) Risk {
	if len(flags) == 0 {
		return Risk{}
	}
	if _, ok := dismissedFlags[ackKey]; ok {
		return Risk{
			Dismissed: true,
			AckKey:    ackKey,
			AckBack:   ackBack,
		}
	}
	r := RiskOf(flags)
	r.AckKey = ackKey
	r.AckBack = ackBack
	return r
}

// Lines returns formatted single-line descriptions of each scanner flag.
func (r Risk) Lines() []string {
	out := make([]string, 0, len(r.Items))
	for _, l := range r.Items {
		out = append(out, fmt.Sprintf("%s · %s: %s", l.Place, l.Label, l.Reason))
	}
	return out
}

// IsEmpty reports whether there are no active scanner flags.
func (r Risk) IsEmpty() bool {
	return len(r.Items) == 0
}

// AgentMark is one agent icon plus accessible label.
type AgentMark struct {
	Icon  template.HTML
	Label string
}

// AgentState is one agent's live state (ok, warn, or muted) with badge icon.
type AgentState struct {
	Icon  template.HTML
	Name  string
	State string
	Class string
}

// Badge returns the status overlay badge SVG matching Class.
func (a AgentState) Badge() template.HTML {
	switch a.Class {
	case "ok":
		return BadgeOK
	case "warn":
		return BadgeMissing
	default:
		return BadgeAbsent
	}
}

// Breakable HTML-escapes path and inserts <wbr> after each '/' so long paths wrap cleanly
// without breaking inside file names. Safe: every HTML metacharacter is escaped first.
func Breakable(path string) template.HTML {
	var out strings.Builder
	out.Grow(len(path) + 16)
	for i := 0; i < len(path); i++ {
		switch path[i] {
		case '&':
			out.WriteString("&amp;")
		case '<':
			out.WriteString("&lt;")
		case '>':
			out.WriteString("&gt;")
		case '"':
			out.WriteString("&quot;")
		case '\'':
			out.WriteString("&#39;")
		case '/':
			out.WriteString("/<wbr>")
		default:
			out.WriteByte(path[i])
		}
	}
	// Safe: all HTML special characters were escaped above; only literal <wbr> tags were added.
	return template.HTML(out.String()) //nolint:gosec // G203: input is explicitly HTML-escaped; only <wbr> is inserted.
}

// ShortHarnessName returns the short display name used in compact hub UI labels.
func ShortHarnessName(kind kernel.HarnessKind) string {
	switch kind {
	case kernel.HarnessClaudeCode:
		return "Claude"
	case kernel.HarnessClaudeDesktop:
		return "Claude Desktop"
	case kernel.HarnessCodex:
		return "Codex"
	case kernel.HarnessOpenCode:
		return "OpenCode"
	case kernel.HarnessPi:
		return "Pi"
	case kernel.HarnessAntigravity:
		return "Antigravity"
	case kernel.HarnessAmp:
		return "Amp"
	case kernel.HarnessMuse:
		return "Muse"
	case kernel.HarnessGrok:
		return "Grok"
	case kernel.HarnessCursor:
		return "Cursor"
	case kernel.HarnessCopilot:
		return "Copilot"
	case kernel.HarnessKiro:
		return "Kiro"
	case kernel.HarnessT3:
		return "T3 Code"
	case kernel.HarnessHerdr:
		return "Herdr"
	default:
		return kind.DisplayName()
	}
}

// Plural formats a singular or plural count label.
func Plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// JoinNames joins harness short names with commas and "and".
func JoinNames(kinds []kernel.HarnessKind) string {
	switch len(kinds) {
	case 0:
		return ""
	case 1:
		return ShortHarnessName(kinds[0])
	default:
		parts := make([]string, len(kinds)-1)
		for i := 0; i < len(kinds)-1; i++ {
			parts[i] = ShortHarnessName(kinds[i])
		}
		return strings.Join(parts, ", ") + " and " + ShortHarnessName(kinds[len(kinds)-1])
	}
}

// SendRemoveArgs holds parameters for the send_remove partial in _confirm_remove.html.
type SendRemoveArgs struct {
	Summary    string
	Action     string
	CSRF       string
	Prefix     string
	Name       string
	Suffix     string
	Submit     string
	DetailsCls string
	ExtraName  string
	ExtraVal   string
}

// ConfirmCancelArgs holds parameters for the confirm_cancel partial in _confirm_remove.html.
type ConfirmCancelArgs struct {
	Key          string
	Summary      string
	Action       string
	CSRF         string
	Prefix       string
	Name         string
	Suffix       string
	Submit       string
	SummaryCls   string
	SummaryTitle string
	SummaryAria  string
	ConfirmAttr  string
	BtnSize      string
	SubmitCls    string
	SubmitAria   string
	WithError    bool
}

// RiskAckData holds parameters for the _risk_ack.html partial.
type RiskAckData struct {
	Page     Page
	RiskItem Risk
	RiskBack string
	RiskWrap bool
}

// RiskPartialData holds parameters for the risk.html partial.
type RiskPartialData struct {
	Page Page
	Risk Risk
}

// NotFoundPage is the view model for not_found.html.
type NotFoundPage struct {
	Page Page
}

// SignInMode selects which passkey sign-in/enrolment branch signin.html renders.
type SignInMode string

const (
	// SignInModeFirstRun is the initial Tailscale passkey enrolment window.
	SignInModeFirstRun SignInMode = "first_run"
	// SignInModeSetupRequired prompts the user to run `mxtp hub setup` in passkey-only mode.
	SignInModeSetupRequired SignInMode = "setup_required"
	// SignInModeClosed indicates the first-run window has closed.
	SignInModeClosed SignInMode = "closed"
	// SignInModeSetupLink is a one-time setup link enrolment.
	SignInModeSetupLink SignInMode = "setup_link"
	// SignInModeSignIn is normal passkey sign-in.
	SignInModeSignIn SignInMode = "sign_in"
)

// SignInPage is the view model for signin.html.
type SignInPage struct {
	Page     Page
	Mode     SignInMode
	Login    string
	TimeLeft string
	Token    string
	Next     string
}

// AppSignInPage is the view model for app_signin.html.
type AppSignInPage struct {
	Page Page
	ID   string
	Code string
	Done bool
}

// PendingAppConfirm describes a pending desktop-app passkey confirmation.
type PendingAppConfirm struct {
	Summary string
	Code    string
}

// AppConfirmPage is the view model for app_confirm.html.
type AppConfirmPage struct {
	Page              Page
	ID                string
	Pending           *PendingAppConfirm
	Done              bool
	VerifyWindowLabel string
}

// DesktopThisMachinePage is the view model for desktop_this_machine.html.
type DesktopThisMachinePage struct {
	Page         Page
	InDesktopApp bool
}

// OAuthAuthorizePage is the view model for oauth_authorize.html.
type OAuthAuthorizePage struct {
	Page                Page
	Error               string
	ClientName          string
	RedirectOrigin      string
	ClientID            string
	RedirectURI         string
	CodeChallenge       string
	CodeChallengeMethod string
	RequestedScope      string
	Resource            string
	State               string
	AllowWrite          bool
}
