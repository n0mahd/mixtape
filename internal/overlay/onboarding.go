//go:build unix

package overlay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// T3 Code onboarding and user-service constants matching crates/mixtape-client/src/t3_overlay/onboarding.rs.
const (
	T3UserdataRel              = ".t3/userdata"
	T3DesktopSettingsRel       = ".t3/userdata/desktop-settings.json"
	T3DesktopSettingsBackupRel = ".t3/userdata/desktop-settings.json.mixtape-backup"
	SystemdUnitName            = "mxtp-t3-overlay.service"
	LaunchdLabel               = "dev.mxtp.t3-overlay"
	LaunchdPlistName           = "dev.mxtp.t3-overlay.plist"
)

// ConfigureDesktopOutcome reports the result of ConfigureT3Desktop.
type ConfigureDesktopOutcome struct {
	AlreadyConfigured bool
	BackupCreated     bool
}

// UnconfigureDesktopKind classifies UnconfigureT3Desktop outcomes.
type UnconfigureDesktopKind uint8

const (
	// UnconfigureNotPresent means desktop-settings.json did not exist.
	UnconfigureNotPresent UnconfigureDesktopKind = iota + 1
	// UnconfigureNotConfigured means customFrontend was absent.
	UnconfigureNotConfigured
	// UnconfigureRemoved means Mixtape's customFrontend was removed.
	UnconfigureRemoved
	// UnconfigurePreservedOther means a third-party customFrontend was left untouched.
	UnconfigurePreservedOther
)

// UnconfigureDesktopOutcome reports the result of UnconfigureT3Desktop.
type UnconfigureDesktopOutcome struct {
	Kind        UnconfigureDesktopKind
	OtherServer string
}

// DisableT3Outcome reports the result of DisableT3OverlayWith.
type DisableT3Outcome struct {
	KeptSharedService bool
	DesktopOutcome    UnconfigureDesktopOutcome
}

// ServiceRestartOutcome reports the result of RestartOverlayServiceIfActive.
type ServiceRestartOutcome uint8

const (
	// ServiceRestarted means the active overlay service was asked to restart.
	ServiceRestarted ServiceRestartOutcome = iota + 1
	// ServiceNotActive means the service was not installed or not currently active.
	ServiceNotActive
	// ServiceUnavailable means the service manager was unavailable or returned a non-fatal error.
	ServiceUnavailable
)

// ParseOverlayPort validates a non-zero TCP port string (1..=65535).
func ParseOverlayPort(raw string) (uint16, error) {
	n, err := strconv.ParseUint(raw, 10, 16)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("invalid --port %q: expected a port between 1 and 65535", raw)
	}
	return uint16(n), nil
}

// LoopbackURL returns the canonical loopback overlay URL for port.
func LoopbackURL(port uint16) string {
	return fmt.Sprintf("http://127.0.0.1:%d", port)
}

// IsT3Detected reports whether ~/.t3/userdata exists as a directory under home.
func IsT3Detected(home string) bool {
	info, err := os.Stat(filepath.Join(home, T3UserdataRel))
	return err == nil && info != nil && info.IsDir()
}

// CollectT3Status gathers read-only status for `mxtp t3-overlay status [--json]`.
// Never creates keys, config files, or directories.
func CollectT3Status(ctx context.Context, paths Paths) catalog.T3OverlayStatus {
	t3Cfg, err := LoadT3Config(paths.Config)
	if err != nil {
		t3Cfg = DefaultT3Config()
	}
	port := t3Cfg.OverlayPort
	u := LoopbackURL(port)

	var pubKey string
	var fingerprint *string
	if pk, fp, ok, pubErr := LoadExistingPublic(paths.T3OverlayKey); pubErr == nil && ok {
		pubKey = pk
		fpCopy := fp
		fingerprint = &fpCopy
	}
	installed, svcStatus := probeOverlayService(ctx, paths.Home)
	listening := isLoopbackListening(ctx, port)
	desktopConfigured := IsT3DesktopConfigured(paths.Home, port, pubKey)

	return catalog.T3OverlayStatus{
		T3Detected:        IsT3Detected(paths.Home),
		Enabled:           t3Cfg.Overlay,
		Service:           svcStatus,
		ServiceInstalled:  installed,
		Listening:         listening,
		Port:              port,
		URL:               u,
		Fingerprint:       fingerprint,
		DesktopConfigured: desktopConfigured,
	}
}

func isLoopbackListening(ctx context.Context, port uint16) bool {
	dialer := &net.Dialer{Timeout: 150 * time.Millisecond}
	conn, err := dialer.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	closeQuietly(conn)
	return true
}

// DisableT3OverlayWith disables `[t3].overlay`, removes Mixtape's customFrontend from
// desktop-settings.json, and stops the shared service ONLY if Herdr Desktop overlay is not enabled.
func DisableT3OverlayWith(paths Paths, stopService func(home string) error) (DisableT3Outcome, error) {
	currentCfg, err := LoadT3Config(paths.Config)
	if err != nil {
		currentCfg = DefaultT3Config()
	}
	existingPub := ""
	if pk, _, ok, pubErr := LoadExistingPublic(paths.T3OverlayKey); pubErr == nil && ok {
		existingPub = pk
	}

	keptShared := IsHerdrOverlayEnabled(paths)
	if !keptShared {
		if stopErr := stopService(paths.Home); stopErr != nil {
			return DisableT3Outcome{}, stopErr
		}
	}

	if _, updErr := UpdateT3Config(paths.Config, func(c *T3Config) {
		c.Overlay = false
	}); updErr != nil {
		return DisableT3Outcome{}, updErr
	}

	desktopOut, err := UnconfigureT3Desktop(paths.Home, currentCfg.OverlayPort, existingPub)
	if err != nil {
		return DisableT3Outcome{}, err
	}
	return DisableT3Outcome{
		KeptSharedService: keptShared,
		DesktopOutcome:    desktopOut,
	}, nil
}

// ---------------------------------------------------------------- desktop-settings.json

func rejectSymlinkDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("couldn't inspect %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; refusing to modify T3 Code Desktop settings", path)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory; refusing to modify T3 Code Desktop settings", path)
	}
	return nil
}

func rejectSymlinkFile(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("couldn't inspect %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%s is a symlink; refusing to modify it", path)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not a regular file; refusing to modify it", path)
	}
	return true, nil
}

// ConfigureT3Desktop atomically sets ONLY `"customFrontend"` in ~/.t3/userdata/desktop-settings.json,
// creating `{}` if missing, refusing symlinks, creating a one-time `.mixtape-backup` before
// first edit, and preserving all other keys verbatim.
func ConfigureT3Desktop(home string, port uint16, publicKeyB64URL string) (ConfigureDesktopOutcome, error) {
	t3Dir := filepath.Join(home, ".t3")
	userdataDir := filepath.Join(home, T3UserdataRel)
	settingsPath := filepath.Join(home, T3DesktopSettingsRel)
	backupPath := filepath.Join(home, T3DesktopSettingsBackupRel)

	if err := rejectSymlinkDir(t3Dir); err != nil {
		return ConfigureDesktopOutcome{}, err
	}
	if err := rejectSymlinkDir(userdataDir); err != nil {
		return ConfigureDesktopOutcome{}, err
	}
	existed, err := rejectSymlinkFile(settingsPath)
	if err != nil {
		return ConfigureDesktopOutcome{}, err
	}

	desiredCF := map[string]any{
		"server":    LoopbackURL(port),
		"publicKey": publicKeyB64URL,
	}

	var obj map[string]any
	var origBytes []byte
	if existed {
		raw, readErr := safefs.ReadBoundedRegular(settingsPath, maxSettingsBytes)
		if readErr != nil {
			return ConfigureDesktopOutcome{}, fmt.Errorf("couldn't read %s: %w", settingsPath, readErr)
		}
		var parsed any
		if decErr := json.Unmarshal(raw, &parsed); decErr != nil {
			return ConfigureDesktopOutcome{}, fmt.Errorf("%s isn't valid JSON: %w", settingsPath, decErr)
		}
		m, ok := parsed.(map[string]any)
		if !ok {
			return ConfigureDesktopOutcome{}, fmt.Errorf("%s must contain a top-level JSON object", settingsPath)
		}
		if existingCF, okCF := m["customFrontend"].(map[string]any); okCF &&
			len(existingCF) == 2 &&
			existingCF["server"] == desiredCF["server"] &&
			existingCF["publicKey"] == desiredCF["publicKey"] {
			return ConfigureDesktopOutcome{AlreadyConfigured: true}, nil
		}
		obj = m
		origBytes = raw
	} else {
		if mkErr := os.MkdirAll(userdataDir, 0o700); mkErr != nil {
			return ConfigureDesktopOutcome{}, fmt.Errorf("couldn't create %s: %w", userdataDir, mkErr)
		}
		obj = make(map[string]any)
	}

	backupCreated := false
	if origBytes != nil {
		backupExists, bkErr := rejectSymlinkFile(backupPath)
		if bkErr != nil {
			return ConfigureDesktopOutcome{}, bkErr
		}
		if !backupExists {
			if writeErr := safefs.WriteAtomicPath(backupPath, origBytes, 0o600); writeErr != nil {
				return ConfigureDesktopOutcome{}, fmt.Errorf("couldn't write backup %s: %w", backupPath, writeErr)
			}
			backupCreated = true
		}
	}

	obj["customFrontend"] = desiredCF
	rendered, err := marshalPrettyJSON(obj)
	if err != nil {
		return ConfigureDesktopOutcome{}, err
	}
	if _, err := rejectSymlinkFile(settingsPath); err != nil {
		return ConfigureDesktopOutcome{}, err
	}
	if err := safefs.WriteAtomicPath(settingsPath, rendered, 0); err != nil {
		return ConfigureDesktopOutcome{}, fmt.Errorf("couldn't write %s: %w", settingsPath, err)
	}
	return ConfigureDesktopOutcome{BackupCreated: backupCreated}, nil
}

func customFrontendMatchesMixtape(cf any, port uint16, overlayPubKey string) bool {
	obj, ok := cf.(map[string]any)
	if !ok {
		return false
	}
	server, ok := obj["server"].(string)
	if !ok {
		return false
	}
	normalized := strings.TrimRight(server, "/")
	if normalized == LoopbackURL(port) {
		return true
	}
	if strings.HasPrefix(normalized, "http://127.0.0.1:") && overlayPubKey != "" {
		if pk, okPK := obj["publicKey"].(string); okPK && pk == overlayPubKey {
			return true
		}
	}
	return false
}

// UnconfigureT3Desktop removes ONLY `"customFrontend"` from ~/.t3/userdata/desktop-settings.json
// when it points at Mixtape's loopback overlay, leaving third-party frontends and all other settings intact.
func UnconfigureT3Desktop(home string, port uint16, overlayPubKey string) (UnconfigureDesktopOutcome, error) {
	t3Dir := filepath.Join(home, ".t3")
	userdataDir := filepath.Join(home, T3UserdataRel)
	settingsPath := filepath.Join(home, T3DesktopSettingsRel)

	if err := rejectSymlinkDir(t3Dir); err != nil {
		return UnconfigureDesktopOutcome{}, err
	}
	if err := rejectSymlinkDir(userdataDir); err != nil {
		return UnconfigureDesktopOutcome{}, err
	}
	existed, err := rejectSymlinkFile(settingsPath)
	if err != nil {
		return UnconfigureDesktopOutcome{}, err
	}
	if !existed {
		return UnconfigureDesktopOutcome{Kind: UnconfigureNotPresent}, nil
	}

	raw, err := safefs.ReadBoundedRegular(settingsPath, maxSettingsBytes)
	if err != nil {
		return UnconfigureDesktopOutcome{}, fmt.Errorf("couldn't read %s: %w", settingsPath, err)
	}
	var parsed any
	if decErr := json.Unmarshal(raw, &parsed); decErr != nil {
		return UnconfigureDesktopOutcome{}, fmt.Errorf("%s isn't valid JSON: %w", settingsPath, decErr)
	}
	obj, ok := parsed.(map[string]any)
	if !ok {
		return UnconfigureDesktopOutcome{}, fmt.Errorf("%s must contain a top-level JSON object", settingsPath)
	}
	cf, hasCF := obj["customFrontend"]
	if !hasCF {
		return UnconfigureDesktopOutcome{Kind: UnconfigureNotConfigured}, nil
	}
	if !customFrontendMatchesMixtape(cf, port, overlayPubKey) {
		other := "unknown"
		if cfObj, okObj := cf.(map[string]any); okObj {
			if s, okStr := cfObj["server"].(string); okStr && s != "" {
				other = s
			}
		}
		return UnconfigureDesktopOutcome{Kind: UnconfigurePreservedOther, OtherServer: other}, nil
	}

	delete(obj, "customFrontend")
	rendered, err := marshalPrettyJSON(obj)
	if err != nil {
		return UnconfigureDesktopOutcome{}, err
	}
	if _, err := rejectSymlinkFile(settingsPath); err != nil {
		return UnconfigureDesktopOutcome{}, err
	}
	if err := safefs.WriteAtomicPath(settingsPath, rendered, 0); err != nil {
		return UnconfigureDesktopOutcome{}, fmt.Errorf("couldn't write %s: %w", settingsPath, err)
	}
	return UnconfigureDesktopOutcome{Kind: UnconfigureRemoved}, nil
}

// IsT3DesktopConfigured performs a read-only check for whether desktop-settings.json points
// T3 Code Desktop at Mixtape's overlay URL and exact public key.
func IsT3DesktopConfigured(home string, port uint16, overlayPubKey string) bool {
	if overlayPubKey == "" {
		return false
	}
	settingsPath := filepath.Join(home, T3DesktopSettingsRel)
	info, err := os.Lstat(settingsPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false
	}
	raw, err := safefs.ReadBoundedRegular(settingsPath, maxSettingsBytes)
	if err != nil {
		return false
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return false
	}
	cf, ok := obj["customFrontend"].(map[string]any)
	if !ok {
		return false
	}
	server, ok := cf["server"].(string)
	if !ok || strings.TrimRight(server, "/") != LoopbackURL(port) {
		return false
	}
	pk, ok := cf["publicKey"].(string)
	return ok && pk == overlayPubKey
}

func marshalPrettyJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ---------------------------------------------------------------- user services

// RenderSystemdUnit renders the Linux systemd user unit (~/.config/systemd/user/mxtp-t3-overlay.service).
func RenderSystemdUnit() string {
	return `# Mixtape T3 Code overlay proxy (managed by ` + "`mxtp t3-overlay enable|disable`" + `).
# Runs on loopback (127.0.0.1) and reads its port from ~/.config/mixtape/client.toml.
[Unit]
Description=Mixtape T3 Code overlay proxy

[Service]
Type=simple
ExecStart="%h/.local/bin/mxtp" t3-overlay
Restart=on-failure
RestartSec=3
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
LockPersonality=yes
RestrictRealtime=yes
ProtectKernelTunables=yes
SystemCallArchitectures=native

[Install]
WantedBy=default.target
`
}

// RenderLaunchdPlist renders the macOS launchd agent plist (~/Library/LaunchAgents/dev.mxtp.t3-overlay.plist).
func RenderLaunchdPlist(home string) (string, error) {
	if home == "" || strings.ContainsFunc(home, unicode.IsControl) {
		return "", fmt.Errorf("%q contains control characters or is empty", home)
	}
	homeXML := xmlEscape(strings.TrimRight(home, "/"))
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- Mixtape T3 Code overlay proxy (managed by `+"`mxtp t3-overlay enable|disable`"+`). -->
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s/.local/bin/mxtp</string>
    <string>t3-overlay</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>%s</string>
    <key>PATH</key>
    <string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>5</integer>
  <key>Umask</key>
  <integer>63</integer>
  <key>ProcessType</key>
  <string>Background</string>
  <key>StandardOutPath</key>
  <string>%s/Library/Logs/mxtp-t3-overlay.log</string>
  <key>StandardErrorPath</key>
  <string>%s/Library/Logs/mxtp-t3-overlay.log</string>
</dict>
</plist>
`, LaunchdLabel, homeXML, homeXML, homeXML, homeXML), nil
}

func xmlEscape(s string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		"\"", "&quot;",
		"'", "&apos;",
	).Replace(s)
}

// SystemdUnitPath returns the path to the Linux systemd user unit file for home.
// Only consults XDG_CONFIG_HOME when home matches $HOME so isolated test homes never leak.
func SystemdUnitPath(home string) string {
	configRoot := filepath.Join(home, ".config")
	if os.Getenv("HOME") == home {
		if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" && filepath.IsAbs(xdg) {
			configRoot = xdg
		}
	}
	return filepath.Join(configRoot, "systemd", "user", SystemdUnitName)
}

// LaunchdPlistPath returns the path to the macOS launchd plist file for home.
func LaunchdPlistPath(home string) string {
	return filepath.Join(home, "Library", "LaunchAgents", LaunchdPlistName)
}

// CmdRunner runs an external service-manager command and returns (exitCode, stdout, stderr, err).
type CmdRunner func(ctx context.Context, program string, args ...string) (exitCode int, stdout, stderr string, err error)

func defaultCmdRunner(ctx context.Context, program string, args ...string) (int, string, string, error) {
	//nolint:gosec // G204: callers pass fixed service-manager binaries ("systemctl", "launchctl", "id").
	cmd := exec.CommandContext(ctx, program, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	stdout := strings.TrimSpace(outBuf.String())
	stderr := strings.TrimSpace(errBuf.String())
	if err == nil {
		return 0, stdout, stderr, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), stdout, stderr, nil
	}
	return -1, stdout, stderr, err
}

func probeOverlayService(ctx context.Context, home string) (bool, catalog.OverlayServiceStatus) {
	if runtime.GOOS == "darwin" {
		if _, err := os.Stat(LaunchdPlistPath(home)); err != nil {
			return false, catalog.OverlayStopped
		}
		code, uid, _, err := defaultCmdRunner(ctx, "id", "-u")
		if err != nil || code != 0 || uid == "" {
			return true, catalog.OverlayStopped
		}
		for _, domain := range []string{"gui", "user"} {
			target := fmt.Sprintf("%s/%s/%s", domain, uid, LaunchdLabel)
			if c, out, _, rErr := defaultCmdRunner(ctx, "launchctl", "print", target); rErr == nil && c == 0 && strings.Contains(out, "state = running") {
				return true, catalog.OverlayActive
			}
		}
		return true, catalog.OverlayStopped
	}
	if _, err := os.Stat(SystemdUnitPath(home)); err != nil {
		return false, catalog.OverlayStopped
	}
	code, out, _, err := defaultCmdRunner(ctx, "systemctl", "--user", "is-active", SystemdUnitName)
	if err == nil && code == 0 {
		switch out {
		case "active", "activating", "reloading", "refreshing":
			return true, catalog.OverlayActive
		}
	}
	return true, catalog.OverlayStopped
}

// RestartOverlayServiceIfActive best-effort restarts the overlay user service ONLY when
// its unit/plist is installed under home and currently active.
func RestartOverlayServiceIfActive(ctx context.Context, home string) ServiceRestartOutcome {
	return RestartOverlayServiceIfActiveWith(ctx, home, defaultCmdRunner)
}

// RestartOverlayServiceIfActiveWith is the testable form of RestartOverlayServiceIfActive.
func RestartOverlayServiceIfActiveWith(ctx context.Context, home string, run CmdRunner) ServiceRestartOutcome {
	if runtime.GOOS == "darwin" {
		if _, err := os.Stat(LaunchdPlistPath(home)); err != nil {
			return ServiceNotActive
		}
		return restartLaunchdWith(ctx, run)
	}
	if _, err := os.Stat(SystemdUnitPath(home)); err != nil {
		return ServiceNotActive
	}
	return restartSystemdWith(ctx, run)
}

func restartSystemdWith(ctx context.Context, run CmdRunner) ServiceRestartOutcome {
	code, _, _, err := run(ctx, "systemctl", "--user", "is-active", "--quiet", SystemdUnitName)
	if err != nil {
		return ServiceUnavailable
	}
	switch code {
	case 0:
	case 3, 4:
		return ServiceNotActive
	default:
		return ServiceUnavailable
	}
	code2, _, _, err2 := run(ctx, "systemctl", "--user", "try-restart", "--no-block", SystemdUnitName)
	if err2 != nil || code2 != 0 {
		return ServiceUnavailable
	}
	return ServiceRestarted
}

func restartLaunchdWith(ctx context.Context, run CmdRunner) ServiceRestartOutcome {
	code, uid, _, err := run(ctx, "id", "-u")
	if err != nil || code != 0 || uid == "" || !allASCIIDigits(uid) {
		return ServiceUnavailable
	}
	sawLaunchctl := false
	for _, domain := range []string{"gui", "user"} {
		target := fmt.Sprintf("%s/%s/%s", domain, uid, LaunchdLabel)
		c, out, _, rErr := run(ctx, "launchctl", "print", target)
		if rErr != nil {
			return ServiceUnavailable
		}
		sawLaunchctl = true
		if c == 0 && strings.Contains(out, "state = running") {
			kc, _, _, kErr := run(ctx, "launchctl", "kickstart", "-k", target)
			if kErr == nil && kc == 0 {
				return ServiceRestarted
			}
			return ServiceUnavailable
		}
	}
	if sawLaunchctl {
		return ServiceNotActive
	}
	return ServiceUnavailable
}

func allASCIIDigits(s string) bool {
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
