//go:build unix

package cookies

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	defaultLaunchReadyTimeout = 8 * time.Second
	defaultLaunchPollStep     = 200 * time.Millisecond
)

// Launched describes the Chromium-family sink browser ready on 127.0.0.1:<Port>.
type Launched struct {
	Browser        string `json:"browser"`
	Port           uint16 `json:"port"`
	AlreadyRunning bool   `json:"already_running"`
	ProfileDir     string `json:"profile_dir"`
}

var chromiumSearchOrder = []Browser{
	BrowserChrome,
	BrowserChromium,
	BrowserBrave,
	BrowserEdge,
	BrowserArdia,
}

func linuxChromiumBins(browser Browser) []string {
	switch browser {
	case BrowserChrome:
		return []string{"google-chrome-stable", "google-chrome"}
	case BrowserChromium:
		return []string{"chromium", "chromium-browser"}
	case BrowserBrave:
		return []string{"brave-browser", "brave"}
	case BrowserEdge:
		return []string{"microsoft-edge-stable", "microsoft-edge"}
	case BrowserArdia:
		return []string{"ardia"}
	case BrowserArc, BrowserDia, BrowserFirefox, BrowserZen, BrowserLibreWolf, BrowserFloorp, BrowserSafari:
		return nil
	default:
		return nil
	}
}

func macosChromiumApps(browser Browser) []string {
	switch browser {
	case BrowserChrome:
		return []string{"Google Chrome.app/Contents/MacOS/Google Chrome"}
	case BrowserChromium:
		return []string{"Chromium.app/Contents/MacOS/Chromium"}
	case BrowserBrave:
		return []string{"Brave Browser.app/Contents/MacOS/Brave Browser"}
	case BrowserEdge:
		return []string{"Microsoft Edge.app/Contents/MacOS/Microsoft Edge"}
	case BrowserArdia:
		return []string{"Ardia.app/Contents/MacOS/Ardia"}
	case BrowserArc, BrowserDia, BrowserFirefox, BrowserZen, BrowserLibreWolf, BrowserFloorp, BrowserSafari:
		return nil
	default:
		return nil
	}
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path) // #nosec G703 -- path joined from allowlisted browser binary names and search dirs
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode()&0o111 != 0
}

func findInDirs(rel string, dirs []string) (string, bool) {
	for _, d := range dirs {
		if d == "" {
			continue
		}
		cand := filepath.Join(d, rel)
		if isExecutableFile(cand) {
			return cand, true
		}
	}
	return "", false
}

// FindChromiumBinary locates an executable Chromium-family browser binary for osKind.
func FindChromiumBinary(home string, osKind OS, browser Browser) (string, bool) {
	switch osKind {
	case OSLinux:
		names := linuxChromiumBins(browser)
		if len(names) == 0 {
			return "", false
		}
		dirs := filepath.SplitList(os.Getenv("PATH"))
		for _, extra := range []string{
			filepath.Join(home, ".local", "bin"),
			"/usr/local/bin",
			"/usr/bin",
			"/snap/bin",
		} {
			if !slices.Contains(dirs, extra) {
				dirs = append(dirs, extra)
			}
		}
		for _, name := range names {
			if p, ok := findInDirs(name, dirs); ok {
				return p, true
			}
		}
		return "", false
	case OSMacOS:
		apps := macosChromiumApps(browser)
		if len(apps) == 0 {
			return "", false
		}
		roots := []string{"/Applications", filepath.Join(home, "Applications")}
		for _, rel := range apps {
			if p, ok := findInDirs(rel, roots); ok {
				return p, true
			}
		}
		return "", false
	default:
		return "", false
	}
}

// PickChromiumBrowser selects an installed Chromium-family browser binary,
// honoring preferred if set, else configured Chromium browsers, else default search order.
func PickChromiumBrowser(home string, osKind OS, preferred *Browser, configured []string) (Browser, string, error) {
	if preferred != nil {
		b := *preferred
		if b.Family() != BrowserFamilyChromium || (len(linuxChromiumBins(b)) == 0 && len(macosChromiumApps(b)) == 0) {
			return "", "", fmt.Errorf("%s can't be launched as a cookie sink; use Chrome, Chromium, Brave, Edge or Ardia", b.DisplayName())
		}
		bin, ok := FindChromiumBinary(home, osKind, b)
		if !ok {
			return "", "", fmt.Errorf("%s isn't installed on this machine", b.DisplayName())
		}
		return b, bin, nil
	}
	var order []Browser
	for _, spec := range configured {
		slug, _, _ := strings.Cut(spec, ":")
		if b, ok := BrowserFromSlug(strings.ToLower(strings.TrimSpace(slug))); ok && slices.Contains(chromiumSearchOrder, b) {
			if !slices.Contains(order, b) {
				order = append(order, b)
			}
		}
	}
	for _, b := range chromiumSearchOrder {
		if !slices.Contains(order, b) {
			order = append(order, b)
		}
	}
	for _, b := range order {
		if bin, ok := FindChromiumBinary(home, osKind, b); ok {
			return b, bin, nil
		}
	}
	return "", "", errors.New("no Chromium browser (Chrome, Chromium, Brave, Edge or Ardia) was found on this machine; install one to receive synced cookies")
}

// SinkProfileDir returns the dedicated 0700 profile directory under stateDir for
// Mixtape's cookie-sink Chromium browser.
func SinkProfileDir(stateDir string) string {
	return filepath.Join(stateDir, "cookies-browser")
}

// ValidateLaunchURL validates an optional starting URL: http:// or https:// only,
// with no whitespace or control characters, never a CLI flag.
func ValidateLaunchURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "https://") && !strings.HasPrefix(trimmed, "http://") {
		return "", errors.New("--url must be an http:// or https:// address")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", errors.New("--url must be an http:// or https:// address")
		}
	}
	return trimmed, nil
}

// LaunchOptions configures LaunchSinkBrowser.
type LaunchOptions struct {
	Home         string
	ProfileDir   string
	Port         uint16
	OS           OS
	Preferred    *Browser
	Configured   []string
	URL          string
	Headless     bool
	NoSandbox    bool
	ReadyTimeout time.Duration
	PollStep     time.Duration
	CDPVersion   func(ctx context.Context, port uint16) (Version, error)
	Spawn        func(bin string, args []string) error
}

// LaunchSinkBrowser ensures a Chromium-family browser is listening on 127.0.0.1:<Port>,
// launching one with a dedicated 0700 --user-data-dir if nothing answers yet.
func LaunchSinkBrowser(ctx context.Context, opts LaunchOptions) (Launched, error) {
	port := opts.Port
	if port == 0 {
		port = DefaultCDPPort
	}
	cdpFn := opts.CDPVersion
	if cdpFn == nil {
		cdpFn = FetchVersion
	}
	if ver, err := cdpFn(ctx, port); err == nil {
		return Launched{
			Browser:        ver.Browser,
			Port:           port,
			AlreadyRunning: true,
			ProfileDir:     opts.ProfileDir,
		}, nil
	}

	var startURL string
	if strings.TrimSpace(opts.URL) != "" {
		u, err := ValidateLaunchURL(opts.URL)
		if err != nil {
			return Launched{}, err
		}
		startURL = u
	}

	browser, bin, err := PickChromiumBrowser(opts.Home, opts.OS, opts.Preferred, opts.Configured)
	if err != nil {
		return Launched{}, err
	}
	if opts.ProfileDir == "" {
		return Launched{}, errors.New("browser profile directory is required")
	}
	if symErr := safefs.CheckNoSymlinksAlong(opts.ProfileDir); symErr != nil {
		return Launched{}, fmt.Errorf("can't use browser profile folder %s: %w", opts.ProfileDir, symErr)
	}
	if mkErr := os.MkdirAll(opts.ProfileDir, 0o700); mkErr != nil {
		return Launched{}, fmt.Errorf("can't create browser profile folder %s: %w", opts.ProfileDir, mkErr)
	}
	if chErr := os.Chmod(opts.ProfileDir, 0o700); chErr != nil { // #nosec G302 -- directory requires 0700 owner-only traversal
		return Launched{}, fmt.Errorf("can't tighten permissions on %s: %w", opts.ProfileDir, chErr)
	}

	args := []string{
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--remote-debugging-address=127.0.0.1",
		fmt.Sprintf("--user-data-dir=%s", opts.ProfileDir),
		"--no-first-run",
		"--no-default-browser-check",
	}
	if opts.Headless {
		args = append(args, "--headless=new", "--disable-gpu", "--disable-dev-shm-usage")
	}
	if opts.NoSandbox {
		args = append(args, "--no-sandbox")
	}
	if startURL != "" {
		args = append(args, startURL)
	}

	spawnFn := opts.Spawn
	if spawnFn == nil {
		spawnFn = func(program string, argv []string) error {
			cmd := exec.Command(program, argv...) //nolint:noctx,gosec // detached sink browser intentionally outlives CLI context; program resolved from allowlisted browser binaries
			cmd.Stdin = nil
			cmd.Stdout = nil
			cmd.Stderr = nil
			if sErr := cmd.Start(); sErr != nil {
				return sErr
			}
			// Release child process so browser outlives the CLI invocation.
			if cmd.Process != nil {
				if relErr := cmd.Process.Release(); relErr != nil {
					return relErr
				}
			}
			return nil
		}
	}
	if sErr := spawnFn(bin, args); sErr != nil {
		return Launched{}, fmt.Errorf("couldn't start %s (%s): %w", browser.DisplayName(), bin, sErr)
	}

	timeout := opts.ReadyTimeout
	if timeout <= 0 {
		timeout = defaultLaunchReadyTimeout
	}
	step := opts.PollStep
	if step <= 0 {
		step = defaultLaunchPollStep
	}
	deadline := time.Now().Add(timeout)
	for {
		if ver, vErr := cdpFn(ctx, port); vErr == nil {
			return Launched{
				Browser:        ver.Browser,
				Port:           port,
				AlreadyRunning: false,
				ProfileDir:     opts.ProfileDir,
			}, nil
		}
		if time.Now().After(deadline) {
			return Launched{}, fmt.Errorf("started %s, but DevTools didn't answer on 127.0.0.1:%d within %ds",
				browser.DisplayName(), port, int(timeout.Seconds()))
		}
		select {
		case <-ctx.Done():
			return Launched{}, ctx.Err()
		case <-time.After(step):
		}
	}
}
