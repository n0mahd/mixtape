//go:build unix

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
	mxcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// NoTimerNotice matches mixtape_core::status::NO_TIMER.
	NoTimerNotice = "Background sync isn't set up for this login. Press Sync now, or re-run the hub's install command."
	queryTimeout  = 5 * time.Second
)

// LED mirrors mixtape_core::status::Led.
type LED string

// Standard Mixtape Desktop LED status indicators.
const (
	LEDSynced    LED = "synced"
	LEDSyncing   LED = "syncing"
	LEDWaiting   LED = "waiting"
	LEDAttention LED = "attention"
	LEDNotPaired LED = "not-paired"
)

// Problem mirrors mixtape_core::status::Problem.
type Problem struct {
	Text  string `json:"text"`
	Fault bool   `json:"fault"`
}

// CookiesConsent mirrors mixtape_core::status::CookiesConsent.
type CookiesConsent struct {
	Source   bool     `json:"source"`
	Sink     bool     `json:"sink"`
	CDPPort  uint16   `json:"cdp_port"`
	Browsers []string `json:"browsers"`
}

// T3OverlayStatus mirrors mixtape_core::status::T3OverlayStatus.
type T3OverlayStatus struct {
	T3Detected        bool    `json:"t3_detected"`
	Enabled           bool    `json:"enabled"`
	Service           string  `json:"service"`
	ServiceInstalled  bool    `json:"service_installed"`
	Listening         bool    `json:"listening"`
	Port              uint16  `json:"port"`
	URL               string  `json:"url"`
	Fingerprint       *string `json:"fingerprint"`
	DesktopConfigured bool    `json:"desktop_configured"`
}

// HerdrOverlayStatus mirrors desktop/src/status.rs HerdrOverlayStatus.
type HerdrOverlayStatus struct {
	HerdrDetected    bool   `json:"herdr_detected"`
	Enabled          bool   `json:"enabled"`
	ModInstalled     bool   `json:"mod_installed"`
	Service          string `json:"service"`
	ServiceInstalled bool   `json:"service_installed"`
	Listening        bool   `json:"listening"`
	SessionPresent   bool   `json:"session_present"`
	Port             uint16 `json:"port"`
	URL              string `json:"url"`
	LookIntegrated   bool   `json:"look_integrated"`
}

// LinuxPasskeyHelperStatus mirrors desktop/src/status.rs LinuxPasskeyHelperStatus.
type LinuxPasskeyHelperStatus struct {
	Installed  bool `json:"installed"`
	CanInstall bool `json:"can_install"`
}

// MachineStatus matches `mxtp status --json` output wire-for-wire.
type MachineStatus struct {
	Paired             bool             `json:"paired"`
	LED                LED              `json:"led"`
	Headline           string           `json:"headline"`
	HubURL             *string          `json:"hub_url"`
	HubHost            *string          `json:"hub_host"`
	ClientID           *string          `json:"client_id,omitempty"`
	MachineName        *string          `json:"machine_name"`
	AppliedUpdate      *uint64          `json:"applied_update"`
	LastOKAt           *uint64          `json:"last_ok_at"`
	LastChangeAt       *uint64          `json:"last_change_at"`
	Problems           []Problem        `json:"problems"`
	Agents             []DetectedAgent  `json:"agents"`
	MxtpVersion        *string          `json:"mxtp_version"`
	Cookies            CookiesConsent   `json:"cookies"`
	BoardRemoteActions bool             `json:"board_remote_actions"`
	T3Overlay          *T3OverlayStatus `json:"t3_overlay"`
	AppThemes          json.RawMessage  `json:"app_themes"`
	ReadError          *string          `json:"read_error"`
}

// Status is the exact flattened JSON payload returned by `get_status`.
// Never holds or serializes any machine token.
type Status struct {
	Paired             bool                      `json:"paired"`
	LED                LED                       `json:"led"`
	Headline           string                    `json:"headline"`
	HubURL             *string                   `json:"hub_url"`
	HubHost            *string                   `json:"hub_host"`
	MachineName        *string                   `json:"machine_name"`
	AppliedUpdate      *uint64                   `json:"applied_update"`
	LastOKAt           *uint64                   `json:"last_ok_at"`
	LastChangeAt       *uint64                   `json:"last_change_at"`
	Problems           []Problem                 `json:"problems"`
	Agents             []DetectedAgent           `json:"agents"`
	MxtpVersion        *string                   `json:"mxtp_version"`
	MxtpFound          bool                      `json:"mxtp_found"`
	Services           Services                  `json:"services"`
	Cookies            CookiesConsent            `json:"cookies"`
	BoardRemoteActions bool                      `json:"board_remote_actions"`
	T3Overlay          *T3OverlayStatus          `json:"t3_overlay"`
	HerdrOverlay       *HerdrOverlayStatus       `json:"herdr_overlay"`
	AppThemes          json.RawMessage           `json:"app_themes"`
	LinuxPasskeyHelper *LinuxPasskeyHelperStatus `json:"linux_passkey_helper"`
	ReadError          *string                   `json:"read_error"`
}

// TraySummary is the lightweight status summary used to update the 9-item tray menu.
type TraySummary struct {
	Paired        bool
	LED           LED
	Headline      string
	HubURL        string
	HubHost       string
	MachineName   string
	AppliedUpdate *uint64
}

// SecretToken holds the machine token solely for redacting CLI stdout/stderr.
// Value receivers guarantee it is redacted in all formatting and refused in JSON/text marshaling.
type SecretToken struct {
	raw string
}

// String redacts the machine token.
func (t SecretToken) String() string { return "Token(<hidden>)" }

// GoString redacts the machine token.
func (t SecretToken) GoString() string { return "app.SecretToken(<hidden>)" }

// MarshalJSON refuses serialization.
func (t SecretToken) MarshalJSON() ([]byte, error) { return nil, mxcrypto.ErrSecretSerialization }

// MarshalText refuses serialization.
func (t SecretToken) MarshalText() ([]byte, error) { return nil, mxcrypto.ErrSecretSerialization }

// Value returns the raw token string for redaction matching only.
func (t SecretToken) Value() string { return t.raw }

// PairingConfig holds the minimal fields read from ~/.config/mixtape/client.toml.
type PairingConfig struct {
	Hub                string
	ClientID           string
	Machine            string
	Token              SecretToken
	BoardRemoteActions bool
}

// PairingSnapshot is a lightweight read-only snapshot of client.toml.
type PairingSnapshot struct {
	Pairing   *PairingConfig
	ReadError string
}

// ReadPairingSnapshot parses ~/.config/mixtape/client.toml without leaking its token.
func ReadPairingSnapshot(home string) PairingSnapshot {
	cfgPath := filepath.Join(home, ".config", "mixtape", "client.toml")
	data, err := os.ReadFile(cfgPath) // #nosec G304 -- fixed user client.toml path
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return PairingSnapshot{}
		}
		return PairingSnapshot{ReadError: fmt.Sprintf("can't read %s: %v", cfgPath, err)}
	}
	defer clear(data)

	cfg, parseErr := parseClientTOML(string(data))
	if parseErr != nil {
		return PairingSnapshot{ReadError: fmt.Sprintf("%s isn't valid", cfgPath)}
	}
	return PairingSnapshot{Pairing: &cfg}
}

// Paired reports whether client.toml parsed cleanly with a hub.
func (s PairingSnapshot) Paired() bool {
	return s.Pairing != nil && s.HubURL() != ""
}

// HubURL returns the validated canonical hub origin from client.toml, or "".
func (s PairingSnapshot) HubURL() string {
	if s.Pairing == nil {
		return ""
	}
	origin, err := policy.HubOrigin(s.Pairing.Hub)
	if err != nil {
		return ""
	}
	return origin
}

// ClientID returns the non-secret paired client_id from client.toml.
func (s PairingSnapshot) ClientID() string {
	if s.Pairing == nil {
		return ""
	}
	id, _ := policy.SanitizeClientID(s.Pairing.ClientID)
	return id
}

// TokenValue returns the machine token solely for redacting mxtp output.
func (s PairingSnapshot) TokenValue() string {
	if s.Pairing == nil {
		return ""
	}
	return s.Pairing.Token.Value()
}

// ComputeLED mirrors mixtape_core::status::compute_led.
func ComputeLED(paired, hasReadErr bool, problems []Problem, appliedUpdate *uint64, syncing bool) LED {
	if hasReadErr {
		return LEDAttention
	}
	if !paired {
		return LEDNotPaired
	}
	if syncing {
		return LEDSyncing
	}
	for _, p := range problems {
		if p.Fault {
			return LEDAttention
		}
	}
	if appliedUpdate == nil {
		return LEDWaiting
	}
	return LEDSynced
}

// Headline mirrors mixtape_core::status::headline.
func Headline(led LED, appliedUpdate *uint64) string {
	switch led {
	case LEDSynced:
		if appliedUpdate != nil {
			return fmt.Sprintf("Synced · Update %d", *appliedUpdate)
		}
		return "Synced"
	case LEDSyncing:
		if appliedUpdate != nil {
			return fmt.Sprintf("Syncing · Update %d", *appliedUpdate)
		}
		return "Syncing…"
	case LEDWaiting:
		return "Waiting for first update"
	case LEDAttention:
		return "Needs attention"
	case LEDNotPaired:
		return "Not paired"
	default:
		return "Mixtape"
	}
}

// DisplayHost extracts a readable host[:port] from a hub origin URL.
func DisplayHost(origin string) string {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return origin
	}
	return u.Hostname()
}

// Tooltip mirrors mixtape_core::status::tooltip.
func Tooltip(headline, machineName, hubHost string) string {
	parts := []string{"Mixtape"}
	if headline != "" {
		parts = append(parts, headline)
	}
	if machineName != "" {
		parts = append(parts, machineName)
	}
	if hubHost != "" {
		parts = append(parts, hubHost)
	}
	return strings.Join(parts, " — ")
}

// StatusFromMachine builds the full flattened Status payload matching desktop/src/status.rs.
func StatusFromMachine(
	machine MachineStatus,
	mxtpFound bool,
	syncing bool,
	services Services,
	herdr *HerdrOverlayStatus,
	linuxHelper *LinuxPasskeyHelperStatus,
) Status {
	var hubURL, hubHost *string
	if machine.HubURL != nil {
		if canon, err := policy.HubOrigin(*machine.HubURL); err == nil {
			hubURL = &canon
			h := DisplayHost(canon)
			hubHost = &h
		}
	}
	problems := make([]Problem, len(machine.Problems))
	copy(problems, machine.Problems)
	if machine.Paired && services.Timer == ServiceMissing {
		problems = append(problems, Problem{Text: NoTimerNotice, Fault: false})
	}
	agents := machine.Agents
	if agents == nil {
		agents = []DetectedAgent{}
	}
	cookies := machine.Cookies
	if cookies.Browsers == nil {
		cookies.Browsers = []string{}
	}
	if cookies.CDPPort == 0 {
		cookies.CDPPort = 9223
	}
	led := ComputeLED(machine.Paired, machine.ReadError != nil, problems, machine.AppliedUpdate, syncing)
	hl := Headline(led, machine.AppliedUpdate)
	appThemes := machine.AppThemes
	if len(appThemes) == 0 {
		appThemes = json.RawMessage("null")
	}

	return Status{
		Paired:             machine.Paired,
		LED:                led,
		Headline:           hl,
		HubURL:             hubURL,
		HubHost:            hubHost,
		MachineName:        machine.MachineName,
		AppliedUpdate:      machine.AppliedUpdate,
		LastOKAt:           machine.LastOKAt,
		LastChangeAt:       machine.LastChangeAt,
		Problems:           problems,
		Agents:             agents,
		MxtpVersion:        machine.MxtpVersion,
		MxtpFound:          mxtpFound,
		Services:           services,
		Cookies:            cookies,
		BoardRemoteActions: machine.BoardRemoteActions,
		T3Overlay:          machine.T3Overlay,
		HerdrOverlay:       herdr,
		AppThemes:          appThemes,
		LinuxPasskeyHelper: linuxHelper,
		ReadError:          machine.ReadError,
	}
}

// FallbackStatus builds Status when mxtp isn't installed or predates `mxtp status --json`.
func (s PairingSnapshot) FallbackStatus(
	syncing bool,
	agents []DetectedAgent,
	mxtpVersion string,
	mxtpFound bool,
	services Services,
	herdr *HerdrOverlayStatus,
	linuxHelper *LinuxPasskeyHelperStatus,
) Status {
	var problems []Problem
	var readErrPtr *string
	if s.ReadError != "" {
		re := s.ReadError
		readErrPtr = &re
		problems = []Problem{{Text: re, Fault: true}}
	}
	var hubURLPtr *string
	if u := s.HubURL(); u != "" {
		hubURLPtr = &u
	}
	var machinePtr *string
	boardRemote := false
	if s.Pairing != nil {
		if s.Pairing.Machine != "" {
			m := s.Pairing.Machine
			machinePtr = &m
		}
		boardRemote = s.Pairing.BoardRemoteActions
	}
	var verPtr *string
	if mxtpVersion != "" {
		v := mxtpVersion
		verPtr = &v
	}
	return StatusFromMachine(MachineStatus{
		Paired:             s.Paired(),
		HubURL:             hubURLPtr,
		MachineName:        machinePtr,
		Problems:           problems,
		Agents:             agents,
		MxtpVersion:        verPtr,
		BoardRemoteActions: boardRemote,
		ReadError:          readErrPtr,
	}, mxtpFound, syncing, services, herdr, linuxHelper)
}

// TraySummaryFromMachine builds a TraySummary from MachineStatus.
func TraySummaryFromMachine(machine MachineStatus, syncing bool) TraySummary {
	var hubURL, hubHost string
	if machine.HubURL != nil {
		if canon, err := policy.HubOrigin(*machine.HubURL); err == nil {
			hubURL = canon
			hubHost = DisplayHost(canon)
		}
	}
	led := ComputeLED(machine.Paired, machine.ReadError != nil, machine.Problems, machine.AppliedUpdate, syncing)
	var machineName string
	if machine.MachineName != nil {
		machineName = *machine.MachineName
	}
	var applied *uint64
	if machine.AppliedUpdate != nil {
		v := *machine.AppliedUpdate
		applied = &v
	}
	return TraySummary{
		Paired:        machine.Paired,
		LED:           led,
		Headline:      Headline(led, machine.AppliedUpdate),
		HubURL:        hubURL,
		HubHost:       hubHost,
		MachineName:   machineName,
		AppliedUpdate: applied,
	}
}

func readAppliedUpdateFromState(home string) *uint64 {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	statePath := filepath.Join(home, ".local", "state", "mixtape-client", "state.json")
	raw, err := safefs.ReadBoundedRegular(statePath, 4*1024*1024)
	if err != nil {
		return nil
	}
	var st struct {
		LastApplied *uint64 `json:"last_applied"`
	}
	if uErr := json.Unmarshal(raw, &st); uErr != nil || st.LastApplied == nil {
		return nil
	}
	v := *st.LastApplied
	return &v
}

// TraySummary builds a fallback TraySummary from PairingSnapshot.
func (s PairingSnapshot) TraySummary(syncing bool) TraySummary {
	var problems []Problem
	var readErrPtr *string
	if s.ReadError != "" {
		re := s.ReadError
		readErrPtr = &re
		problems = []Problem{{Text: re, Fault: true}}
	}
	var hubURLPtr *string
	if u := s.HubURL(); u != "" {
		hubURLPtr = &u
	}
	var machinePtr *string
	if s.Pairing != nil && s.Pairing.Machine != "" {
		m := s.Pairing.Machine
		machinePtr = &m
	}
	return TraySummaryFromMachine(MachineStatus{
		Paired:      s.Paired(),
		HubURL:      hubURLPtr,
		MachineName: machinePtr,
		Problems:    problems,
		ReadError:   readErrPtr,
	}, syncing)
}

// QueryMxtp runs `mxtp status --json` read-only with bounded capture.
func QueryMxtp(mxtpBin string) (MachineStatus, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	return QueryMxtpContext(ctx, mxtpBin)
}

// QueryMxtpContext runs `mxtp status --json` read-only under ctx with bounded capture.
func QueryMxtpContext(ctx context.Context, mxtpBin string) (MachineStatus, bool) {
	raw, ok := RunStdoutContext(ctx, mxtpBin, []string{"status", "--json"})
	if !ok {
		return MachineStatus{}, false
	}
	var st MachineStatus
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &st); err != nil {
		return MachineStatus{}, false
	}
	return st, true
}

// QueryHerdrOverlay runs `mxtp herdr-overlay status --json` read-only.
func QueryHerdrOverlay(mxtpBin string) *HerdrOverlayStatus {
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	return QueryHerdrOverlayContext(ctx, mxtpBin)
}

// QueryHerdrOverlayContext runs `mxtp herdr-overlay status --json` read-only under ctx.
func QueryHerdrOverlayContext(ctx context.Context, mxtpBin string) *HerdrOverlayStatus {
	raw, ok := RunStdoutContext(ctx, mxtpBin, []string{"herdr-overlay", "status", "--json"})
	if !ok {
		return nil
	}
	var st HerdrOverlayStatus
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &st); err != nil {
		return nil
	}
	return &st
}

// parseSimpleTOMLTopLevel parses top-level key = value pairs (strings, booleans,
// and single-line or multi-line arrays) while accepting trailing `#` comments on
// section headers and strictly rejecting malformed headers, unterminated arrays,
// or unterminated quotes.
func parseSimpleTOMLTopLevel(text string) (map[string]string, error) {
	out := make(map[string]string)
	inSection := false
	inArray := false
	arrayKey := ""
	arrayDepth := 0
	var arrayBuf strings.Builder

	for rawLine := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if inArray {
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			closed, rest, nextDepth, err := scanTOMLArraySegment(line, arrayDepth)
			if err != nil {
				return nil, err
			}
			arrayDepth = nextDepth
			if arrayBuf.Len() > 0 {
				arrayBuf.WriteByte(' ')
			}
			arrayBuf.WriteString(rest)
			if closed {
				out[arrayKey] = strings.TrimSpace(arrayBuf.String())
				inArray = false
				arrayKey = ""
				arrayDepth = 0
				arrayBuf.Reset()
			}
			continue
		}

		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !isValidTOMLSectionHeader(line) {
				return nil, errors.New("malformed TOML section header")
			}
			inSection = true
			continue
		}
		if inSection {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, errors.New("malformed TOML assignment")
		}
		k := strings.TrimSpace(key)
		v := strings.TrimSpace(val)
		if k == "" || v == "" {
			return nil, errors.New("empty TOML key or value")
		}
		switch {
		case strings.HasPrefix(v, `"`):
			parsed, err := parseTOMLBasicString(v)
			if err != nil {
				return nil, err
			}
			out[k] = parsed
		case strings.HasPrefix(v, `'`):
			end := strings.IndexByte(v[1:], '\'')
			if end == -1 {
				return nil, errors.New("unterminated TOML literal string")
			}
			rest := strings.TrimSpace(v[2+end:])
			if rest != "" && !strings.HasPrefix(rest, "#") {
				return nil, errors.New("trailing characters after TOML literal string")
			}
			out[k] = v[1 : 1+end]
		case strings.HasPrefix(v, "["):
			closed, cleaned, nextDepth, err := scanTOMLArraySegment(v, 0)
			if err != nil {
				return nil, err
			}
			if closed {
				out[k] = strings.TrimSpace(cleaned)
			} else {
				inArray = true
				arrayKey = k
				arrayDepth = nextDepth
				arrayBuf.Reset()
				arrayBuf.WriteString(cleaned)
			}
		default:
			if idx := strings.IndexByte(v, '#'); idx != -1 {
				v = strings.TrimSpace(v[:idx])
			}
			out[k] = v
		}
	}
	if inArray {
		return nil, errors.New("unterminated TOML array")
	}
	return out, nil
}

func isValidTOMLSectionHeader(line string) bool {
	isArrayTable := strings.HasPrefix(line, "[[")
	pos := 1
	if isArrayTable {
		pos = 2
	}
	n := len(line)
	skipWS := func() {
		for pos < n && (line[pos] == ' ' || line[pos] == '\t') {
			pos++
		}
	}

	skipWS()
	segments := 0
	for {
		if pos >= n {
			return false
		}
		switch line[pos] {
		case '"':
			pos++
			escaped := false
			closed := false
			for pos < n {
				c := line[pos]
				pos++
				if escaped {
					escaped = false
					continue
				}
				if c == '\\' {
					escaped = true
					continue
				}
				if c == '"' {
					closed = true
					break
				}
			}
			if !closed {
				return false
			}
		case '\'':
			pos++
			closed := false
			for pos < n {
				c := line[pos]
				pos++
				if c == '\'' {
					closed = true
					break
				}
			}
			if !closed {
				return false
			}
		default:
			start := pos
			for pos < n && isTOMLBareKeyByte(line[pos]) {
				pos++
			}
			if pos == start {
				return false
			}
		}
		segments++
		skipWS()
		if pos < n && line[pos] == '.' {
			pos++
			skipWS()
			continue
		}
		break
	}
	if segments == 0 {
		return false
	}
	if isArrayTable {
		if pos+1 >= n || line[pos] != ']' || line[pos+1] != ']' {
			return false
		}
		pos += 2
	} else {
		if pos >= n || line[pos] != ']' {
			return false
		}
		pos++
	}
	rest := strings.TrimSpace(line[pos:])
	return rest == "" || strings.HasPrefix(rest, "#")
}

func isTOMLBareKeyByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '_' || b == '-'
}

func scanTOMLArraySegment(line string, depth int) (closed bool, cleaned string, nextDepth int, err error) {
	inDouble := false
	inSingle := false
	escaped := false
	var b strings.Builder
	b.Grow(len(line))

	for i := range len(line) {
		c := line[i]
		if escaped {
			b.WriteByte(c)
			escaped = false
			continue
		}
		if inDouble {
			b.WriteByte(c)
			switch c {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			}
			continue
		}
		if inSingle {
			b.WriteByte(c)
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
			b.WriteByte(c)
		case '\'':
			inSingle = true
			b.WriteByte(c)
		case '#':
			return false, strings.TrimSpace(b.String()), depth, nil
		case '[':
			depth++
			b.WriteByte(c)
		case ']':
			depth--
			if depth < 0 {
				return false, "", 0, errors.New("unexpected closing bracket in TOML array")
			}
			b.WriteByte(c)
			if depth == 0 {
				rest := strings.TrimSpace(line[i+1:])
				if rest != "" && !strings.HasPrefix(rest, "#") {
					return false, "", 0, errors.New("trailing characters after TOML array")
				}
				return true, strings.TrimSpace(b.String()), 0, nil
			}
		default:
			b.WriteByte(c)
		}
	}
	if inDouble || inSingle {
		return false, "", 0, errors.New("unterminated TOML string in array")
	}
	return false, strings.TrimSpace(b.String()), depth, nil
}

func parseTOMLBasicString(v string) (string, error) {
	if len(v) < 2 || v[0] != '"' {
		return "", errors.New("invalid TOML string")
	}
	var b strings.Builder
	escaped := false
	for i := 1; i < len(v); i++ {
		c := v[i]
		if escaped {
			switch c {
			case '"', '\\':
				b.WriteByte(c)
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(c)
			}
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == '"' {
			rest := strings.TrimSpace(v[i+1:])
			if rest != "" && !strings.HasPrefix(rest, "#") {
				return "", errors.New("trailing characters after TOML string")
			}
			return b.String(), nil
		}
		b.WriteByte(c)
	}
	return "", errors.New("unterminated TOML string")
}

func parseClientTOML(text string) (PairingConfig, error) {
	kv, err := parseSimpleTOMLTopLevel(text)
	if err != nil {
		return PairingConfig{}, err
	}
	hub := kv["hub"]
	machine := kv["machine"]
	if hub == "" || machine == "" {
		return PairingConfig{}, errors.New("client.toml missing required hub or machine field")
	}
	return PairingConfig{
		Hub:                hub,
		ClientID:           kv["client_id"],
		Machine:            machine,
		Token:              SecretToken{raw: kv["token"]},
		BoardRemoteActions: kv["board_remote_actions"] == "true",
	}, nil
}
