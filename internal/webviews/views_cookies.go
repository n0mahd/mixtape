package webviews

import "strings"

// CookieHint is a setup/readiness hint shown under a machine or shared hints on cookies.html.
type CookieHint struct {
	Warn             bool
	Text             string
	DesktopAction    string
	Command          string
	SecondaryCommand string
}

// CookieRoleOption is one button in the 4-way machine role segmented control on cookies.html.
type CookieRoleOption struct {
	Value   string
	Label   string
	Pressed bool
}

// CookieMachineRow is one paired machine row on cookies.html.
type CookieMachineRow struct {
	ID            string
	Name          string
	Role          string
	ConsentSource bool
	SinkLine      string
	Browsers      []Choice
	Hint          *CookieHint
}

// IsSource reports whether this machine shares sign-ins.
func (m CookieMachineRow) IsSource() bool {
	return m.Role == "source" || m.Role == "both"
}

// IsSink reports whether this machine receives sign-ins.
func (m CookieMachineRow) IsSink() bool {
	return m.Role == "sink" || m.Role == "both"
}

// Roles returns the 4 segmented role options with pressed states.
func (m CookieMachineRow) Roles() []CookieRoleOption {
	return []CookieRoleOption{
		{Value: "off", Label: "Off", Pressed: m.Role == "off"},
		{Value: "source", Label: "Shares sign-ins", Pressed: m.Role == "source"},
		{Value: "sink", Label: "Receives sign-ins", Pressed: m.Role == "sink"},
		{Value: "both", Label: "Both", Pressed: m.Role == "both"},
	}
}

// RoleLabel returns the read-only badge label for this machine's role.
func (m CookieMachineRow) RoleLabel() string {
	switch m.Role {
	case "source":
		return "Shares sign-ins"
	case "sink":
		return "Receives sign-ins"
	case "both":
		return "Shares & receives"
	default:
		return "Off"
	}
}

// SelectedBrowser returns the currently checked browser value, or empty string for any.
func (m CookieMachineRow) SelectedBrowser() string {
	for _, b := range m.Browsers {
		if b.Checked {
			return b.Value
		}
	}
	return ""
}

// CookieDomainStatus represents the sync status of a cookie domain.
type CookieDomainStatus string

const (
	// CookieStatusKept means the domain is allowed/synced.
	CookieStatusKept CookieDomainStatus = "kept"
	// CookieStatusRevoked means the domain is blocked/revoked.
	CookieStatusRevoked CookieDomainStatus = "revoked"
	// CookieStatusUnset means the domain is seen but has no explicit rule.
	CookieStatusUnset CookieDomainStatus = "unset"
)

// Slug returns the CSS status class suffix.
func (s CookieDomainStatus) Slug() string {
	if s == "" {
		return "unset"
	}
	return strings.ToLower(string(s))
}

// Label returns the human-readable chip label for this domain status.
func (s CookieDomainStatus) Label() string {
	switch s {
	case CookieStatusKept:
		return "Synced"
	case CookieStatusRevoked:
		return "Blocked"
	case CookieStatusUnset:
		return "Not synced"
	default:
		return "Not synced"
	}
}

// CookieDomainRow is one domain row in cookies_domains.html.
type CookieDomainRow struct {
	ID      string
	Domain  string
	InVault bool
	Source  string
	Sinks   string
	Synced  string
	New     bool
	Count   int
	Status  CookieDomainStatus
	HasRule bool
}

// DiscoveredDomainRow is one read-only discovered browser domain row on cookies.html.
type DiscoveredDomainRow struct {
	Domain   string
	Machines []string
	Browsers []string
}

// CookiesView holds the body data for cookies.html and cookies_domains.html.
type CookiesView struct {
	Machines       []CookieMachineRow
	SharedHints    []CookieHint
	Blocklist      bool
	HubHost        string
	Q              string
	Shows          []Choice
	SourcesWaiting bool
	Rows           []CookieDomainRow
	Discovered     []DiscoveredDomainRow
}

// CookiesPage is the view model for cookies.html (and cookies_domains.html).
type CookiesPage struct {
	Page Page
	V    CookiesView
	Show string
}

// CookiesOffPage is the view model for cookies_off.html.
type CookiesOffPage struct {
	Page Page
}

// CookieMetaRow is one cookie metadata row (name, flags, expiry — never value!) in cookies_drawer.html.
type CookieMetaRow struct {
	Name    string
	Path    string
	Chips   []string
	Expired bool
	Expiry  string
}

// RevokedCookieRow is one revoked cookie (name + path) in cookies_drawer.html.
type RevokedCookieRow struct {
	Name string
	Path string
}

// CookieDrawerView holds the drawer metadata for one domain in cookies_drawer.html.
type CookieDrawerView struct {
	ID       string
	Domain   string
	Locked   bool
	SeenLine string
	Status   CookieDomainStatus
	Rows     []CookieMetaRow
	Revoked  []RevokedCookieRow
}

// CookiesDrawerFragment is the view model for cookies_drawer.html.
type CookiesDrawerFragment struct {
	Page Page
	D    CookieDrawerView
}
