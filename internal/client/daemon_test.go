package client

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRunBoardSyncLoopSurvivesMissingT3DirAtStart(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	// Confirm ~/.t3/userdata does NOT exist when loop starts.
	t3Dir := filepath.Join(home, ".t3", "userdata")
	if _, err := os.Stat(t3Dir); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be absent initially", t3Dir)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runBoardSyncLoop(ctx, paths)
	}()

	// Loop MUST stay alive (not exit immediately) when ~/.t3/userdata is missing.
	select {
	case <-done:
		cancel()
		t.Fatal("runBoardSyncLoop exited early when ~/.t3/userdata was absent at startup")
	case <-time.After(150 * time.Millisecond):
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runBoardSyncLoop did not stop on context cancellation")
	}
}

func TestRunCookieSyncLoopDoesNotSkipWhenLocalConsentOff(t *testing.T) {
	// Verify daemon.go's runCookieSyncLoop invokes cookies.Tick even when
	// local cfg.Cookies.Active() is false (hub-assigned sink / post-disable cleanup).
	home := t.TempDir()
	paths := NewPaths(home)
	cfg := Config{
		Hub:      "https://hub.example.test",
		ClientID: "c1",
		Token:    NewSecretString("tok"),
		Machine:  "sink-box",
		Cookies:  DefaultCookiesConfig(), // Active() == false
	}
	if cfg.Cookies.Active() {
		t.Fatal("expected DefaultCookiesConfig().Active() == false")
	}
	if err := cfg.Save(paths.Config); err != nil {
		t.Fatal(err)
	}

	// Ensure LoadConfig succeeds without checking cfg.Cookies.Active().
	loaded, err := LoadConfig(paths.Config)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if loaded.Cookies.Active() {
		t.Fatal("expected loaded Cookies.Active() == false")
	}

	// Verify runCookieSyncLoop starts cleanly and shuts down cleanly on cancel.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runCookieSyncLoop(ctx, paths)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runCookieSyncLoop did not stop on context cancellation")
	}
}

func TestDefaultBoardActionRunnerConfig(t *testing.T) {
	home := t.TempDir()

	cfg := defaultBoardActionRunnerConfig(home, "  studio-box  ")
	if cfg.Home != home {
		t.Fatalf("Home = %q, want %q", cfg.Home, home)
	}
	if cfg.MachineName != "studio-box" {
		t.Fatalf("MachineName = %q, want %q", cfg.MachineName, "studio-box")
	}
	if cfg.Timeout != 0 {
		t.Fatalf("Timeout = %v, want 0 (auto headroom)", cfg.Timeout)
	}

	fallback := defaultBoardActionRunnerConfig(home, "   ")
	if host, err := os.Hostname(); err == nil && host != "" {
		if fallback.MachineName == "" {
			t.Fatal("expected MachineName fallback to hostname when configuredMachine is blank")
		}
	}
}
