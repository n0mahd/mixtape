//go:build unix

package cookies

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/crypto"
)

type stubCookieTransport struct {
	policy *PolicyAnswer
	err    error
}

func (s *stubCookieTransport) FetchPolicy(_ context.Context, _, _ string, _ *uint64) (*PolicyAnswer, bool, error) {
	return s.policy, false, s.err
}

func (s *stubCookieTransport) PostSync(_ context.Context, _, _ string, _ *crypto.SecretBytes) (*SyncAnswer, error) {
	return nil, errors.New("unused")
}

func TestRunDoctorCountsOnlyAndZeroLeak(t *testing.T) {
	home := t.TempDir()
	statePath := filepath.Join(home, "cookies-sink.json")
	sink := SinkState{
		AppliedGen: 4,
		Injected:   []InjectedCookie{{Key: CookieKey{Domain: "example.com", Name: "secret_session_id", Path: "/"}}},
	}
	if err := sink.Save(statePath); err != nil {
		t.Fatal(err)
	}

	b := BrowserFirefox
	rep := RunDoctor(context.Background(), DoctorInput{
		Home:      home,
		StatePath: statePath,
		OS:        OSLinux,
		Paired:    true,
		HubURL:    "https://hub.example.test",
		Token:     "tok",
		Local:     LocalConfig{Source: true, CDPPort: 9223},
		Transport: &stubCookieTransport{
			policy: &PolicyAnswer{Enabled: true, Role: RoleBoth, Browser: &b},
		},
		CDPVersion: func(_ context.Context, _ uint16) (Version, error) {
			return Version{Browser: "Chrome/136.0"}, nil
		},
	})

	if !rep.SourceConsent || rep.CDPPort != 9223 {
		t.Fatalf("unexpected consent/port: %+v", rep)
	}
	if !rep.Hub.Enabled || rep.Hub.Role != "both" || rep.Hub.Browser != "firefox" {
		t.Fatalf("unexpected hub status: %+v", rep.Hub)
	}
	if !rep.CDP.Reachable || rep.CDP.Browser != "Chrome/136.0" {
		t.Fatalf("unexpected CDP status: %+v", rep.CDP)
	}
	if rep.Injected.Count != 1 || rep.Injected.AppliedGen != 4 {
		t.Fatalf("unexpected injected summary: %+v", rep.Injected)
	}

	// Verify neither lines nor JSON ever expose any cookie name or domain from sink state.
	rawJSON, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	joined := string(rawJSON) + "\n" + strings.Join(rep.Lines, "\n")
	if strings.Contains(joined, "secret_session_id") {
		t.Fatalf("doctor report leaked cookie name: %s", joined)
	}
}

func TestLaunchURLValidationAndBrowserPicking(t *testing.T) {
	// URL validation rejects flags, javascript:, control chars, whitespace.
	for _, okURL := range []string{"https://example.com", "http://127.0.0.1:8080/path"} {
		if _, err := ValidateLaunchURL(okURL); err != nil {
			t.Fatalf("expected valid URL %q, got %v", okURL, err)
		}
	}
	for _, badURL := range []string{"--evil-flag", "javascript:alert(1)", "https://a.com\n--flag", "https://a.com /b", "file:///etc/passwd"} {
		if _, err := ValidateLaunchURL(badURL); err == nil {
			t.Fatalf("expected error for bad launch URL %q", badURL)
		}
	}

	// Non-Chromium browsers refused.
	home := t.TempDir()
	ff := BrowserFirefox
	if _, _, err := PickChromiumBrowser(home, OSLinux, &ff, nil); err == nil {
		t.Fatalf("expected error picking Firefox as sink browser")
	}
	sf := BrowserSafari
	if _, _, err := PickChromiumBrowser(home, OSMacOS, &sf, nil); err == nil {
		t.Fatalf("expected error picking Safari as sink browser")
	}

	// macOS bundle lookup in ~/Applications.
	macBin := filepath.Join(home, "Applications", "Chromium.app", "Contents", "MacOS", "Chromium")
	if err := os.MkdirAll(filepath.Dir(macBin), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(macBin, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(macBin, 0o700); err != nil { // #nosec G302 -- test executable
		t.Fatal(err)
	}
	found, ok := FindChromiumBinary(home, OSMacOS, BrowserChromium)
	if !ok || found != macBin {
		t.Fatalf("FindChromiumBinary macOS got (%q, %v), want (%q, true)", found, ok, macBin)
	}

	// Linux lookup in ~/.local/bin + LaunchSinkBrowser creates 0700 profile dir and polls CDP.
	linBin := filepath.Join(home, ".local", "bin", "chromium")
	t.Setenv("PATH", filepath.Dir(linBin))
	if err := os.MkdirAll(filepath.Dir(linBin), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(linBin, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(linBin, 0o700); err != nil { // #nosec G302 -- test executable
		t.Fatal(err)
	}
	profDir := SinkProfileDir(filepath.Join(home, "state"))
	var spawnedBin string
	var spawnedArgs []string
	calls := 0
	chr := BrowserChromium
	launched, err := LaunchSinkBrowser(context.Background(), LaunchOptions{
		Home:         home,
		ProfileDir:   profDir,
		Port:         9333,
		OS:           OSLinux,
		Preferred:    &chr,
		URL:          "https://example.org",
		ReadyTimeout: time.Second,
		PollStep:     5 * time.Millisecond,
		CDPVersion: func(_ context.Context, _ uint16) (Version, error) {
			calls++
			if calls == 1 {
				return Version{}, errors.New("not running yet")
			}
			return Version{Browser: "Chromium/136"}, nil
		},
		Spawn: func(bin string, args []string) error {
			spawnedBin = bin
			spawnedArgs = args
			return nil
		},
	})
	if err != nil {
		t.Fatalf("LaunchSinkBrowser: %v", err)
	}
	if launched.AlreadyRunning || launched.Browser != "Chromium/136" || launched.Port != 9333 {
		t.Fatalf("unexpected Launched result: %+v", launched)
	}
	if spawnedBin != linBin {
		t.Fatalf("spawned %q, want %q", spawnedBin, linBin)
	}
	argStr := strings.Join(spawnedArgs, " ")
	if !strings.Contains(argStr, "--remote-debugging-address=127.0.0.1") ||
		!strings.Contains(argStr, "--remote-debugging-port=9333") ||
		!strings.Contains(argStr, "--user-data-dir="+profDir) ||
		!strings.Contains(argStr, "https://example.org") {
		t.Fatalf("unexpected chromium launch args: %v", spawnedArgs)
	}
	info, err := os.Stat(profDir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("profile dir permissions = %o, want 0700 (err=%v)", info.Mode().Perm(), err)
	}

	// Already running short-circuits without spawning.
	launched2, err := LaunchSinkBrowser(context.Background(), LaunchOptions{
		Home:       home,
		ProfileDir: profDir,
		Port:       9333,
		OS:         OSLinux,
		CDPVersion: func(_ context.Context, _ uint16) (Version, error) {
			return Version{Browser: "Chromium/136"}, nil
		},
		Spawn: func(_ string, _ []string) error {
			t.Fatal("must not spawn when CDP already answers")
			return nil
		},
	})
	if err != nil || !launched2.AlreadyRunning {
		t.Fatalf("expected AlreadyRunning=true, got %+v err=%v", launched2, err)
	}
}

func TestLaunchArdiaAndHeadlessFlags(t *testing.T) {
	home := t.TempDir()

	// macOS Ardia app bundle discovery.
	macArdia := filepath.Join(home, "Applications", "Ardia.app", "Contents", "MacOS", "Ardia")
	if err := os.MkdirAll(filepath.Dir(macArdia), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(macArdia, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(macArdia, 0o700); err != nil { // #nosec G302 -- test executable
		t.Fatal(err)
	}
	foundMac, okMac := FindChromiumBinary(home, OSMacOS, BrowserArdia)
	if !okMac || foundMac != macArdia {
		t.Fatalf("FindChromiumBinary(OSMacOS, BrowserArdia) = (%q, %v), want (%q, true)", foundMac, okMac, macArdia)
	}

	// Verify default search order keeps Chrome, Chromium, Brave, Edge ahead of Ardia.
	wantOrder := []Browser{BrowserChrome, BrowserChromium, BrowserBrave, BrowserEdge, BrowserArdia}
	if len(chromiumSearchOrder) != len(wantOrder) {
		t.Fatalf("chromiumSearchOrder = %v, want %v", chromiumSearchOrder, wantOrder)
	}
	for i, w := range wantOrder {
		if chromiumSearchOrder[i] != w {
			t.Fatalf("chromiumSearchOrder[%d] = %v, want %v (full=%v)", i, chromiumSearchOrder[i], w, chromiumSearchOrder)
		}
	}

	// Linux Ardia discovery via ~/.local/bin/ardia.
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o750); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	ardiaBin := filepath.Join(binDir, "ardia")
	if err := os.WriteFile(ardiaBin, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ardiaBin, 0o700); err != nil { // #nosec G302 -- test executable
		t.Fatal(err)
	}
	foundLin, okLin := FindChromiumBinary(home, OSLinux, BrowserArdia)
	if !okLin || foundLin != ardiaBin {
		t.Fatalf("FindChromiumBinary(OSLinux, BrowserArdia) = (%q, %v), want (%q, true)", foundLin, okLin, ardiaBin)
	}

	// When Chrome is also installed, Chrome stays preferred by default unless --browser ardia or configured.
	chromeBin := filepath.Join(binDir, "google-chrome")
	if err := os.WriteFile(chromeBin, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(chromeBin, 0o700); err != nil { // #nosec G302 -- test executable
		t.Fatal(err)
	}
	bDefault, _, err := PickChromiumBrowser(home, OSLinux, nil, nil)
	if err != nil || bDefault != BrowserChrome {
		t.Fatalf("PickChromiumBrowser(default with Chrome+Ardia) = (%v, %v), want chrome", bDefault, err)
	}
	bConfigured, _, err := PickChromiumBrowser(home, OSLinux, nil, []string{"ardia"})
	if err != nil || bConfigured != BrowserArdia {
		t.Fatalf("PickChromiumBrowser(configured ardia) = (%v, %v), want ardia", bConfigured, err)
	}
	prefArdia := BrowserArdia
	bPref, pPref, err := PickChromiumBrowser(home, OSLinux, &prefArdia, nil)
	if err != nil || bPref != BrowserArdia || pPref != ardiaBin {
		t.Fatalf("PickChromiumBrowser(preferred ardia) = (%v, %q, %v), want ardia", bPref, pPref, err)
	}

	// Headless launch appends headless flags and NEVER appends --no-sandbox by default.
	profDir := SinkProfileDir(filepath.Join(home, "state"))
	var headlessArgs []string
	calls := 0
	_, err = LaunchSinkBrowser(context.Background(), LaunchOptions{
		Home:         home,
		ProfileDir:   profDir,
		Port:         9344,
		OS:           OSLinux,
		Preferred:    &prefArdia,
		Headless:     true,
		ReadyTimeout: time.Second,
		PollStep:     5 * time.Millisecond,
		CDPVersion: func(_ context.Context, _ uint16) (Version, error) {
			calls++
			if calls == 1 {
				return Version{}, errors.New("not ready")
			}
			return Version{Browser: "Ardia/1.0"}, nil
		},
		Spawn: func(_ string, args []string) error {
			headlessArgs = append([]string(nil), args...)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("LaunchSinkBrowser(Headless=true): %v", err)
	}
	joined := strings.Join(headlessArgs, " ")
	for _, want := range []string{"--headless=new", "--disable-gpu", "--disable-dev-shm-usage"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("headless launch missing %s: %v", want, headlessArgs)
		}
	}
	if strings.Contains(joined, "--no-sandbox") {
		t.Fatalf("headless launch must NOT include --no-sandbox by default: %v", headlessArgs)
	}

	// Explicit NoSandbox=true appends --no-sandbox.
	var noSandboxArgs []string
	calls = 0
	_, err = LaunchSinkBrowser(context.Background(), LaunchOptions{
		Home:         home,
		ProfileDir:   profDir,
		Port:         9345,
		OS:           OSLinux,
		Preferred:    &prefArdia,
		Headless:     true,
		NoSandbox:    true,
		ReadyTimeout: time.Second,
		PollStep:     5 * time.Millisecond,
		CDPVersion: func(_ context.Context, _ uint16) (Version, error) {
			calls++
			if calls == 1 {
				return Version{}, errors.New("not ready")
			}
			return Version{Browser: "Ardia/1.0"}, nil
		},
		Spawn: func(_ string, args []string) error {
			noSandboxArgs = append([]string(nil), args...)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("LaunchSinkBrowser(NoSandbox=true): %v", err)
	}
	if !strings.Contains(strings.Join(noSandboxArgs, " "), "--no-sandbox") {
		t.Fatalf("explicit NoSandbox=true missing --no-sandbox: %v", noSandboxArgs)
	}
}
