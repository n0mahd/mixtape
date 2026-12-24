package catalog

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Machine status constants matching `mxtp status --json` and Mixtape Desktop.
const (
	DefaultCDPPort       uint16 = 9223
	DefaultT3OverlayPort uint16 = 47391
	NoTimer                     = "Background sync isn't set up, so updates arrive only when you press Sync now. Run the hub's install command in a terminal to add it."
)

// Led is the machine status light shown in Mixtape Desktop and `mxtp status --json`.
type Led string

const (
	// LedSynced means paired and up to date with no fault.
	LedSynced Led = "synced"
	// LedSyncing means a sync pass is currently running.
	LedSyncing Led = "syncing"
	// LedWaiting means paired, awaiting first update.
	LedWaiting Led = "waiting"
	// LedAttention means a machine fault needs action here.
	LedAttention Led = "attention"
	// LedNotPaired means not paired with any hub (default).
	LedNotPaired Led = "not-paired"
)

// Word returns the capitalized status label matching documents/design.md.
func (l Led) Word() string {
	switch l {
	case LedSynced:
		return "Synced"
	case LedSyncing:
		return "Syncing"
	case LedWaiting:
		return "Waiting"
	case LedAttention:
		return "Attention"
	case LedNotPaired:
		return "Not paired"
	}
	return "Not paired"
}

// MarshalJSON defaults zero Led to "not-paired".
func (l Led) MarshalJSON() ([]byte, error) {
	if l == "" {
		return json.Marshal(string(LedNotPaired))
	}
	return json.Marshal(string(l))
}

// StatusProblem is one line in the machine Attention card (Decision 0089).
type StatusProblem struct {
	Text  string `json:"text"`
	Fault bool   `json:"fault"`
}

// DetectedAgent describes one harness or host detected on this machine.
type DetectedAgent struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Marker string `json:"marker"`
	Host   bool   `json:"host"`
}

// CookiesConsent holds local browser sign-in consent (never any token or cookie value).
type CookiesConsent struct {
	Source   bool     `json:"source"`
	Sink     bool     `json:"sink"`
	CDPPort  uint16   `json:"cdp_port"`
	Browsers []string `json:"browsers"`
}

// DefaultCookiesConsent returns CookiesConsent with DefaultCDPPort.
func DefaultCookiesConsent() CookiesConsent {
	return CookiesConsent{
		CDPPort:  DefaultCDPPort,
		Browsers: []string{},
	}
}

// UnmarshalJSON defaults omitted cdp_port to DefaultCDPPort.
func (c *CookiesConsent) UnmarshalJSON(data []byte) error {
	type alias CookiesConsent
	aux := alias{CDPPort: DefaultCDPPort}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.CDPPort == 0 {
		aux.CDPPort = DefaultCDPPort
	}
	if aux.Browsers == nil {
		aux.Browsers = []string{}
	}
	*c = CookiesConsent(aux)
	return nil
}

// OverlayServiceStatus reports whether the user-level t3-overlay service is running.
type OverlayServiceStatus string

const (
	// OverlayActive means the background overlay service is running.
	OverlayActive OverlayServiceStatus = "active"
	// OverlayStopped means the background overlay service is stopped.
	OverlayStopped OverlayServiceStatus = "stopped"
)

// T3OverlayStatus is returned by `mxtp t3-overlay status --json` and `mxtp status --json`.
type T3OverlayStatus struct {
	T3Detected        bool                 `json:"t3_detected"`
	Enabled           bool                 `json:"enabled"`
	Service           OverlayServiceStatus `json:"service"`
	ServiceInstalled  bool                 `json:"service_installed"`
	Listening         bool                 `json:"listening"`
	Port              uint16               `json:"port"`
	URL               string               `json:"url"`
	FrontendDir       string               `json:"frontend_dir,omitempty"`
	Fingerprint       *string              `json:"fingerprint"`
	DesktopConfigured bool                 `json:"desktop_configured"`
}

// AppThemeStatus reports Mixtape theme status for one external host app.
type AppThemeStatus struct {
	Detected  bool    `json:"detected"`
	Installed bool    `json:"installed"`
	Active    bool    `json:"active"`
	Mode      *string `json:"mode"`
}

// AppThemesStatus combines theme status for Herdr Desktop and T3 Code.
type AppThemesStatus struct {
	HerdrDesktop AppThemeStatus `json:"herdr_desktop"`
	T3           AppThemeStatus `json:"t3"`
}

// MachineStatus is the canonical JSON wire struct emitted by `mxtp status --json`
// and consumed by Mixtape Desktop. Never holds any secret or machine token.
type MachineStatus struct {
	Paired             bool             `json:"paired"`
	Led                Led              `json:"led"`
	Headline           string           `json:"headline"`
	HubURL             *string          `json:"hub_url"`
	HubHost            *string          `json:"hub_host"`
	ClientID           *string          `json:"client_id,omitempty"`
	MachineName        *string          `json:"machine_name"`
	AppliedUpdate      *uint64          `json:"applied_update"`
	LastOKAt           *uint64          `json:"last_ok_at"`
	LastChangeAt       *uint64          `json:"last_change_at"`
	Problems           []StatusProblem  `json:"problems"`
	Agents             []DetectedAgent  `json:"agents"`
	MxtpVersion        *string          `json:"mxtp_version"`
	Cookies            CookiesConsent   `json:"cookies"`
	BoardRemoteActions bool             `json:"board_remote_actions"`
	T3Overlay          *T3OverlayStatus `json:"t3_overlay"`
	AppThemes          *AppThemesStatus `json:"app_themes"`
	ReadError          *string          `json:"read_error"`
}

// UnmarshalJSON defaults omitted Cookies.CDPPort to DefaultCDPPort and nil slices to empty slices.
func (s *MachineStatus) UnmarshalJSON(data []byte) error {
	type alias MachineStatus
	aux := alias{
		Led:     LedNotPaired,
		Cookies: DefaultCookiesConsent(),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.Led == "" {
		aux.Led = LedNotPaired
	}
	if aux.Problems == nil {
		aux.Problems = []StatusProblem{}
	}
	if aux.Agents == nil {
		aux.Agents = []DetectedAgent{}
	}
	if aux.Cookies.CDPPort == 0 {
		aux.Cookies.CDPPort = DefaultCDPPort
	}
	if aux.Cookies.Browsers == nil {
		aux.Cookies.Browsers = []string{}
	}
	*s = MachineStatus(aux)
	return nil
}

// BuildProblems builds the Attention card lines: read error first, contact error next,
// then classified raw problems (faults before notes), filtering benign requires skips.
func BuildProblems(readError *string, lastContactError *ContactError, rawProblems []string) []StatusProblem {
	var out []StatusProblem
	if lastContactError != nil {
		out = append(out, StatusProblem{
			Text:  fmt.Sprintf("Can't reach the hub (%s).", lastContactError.Kind.Label()),
			Fault: true,
		})
	}
	lines := make([]StatusProblem, 0, len(rawProblems))
	for _, t := range rawProblems {
		if IsBenignRequiresSkip(t) {
			continue
		}
		lines = append(lines, StatusProblem{Text: t, Fault: IsFault(t)})
	}
	slices.SortStableFunc(lines, func(a, b StatusProblem) int {
		if a.Fault == b.Fault {
			return 0
		}
		if a.Fault {
			return -1
		}
		return 1
	})
	out = append(out, lines...)
	if readError != nil {
		out = append([]StatusProblem{{Text: *readError, Fault: true}}, out...)
	}
	return out
}

// ComputeLed computes the machine status light from pairing, errors, update, and syncing state.
func ComputeLed(paired, hasReadError bool, problems []StatusProblem, appliedUpdate *uint64, syncing bool) Led {
	if !paired && !hasReadError {
		return LedNotPaired
	}
	if syncing {
		return LedSyncing
	}
	for _, p := range problems {
		if p.Fault {
			return LedAttention
		}
	}
	if appliedUpdate == nil {
		return LedWaiting
	}
	return LedSynced
}

// Headline formats the status headline ("Synced · Update 14", "Not paired", ...).
func Headline(led Led, applied *uint64) string {
	switch led {
	case LedNotPaired:
		return "Not paired"
	case LedWaiting:
		return "Paired · waiting for the first update"
	case LedAttention:
		if applied == nil {
			return "Attention needed"
		}
		return fmt.Sprintf("%s · Update %d", led.Word(), *applied)
	case LedSynced, LedSyncing:
		if applied != nil {
			return fmt.Sprintf("%s · Update %d", led.Word(), *applied)
		}
		return led.Word()
	}
	return led.Word()
}

// Tooltip formats the desktop tray icon tooltip.
func Tooltip(headlineStr string, machine, hubHost *string) string {
	if machine != nil && hubHost != nil {
		return fmt.Sprintf("Mixtape: %s\n%s on %s", headlineStr, *machine, *hubHost)
	}
	return fmt.Sprintf("Mixtape: %s", headlineStr)
}

// DisplayHost extracts the host name of an origin without scheme or port.
func DisplayHost(origin string) string {
	rest := origin
	if _, after, ok := strings.Cut(origin, "://"); ok {
		rest = after
	}
	if host, _, ok := strings.Cut(rest, ":"); ok {
		return host
	}
	return rest
}

// IsFault reports whether a raw problem line from mxtp is an actionable machine fault (Decision 0089).
func IsFault(text string) bool {
	notes := strings.Contains(text, "in Mixtape yet") && strings.Contains(text, "bring")
	hookSkipped := strings.HasPrefix(text, "hook ") &&
		(strings.Contains(text, " skipped here") || strings.Contains(text, " skipped: "))
	skillSkipped := (strings.HasPrefix(text, "skill ") ||
		strings.HasPrefix(text, "command ") ||
		strings.HasPrefix(text, "subagent ")) &&
		(strings.Contains(text, " skipped: ") ||
			strings.Contains(text, " skipped here: ") ||
			strings.Contains(text, " is in both the knowledge repo and the public skills repo"))
	shadowed := strings.Contains(text, " has its own skill ") &&
		strings.HasSuffix(text, "the global skill of that name isn't linked there")
	unmanagedLink := strings.Contains(text, " links to ") &&
		strings.HasSuffix(text, ", which Mixtape doesn't manage, so it was left alone")
	ownFolder := strings.Contains(text, " is your own folder or file, so Mixtape didn't link ")
	unmanagedFile := strings.HasSuffix(text, " isn't a file Mixtape made, so it was left alone")
	mcpNotice := (strings.HasPrefix(text, "MCP server ") &&
		(strings.Contains(text, " is set up by hand in ") ||
			strings.Contains(text, " isn't set up on this machine") ||
			strings.Contains(text, " skipped: ") ||
			strings.Contains(text, " refused: "))) ||
		strings.Contains(text, " is also set up by hand in ")
	return !notes && !hookSkipped && !skillSkipped && !shadowed && !unmanagedLink && !ownFolder && !unmanagedFile && !mcpNotice
}
