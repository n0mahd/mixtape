//go:build unix

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
	mxcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// DefaultHubPort is Mixtape Hub's default port.
	DefaultHubPort    uint16 = 7443
	getShInstallCmd          = "curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/n0mahd/mixtape/main/deploy/get.sh | sh -s --"
	maxHubConfigBytes int64  = 64 * 1024
	maxPasskeysBytes  int64  = 512 * 1024
	setupTokenHexLen         = 64
)

// LocalHubInfo is non-secret metadata parsed from ~/.config/mixtape/hub.toml.
type LocalHubInfo struct {
	Origin     string
	ConfigPath string
	StateRoot  string
	StateDir   string
	ListenPort uint16
}

// HubReachMode identifies the reachability mode chosen in the guided Hub Setup Wizard.
type HubReachMode string

// Supported local Hub reachability modes.
const (
	HubReachTailscale  HubReachMode = "tailscale"
	HubReachCloudflare HubReachMode = "cloudflare"
	HubReachLocal      HubReachMode = "local"
)

// SecretString holds sensitive input such as a Cloudflare tunnel token with value-receiver
// redaction and explicit Zero().
type SecretString struct {
	buf []byte
}

// UnmarshalJSON decodes a JSON string into SecretString.
func (s *SecretString) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	s.buf = []byte(raw)
	return nil
}

// String redacts the secret.
func (s SecretString) String() string { return "<redacted>" }

// GoString redacts the secret.
func (s SecretString) GoString() string { return "app.SecretString(<redacted>)" }

// MarshalJSON refuses serialization.
func (s SecretString) MarshalJSON() ([]byte, error) { return nil, mxcrypto.ErrSecretSerialization }

// MarshalText refuses serialization.
func (s SecretString) MarshalText() ([]byte, error) { return nil, mxcrypto.ErrSecretSerialization }

// Trimmed returns the trimmed value for private file writing or redaction.
func (s *SecretString) Trimmed() string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(string(s.buf))
}

// Zero clears the secret buffer in memory.
func (s *SecretString) Zero() {
	if s == nil {
		return
	}
	clear(s.buf)
	s.buf = nil
}

// HubInitRequest matches desktop/src/setup.rs HubInitRequest.
type HubInitRequest struct {
	Mode            HubReachMode `json:"mode"`
	PublicURL       string       `json:"public_url"`
	CloudflareToken SecretString `json:"cloudflare_token"`
	Force           bool         `json:"force"`
}

// HubInitResult matches desktop/src/setup.rs HubInitResult (never carries one-time setup token).
type HubInitResult struct {
	OK               bool     `json:"ok"`
	HubURL           *string  `json:"hub_url"`
	MxtpInstalledNow bool     `json:"mxtp_installed_now"`
	SetupOpened      bool     `json:"setup_opened"`
	Notes            []string `json:"notes"`
	Output           string   `json:"output"`
}

// HubInitPlan is the validated argument list for `mxtp hub init`.
type HubInitPlan struct {
	Mode                HubReachMode
	PublicURL           string
	Args                []string
	TailscalePort       uint16
	CloudflareTokenPath string
}

// HubSetup matches desktop/src/setup.rs HubSetup JSON wire format.
type HubSetup struct {
	OSSupported        bool         `json:"os_supported"`
	TailscaleInstalled bool         `json:"tailscale_installed"`
	TailscaleRunning   bool         `json:"tailscale_running"`
	TailscaleName      *string      `json:"tailscale_name"`
	SuggestedURL       *string      `json:"suggested_url"`
	HubInstalled       bool         `json:"hub_installed"`
	HubConfigured      bool         `json:"hub_configured"`
	HubURL             *string      `json:"hub_url"`
	HubService         ServiceState `json:"hub_service"`
	InstallCommand     string       `json:"install_command"`
}

func readTailscaleStatus(rawJSON string) (running bool, name string) {
	var parsed struct {
		BackendState string `json:"BackendState"`
		Self         *struct {
			DNSName string `json:"DNSName"`
		} `json:"Self"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
		return false, ""
	}
	if parsed.Self != nil {
		cand := strings.ToLower(strings.TrimRight(parsed.Self.DNSName, "."))
		if _, err := policy.HubOrigin("https://" + cand); err == nil {
			name = cand
		}
	}
	return parsed.BackendState == "Running", name
}

func findTailscale() string {
	var trusted []string
	if runtime.GOOS == "darwin" {
		trusted = []string{
			"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
			"/opt/homebrew/bin/tailscale",
			"/usr/local/bin/tailscale",
		}
	} else {
		trusted = []string{
			"/usr/bin/tailscale",
			"/usr/local/bin/tailscale",
			"/bin/tailscale",
			"/usr/sbin/tailscale",
			"/sbin/tailscale",
		}
	}
	for _, p := range trusted {
		if IsSafeExecutable(p) {
			return p
		}
	}
	return FindOnPath("tailscale")
}

// CheckHubSetup inspects Tailscale, mxtp, hub.toml, and the Hub service for the wizard.
func CheckHubSetup(home string) HubSetup {
	osSupported := runtime.GOOS == "linux" || runtime.GOOS == "darwin"
	ts := findTailscale()
	tsRunning := false
	tsName := ""
	if ts != "" {
		out := Run(ts, []string{"status", "--json"}, 5*time.Second, nil)
		tsRunning, tsName = readTailscaleStatus(out.Text)
	}
	hubCfgPath := filepath.Join(home, ".config", "mixtape", "hub.toml")
	_, statErr := os.Stat(hubCfgPath)
	hubConfigured := statErr == nil
	hubURL := ""
	if info, ok := LocalHubInfoAt(home); ok {
		hubURL = info.Origin
	}
	suggested := hubURL
	if suggested == "" && tsName != "" {
		suggested = fmt.Sprintf("https://%s:%d", tsName, DefaultHubPort)
	}
	svc := ServiceUnknown
	if osSupported {
		svc = CheckHub(home)
	}
	installCmd := getShInstallCmd + " https://<this machine's Tailscale name>:7443"
	if suggested != "" {
		installCmd = getShInstallCmd + " " + suggested
	}
	var tsNamePtr, sugPtr, hubURLPtr *string
	if tsName != "" {
		tsNamePtr = &tsName
	}
	if suggested != "" {
		sugPtr = &suggested
	}
	if hubURL != "" {
		hubURLPtr = &hubURL
	}
	return HubSetup{
		OSSupported:        osSupported,
		TailscaleInstalled: ts != "",
		TailscaleRunning:   tsRunning,
		TailscaleName:      tsNamePtr,
		SuggestedURL:       sugPtr,
		HubInstalled:       FindTool(home, "mxtp") != "",
		HubConfigured:      hubConfigured,
		HubURL:             hubURLPtr,
		HubService:         svc,
		InstallCommand:     installCmd,
	}
}

func verifyNoSymlinksBetween(root, target string) bool {
	if !filepath.IsAbs(root) || !filepath.IsAbs(target) {
		return false
	}
	cleanRoot := filepath.Clean(root)
	cleanTarget := filepath.Clean(target)
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	if info, lErr := os.Lstat(cleanRoot); lErr == nil { // #nosec G703 -- cleanRoot is validated absolute path
		if info.Mode()&os.ModeSymlink != 0 {
			return false
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return false
	} else {
		return true
	}
	if rel == "." {
		return true
	}
	cur := cleanRoot
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return false
		}
		cur = filepath.Join(cur, part)
		info, lErr := os.Lstat(cur) // #nosec G703 -- lexically contained inside cleanRoot with .. rejected
		if errors.Is(lErr, os.ErrNotExist) {
			return true
		}
		if lErr != nil || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
	}
	return true
}

func readBoundedRegularFile(path string, maxBytes int64) ([]byte, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0) // #nosec G304 -- symlink-checked config/state path
	if err != nil {
		return nil, false
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes {
		return nil, false
	}
	return data, true
}

// LocalHubInfoAt inspects ~/.config/mixtape/hub.toml safely (no symlinks, bounded read).
func LocalHubInfoAt(home string) (LocalHubInfo, bool) {
	if !filepath.IsAbs(home) {
		return LocalHubInfo{}, false
	}
	hubConfig := filepath.Join(home, ".config", "mixtape", "hub.toml")
	if !verifyNoSymlinksBetween(home, hubConfig) {
		return LocalHubInfo{}, false
	}
	data, ok := readBoundedRegularFile(hubConfig, maxHubConfigBytes)
	if !ok {
		return LocalHubInfo{}, false
	}
	kv, err := parseSimpleTOMLTopLevel(string(data))
	if err != nil {
		return LocalHubInfo{}, false
	}
	origin, err := policy.HubOrigin(kv["public_url"])
	if err != nil {
		return LocalHubInfo{}, false
	}

	stateRoot := home
	stateDir := filepath.Join(home, ".local", "state", "mixtape-hub")
	if rawSD := strings.TrimSpace(kv["state_dir"]); rawSD != "" {
		var expanded string
		switch {
		case strings.HasPrefix(rawSD, "~/"):
			expanded = filepath.Join(home, rawSD[2:])
		case rawSD == "~":
			expanded = home
		case strings.HasPrefix(rawSD, "~"):
			return LocalHubInfo{}, false
		default:
			expanded = rawSD
		}
		if !filepath.IsAbs(expanded) || !verifyNoSymlinksBetween(home, expanded) {
			return LocalHubInfo{}, false
		}
		stateDir = filepath.Clean(expanded)
	} else if os.Getenv("HOME") == home {
		if sdEnv := os.Getenv("STATE_DIRECTORY"); sdEnv != "" {
			first := strings.SplitN(sdEnv, ":", 2)[0]
			if filepath.IsAbs(first) {
				stateRoot = first
				stateDir = first
			}
		} else if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" && filepath.IsAbs(xdg) {
			stateRoot = xdg
			stateDir = filepath.Join(xdg, "mixtape-hub")
		}
	}

	if !verifyNoSymlinksBetween(stateRoot, stateDir) {
		return LocalHubInfo{}, false
	}
	listenPort := resolveListenPort(kv["bind"], origin)
	return LocalHubInfo{
		Origin:     origin,
		ConfigPath: hubConfig,
		StateRoot:  stateRoot,
		StateDir:   stateDir,
		ListenPort: listenPort,
	}, true
}

func resolveListenPort(bind, origin string) uint16 {
	if bind != "" {
		if _, portStr, err := net.SplitHostPort(strings.TrimSpace(bind)); err == nil {
			if p, pErr := strconv.ParseUint(portStr, 10, 16); pErr == nil && p > 0 {
				return uint16(p)
			}
		}
	}
	if u, err := url.Parse(origin); err == nil && u.Scheme == "http" {
		h := strings.ToLower(u.Hostname())
		if h == "localhost" || h == "127.0.0.1" {
			if p, pErr := strconv.ParseUint(u.Port(), 10, 16); pErr == nil && p > 0 {
				return uint16(p)
			}
		}
	}
	return DefaultHubPort
}

// LocalHubHasPasskey reports whether <stateDir>/passkeys.json has at least one enrolled passkey.
func LocalHubHasPasskey(stateRoot, stateDir string) bool {
	p := filepath.Join(stateDir, "passkeys.json")
	if !verifyNoSymlinksBetween(stateRoot, p) {
		return false
	}
	data, ok := readBoundedRegularFile(p, maxPasskeysBytes)
	if !ok {
		return false
	}
	var store struct {
		Keys []struct {
			Passkey map[string]any `json:"passkey"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(data, &store); err != nil {
		return false
	}
	for _, k := range store.Keys {
		if len(k.Passkey) > 0 {
			return true
		}
	}
	return false
}

// LocalHubHasDelegation reports whether <stateDir>/delegation.json exists as a non-empty regular file.
func LocalHubHasDelegation(stateRoot, stateDir string) bool {
	p := filepath.Join(stateDir, "delegation.json")
	if !verifyNoSymlinksBetween(stateRoot, p) {
		return false
	}
	info, err := os.Lstat(p)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() && info.Size() > 0
}

// IsLocalPortListening reports whether 127.0.0.1:<port> accepts TCP connections.
func IsLocalPortListening(port uint16) bool {
	if port == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	if closeErr := conn.Close(); closeErr != nil {
		_ = closeErr
	}
	return true
}

// BuildHubInitPlan validates req and builds the exact `mxtp hub init` argument list.
func BuildHubInitPlan(home string, req HubInitRequest, detectedTailscaleName string) (HubInitPlan, error) {
	args := []string{"hub", "init"}
	var tsPort uint16
	var cfTokenPath string
	var publicURL string

	switch req.Mode {
	case HubReachLocal:
		args = append(args, "--local")
		publicURL = fmt.Sprintf("http://localhost:%d", DefaultHubPort)
	case HubReachTailscale:
		raw := strings.TrimSpace(req.PublicURL)
		if raw == "" {
			if detectedTailscaleName == "" {
				return HubInitPlan{}, errors.New("tailscale isn't connected on this machine yet. Connect Tailscale, or choose Cloudflare Tunnel or This computer only")
			}
			raw = fmt.Sprintf("https://%s:%d", detectedTailscaleName, DefaultHubPort)
		}
		origin, err := policy.HubOrigin(raw)
		if err != nil {
			return HubInitPlan{}, err
		}
		if !strings.HasPrefix(origin, "https://") {
			return HubInitPlan{}, errors.New("tailscale hub address must start with https://")
		}
		tsPort = 443
		if u, uErr := url.Parse(origin); uErr == nil && u.Port() != "" {
			if p, pErr := strconv.ParseUint(u.Port(), 10, 16); pErr == nil && p > 0 {
				tsPort = uint16(p)
			}
		}
		args = append(args, "--public-url", origin)
		publicURL = origin
	case HubReachCloudflare:
		raw := strings.TrimSpace(req.PublicURL)
		if raw == "" {
			return HubInitPlan{}, errors.New("enter the HTTPS domain for your Cloudflare Tunnel (for example https://hub.example.com)")
		}
		origin, err := policy.HubOrigin(raw)
		if err != nil {
			return HubInitPlan{}, err
		}
		if !strings.HasPrefix(origin, "https://") {
			return HubInitPlan{}, errors.New("cloudflare Tunnel address must start with https://")
		}
		if strings.Contains(origin, ".trycloudflare.com") {
			return HubInitPlan{}, errors.New("quick trycloudflare.com URLs change on restart and break passkeys. Use a named Cloudflare Tunnel on your own domain")
		}
		args = append(args, "--public-url", origin)
		tok := req.CloudflareToken.Trimmed()
		if tok != "" {
			for i := range len(tok) {
				if tok[i] <= 0x20 || tok[i] == 0x7f {
					return HubInitPlan{}, errors.New("cloudflare Tunnel token must be a single line with no spaces")
				}
			}
			cfTokenPath = filepath.Join(home, ".config", "mixtape", "cloudflare-tunnel.token")
			args = append(args, "--tunnel-cloudflare-token-file", cfTokenPath)
		}
		publicURL = origin
	default:
		return HubInitPlan{}, fmt.Errorf("unsupported hub setup mode %q", req.Mode)
	}

	if req.Force {
		args = append(args, "--force")
	}
	return HubInitPlan{
		Mode:                req.Mode,
		PublicURL:           publicURL,
		Args:                args,
		TailscalePort:       tsPort,
		CloudflareTokenPath: cfTokenPath,
	}, nil
}

// WritePrivateTokenFile writes token with 0600 permissions inside a 0700 directory.
func WritePrivateTokenFile(path string, token *SecretString) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := safefs.OpenRootNoSymlinkAncestors(dir)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	payload := []byte(token.Trimmed() + "\n")
	defer clear(payload)
	return root.WriteAtomic(filepath.Base(path), payload, 0o600)
}

// ValidateFirstRunSetupURL strictly validates that origin is a canonical Hub origin
// and setupPath is a same-origin /setup/<64-hex> passkey enrolment path.
func ValidateFirstRunSetupURL(origin, setupPath string) (string, error) {
	canonicalOrigin, err := policy.HubOrigin(origin)
	if err != nil {
		return "", fmt.Errorf("%w: invalid hub origin for setup link: %w", policy.ErrSecurity, err)
	}
	trimmedPath := strings.TrimSpace(setupPath)
	tok, hasPrefix := strings.CutPrefix(trimmedPath, "/setup/")
	if !hasPrefix || len(tok) != setupTokenHexLen || !isAllHex(tok) {
		return "", fmt.Errorf("%w: invalid setup link path", policy.ErrSecurity)
	}
	rawURL := canonicalOrigin + "/setup/" + tok
	u, err := url.Parse(rawURL)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: malformed setup link URL", policy.ErrSecurity)
	}
	if !policy.OnHub(u, canonicalOrigin) || !policy.IsSetupPage(u, canonicalOrigin) {
		return "", fmt.Errorf("%w: setup link origin mismatch", policy.ErrSecurity)
	}
	return u.String(), nil
}

// FirstRunSetupPath runs `mxtp hub setup` and returns (origin, "/setup/<64-hex>").
func FirstRunSetupPath(home string) (string, string, error) {
	mxtp := FindTool(home, "mxtp")
	if mxtp == "" {
		return "", "", errors.New("mxtp isn't installed yet. Use the Hub setup wizard to download it first")
	}
	info, ok := LocalHubInfoAt(home)
	if !ok {
		return "", "", errors.New("the hub has no public_url in ~/.config/mixtape/hub.toml, so it can't make passkeys")
	}
	out := Run(mxtp, []string{"hub", "setup"}, 30*time.Second, nil)
	if !out.OK {
		return "", "", errors.New("mxtp hub setup didn't make a link. Check that the hub is configured and try again")
	}
	prefix := info.Origin + "/setup/"
	for word := range strings.FieldsSeq(out.Text) {
		if tok, has := strings.CutPrefix(word, prefix); has && len(tok) == setupTokenHexLen && isAllHex(tok) {
			return info.Origin, "/setup/" + tok, nil
		}
	}
	return "", "", errors.New("mxtp hub setup printed no link for the hub's address")
}

func isAllHex(s string) bool {
	for i := range len(s) {
		b := s[i]
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') && (b < 'A' || b > 'F') {
			return false
		}
	}
	return true
}

// StartLocalHubService installs/starts the OS Hub user service (or falls back to detached `mxtp hub`).
func StartLocalHubService(home, mxtpBin string, listenPort uint16) ([]string, error) {
	var notes []string
	var msg string
	var err error
	if runtime.GOOS == "darwin" {
		msg, err = EnableMacosHubService(home, mxtpBin)
	} else {
		msg, err = EnableLinuxHubService(home)
	}
	if err == nil {
		notes = append(notes, msg)
	} else {
		cmd := exec.CommandContext(context.Background(), mxtpBin, "hub") // #nosec G204 -- verified mxtp binary
		cmd.Stdin = nil
		cmd.Stdout = nil
		cmd.Stderr = nil
		if startErr := cmd.Start(); startErr != nil {
			return nil, fmt.Errorf("couldn't start the hub (%w; direct start failed: %w)", err, startErr)
		}
		go func() {
			if waitErr := cmd.Wait(); waitErr != nil {
				_ = waitErr
			}
		}()
		notes = append(notes, fmt.Sprintf("Started the hub directly for this session (%v).", err))
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if IsLocalPortListening(listenPort) {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	return notes, nil
}

// StartLocalHub starts the local Hub background service (or detached fallback),
// optionally configures `tailscale serve` when plan.TailscalePort > 0, and returns
// status/remediation notes matching desktop/src/setup.rs start_local_hub.
func StartLocalHub(home, mxtpBin string, plan HubInitPlan) ([]string, error) {
	listenPort := DefaultHubPort
	if info, ok := LocalHubInfoAt(home); ok {
		listenPort = info.ListenPort
	}
	notes, err := StartLocalHubService(home, mxtpBin, listenPort)
	if err != nil {
		return nil, err
	}
	if tsNote := configureTailscaleServe(plan.TailscalePort, listenPort, findTailscale, Run); tsNote != "" {
		notes = append(notes, tsNote)
	}
	return notes, nil
}

func configureTailscaleServe(
	tailscalePort, listenPort uint16,
	findTS func() string,
	runCmd func(program string, args []string, limit time.Duration, secrets []string) RunOutput,
) string {
	if tailscalePort == 0 || listenPort == 0 || findTS == nil || runCmd == nil {
		return ""
	}
	ts := findTS()
	if ts == "" {
		return ""
	}
	httpsArg := fmt.Sprintf("--https=%d", tailscalePort)
	upstream := fmt.Sprintf("http://127.0.0.1:%d", listenPort)
	out := runCmd(ts, []string{"serve", "--bg", httpsArg, upstream}, 15*time.Second, nil)
	if out.OK {
		return fmt.Sprintf("Published the hub on Tailscale HTTPS port %d.", tailscalePort)
	}
	return fmt.Sprintf(
		"Tailscale Serve needs operator permission. If the hub doesn't load over Tailscale yet, run: tailscale serve --bg --https=%d %s",
		tailscalePort,
		upstream,
	)
}

// EnsureLocalHubRunning starts the local Hub only when neither its TCP port nor OS service is active.
func EnsureLocalHubRunning(home, mxtpBin string, listenPort uint16) ([]string, error) {
	if IsLocalPortListening(listenPort) || CheckHub(home) == ServiceActive {
		return nil, nil
	}
	return StartLocalHubService(home, mxtpBin, listenPort)
}

// PairLocalHub pairs this machine with its own local Hub via `mxtp hub pair-local`.
func PairLocalHub(home, mxtpBin string, runInitialSync bool) error {
	info, ok := LocalHubInfoAt(home)
	if !ok {
		return errors.New("no local hub is configured on this machine")
	}
	if !LocalHubHasPasskey(info.StateRoot, info.StateDir) {
		return errors.New("enroll your first passkey on the hub before connecting this machine")
	}
	out := Run(mxtpBin, []string{"hub", "pair-local", "--config", info.ConfigPath}, 60*time.Second, nil)
	if !out.OK {
		tok := ReadPairingSnapshot(home).TokenValue()
		cleaned := Clean(out.Text, []string{tok})
		if strings.Contains(cleaned, `unknown command "pair-local"`) || strings.Contains(cleaned, "unknown command 'pair-local'") {
			return errors.New("this machine's mxtp is too old to connect automatically to the local hub. Update mxtp and try again")
		}
		if cleaned == "" {
			return errors.New("couldn't connect this machine to the local hub")
		}
		return errors.New(cleaned)
	}
	_ = EnableBackgroundSync(home, mxtpBin)
	if runInitialSync {
		RunBestEffortInitialSync(mxtpBin)
	}
	return nil
}

// RunBestEffortInitialSync runs one best-effort `mxtp run --summary`.
func RunBestEffortInitialSync(mxtpBin string) {
	_ = Run(mxtpBin, []string{"run", "--summary"}, 60*time.Second, nil)
}
