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
