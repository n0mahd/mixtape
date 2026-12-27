package webviews

import "fmt"

// SettingsSyncView holds the Background sync panel state on settings.html.
type SettingsSyncView struct {
	State    SyncState
	Problem  string
	NeedsTap string
}

// UpdateHistoryRow is one signed update history row on settings.html.
type UpdateHistoryRow struct {
	Number     uint64
	Date       string
	Passkey    string
	Summary    string
	AutoSynced bool
}

// SettingsKeyRow is one enrolled passkey row on settings.html.
type SettingsKeyRow struct {
	ID       string
	Name     string
	Added    string
	AddedBy  string
	LastUsed string
}

// PasskeyWindowOption is one dropdown choice for sensitive-action verification window.
type PasskeyWindowOption struct {
	Secs     int64
	Label    string
	Selected bool
}

// PasskeyVerificationView holds the sensitive-action verification window state on settings.html.
type PasskeyVerificationView struct {
	CurrentSecs  int64
	Options      []PasskeyWindowOption
	UnlockedLeft string
}

// NewCLITokenView is the one-time CLI token banner shown immediately after creation.
type NewCLITokenView struct {
	Name    string
	Command string
	Token   string
}

// CLITokenRow is one existing CLI token row on settings.html.
type CLITokenRow struct {
	ID       string
	Name     string
	Created  string
	LastUsed string
}

// ConnectedAppRow is one OAuth 2.1 Remote MCP connected app row on settings.html.
type ConnectedAppRow struct {
	ID         string
	Name       string
	ScopeLabel string
	Created    string
	LastUsed   string
}

// SettingsArtifactsView holds the Artifacts section state on settings.html.
type SettingsArtifactsView struct {
	Enabled           bool
	Listener          bool
	DomainsActive     int
	DomainsTotal      int
	Bind              string
	BindInput         string
	BindFromFile      bool
	ShareURL          string
	PublicURLFromFile bool
	Usage             string
	Quota             string
	Percent           int
}

// GatewayUseSummary summarizes recent MCP gateway calls on settings.html.
type GatewayUseSummary struct {
	Total         int
	Allowed       int
	Denied        int
	LatestServer  string
	LatestTool    string
	LatestWhen    string
	LatestAllowed bool
}

// Headline formats the total/allowed/denied count summary.
func (g GatewayUseSummary) Headline() string {
	if g.Denied > 0 {
		return fmt.Sprintf("%s · %d allowed, %d denied", Plural(g.Total, "recent call", "recent calls"), g.Allowed, g.Denied)
	}
	return Plural(g.Total, "recent call", "recent calls") + " · all allowed"
}

// SettingsRemoteAccessView holds the Remote access section state on settings.html.
// Never contains raw tunnel tokens.
type SettingsRemoteAccessView struct {
	PasskeyOnly      bool
	Enabled          bool
	Provider         string
	State            string
	StateWord        string
	StateLED         string
	PublicURL        string
	RelayURL         string
	Subdomain        string
	LastError        string
	HasToken         bool
	CloudflaredFound bool
	CanPairHTTPS     bool
}

// SettingsRecoveryCodesView holds the secret-free passkey recovery codes summary on settings.html.
type SettingsRecoveryCodesView struct {
	Configured bool
	Remaining  int
	Total      int
	Summary    string
}

// SettingsPage is the view model for settings.html.
type SettingsPage struct {
	Page                      Page
	Sync                      *SettingsSyncView
	AutoUpdateAll             bool
	PushAfterSave             bool
	HubVersion                string
	HubUpdateStatus           string
	HubUpdateAvailable        bool
	HubUpdateActionLabel      string
	OffersSend                bool
	NeedsTap                  string
	Waiting                   string
	BuildsWaiting             string
	Updates                   []UpdateHistoryRow
	Keys                      []SettingsKeyRow
	PasskeyVerification       PasskeyVerificationView
	RecoveryCodes             SettingsRecoveryCodesView
	RemoteAccess              SettingsRemoteAccessView
	NewToken                  *NewCLITokenView
	TokenError                string
	Tokens                    []CLITokenRow
	RemoteMCPURL              string
	OAuthProtectedResourceURL string
	OAuthAuthServerURL        string
	ConnectedApps             []ConnectedAppRow
	Dream                     DreamView
	Cookies                   *bool
	Artifacts                 *SettingsArtifactsView
	T3BackupEnabled           bool
	RoutinesCount             int
	GatewaySummary            GatewayUseSummary
}
