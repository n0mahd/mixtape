package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestArtifactsAsOwnerRequiresTerminalOnPairedMachine(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)

	cfg := Config{
		Hub:      "https://hub.example.test",
		ClientID: "c1",
		Token:    NewSecretString("machine-tok"),
		Machine:  "box-1",
	}
	if err := cfg.Save(paths.Config); err != nil {
		t.Fatal(err)
	}
	cli := CLIConfig{
		Hub:   "https://hub.example.test",
		Token: NewSecretString("owner-tok"),
	}
	if err := cli.Save(paths.CLI); err != nil {
		t.Fatal(err)
	}

	// Non-terminal stdin on paired machine MUST refuse --as-owner.
	if _, _, err := resolveArtifactsAuth(paths, true, false); err == nil || !strings.Contains(err.Error(), "--as-owner needs a terminal") {
		t.Fatalf("expected non-terminal --as-owner refusal, got %v", err)
	}

	// Piped / buffer stdin via runArtifactsCmd MUST also refuse --as-owner.
	var out, errOut bytes.Buffer
	if err := runArtifactsCmd(context.Background(), paths, []string{"list", "--as-owner"}, strings.NewReader(""), &out, &errOut); err == nil || !strings.Contains(err.Error(), "--as-owner needs a terminal") {
		t.Fatalf("expected runArtifactsCmd non-terminal --as-owner refusal, got %v", err)
	}

	// /dev/null is a char device on Unix, NOT a TTY — must be rejected by isTerminalReader.
	if devNull, openErr := os.Open(os.DevNull); openErr == nil {
		defer func() {
			if closeErr := devNull.Close(); closeErr != nil {
				t.Errorf("close %s: %v", os.DevNull, closeErr)
			}
		}()
		if isTerminalReader(devNull) {
			t.Fatal("isTerminalReader must return false for /dev/null")
		}
	}

	// Real terminal on paired machine allows --as-owner and selects CLI token.
	hub, tok, err := resolveArtifactsAuth(paths, true, true)
	if err != nil {
		t.Fatalf("resolveArtifactsAuth(paired, asOwner, tty): %v", err)
	}
	if hub != cli.Hub || tok.Expose() != "owner-tok" {
		t.Fatalf("expected CLI token on tty --as-owner, got hub=%q tok=%q", hub, tok.Expose())
	}

	// Without --as-owner, paired machine uses its own machine token.
	hub, tok, err = resolveArtifactsAuth(paths, false, false)
	if err != nil {
		t.Fatalf("resolveArtifactsAuth(paired, !asOwner): %v", err)
	}
	if hub != cfg.Hub || tok.Expose() != "machine-tok" {
		t.Fatalf("expected machine token without --as-owner, got hub=%q tok=%q", hub, tok.Expose())
	}

	// Unpaired workstation (no client.toml) uses CLI token even without a terminal.
	unpairedHome := t.TempDir()
	unpairedPaths := NewPaths(unpairedHome)
	if saveErr := cli.Save(unpairedPaths.CLI); saveErr != nil {
		t.Fatal(saveErr)
	}
	hub, tok, err = resolveArtifactsAuth(unpairedPaths, true, false)
	if err != nil {
		t.Fatalf("resolveArtifactsAuth(unpaired): %v", err)
	}
	if hub != cli.Hub || tok.Expose() != "owner-tok" {
		t.Fatalf("expected CLI token on unpaired workstation, got hub=%q tok=%q", hub, tok.Expose())
	}
}

func TestRunSyncCmdRunsOneShotCookieAndBoardSyncOnlyOnNonDryRun(t *testing.T) {
	var cookiePolicyHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/release":
			w.WriteHeader(http.StatusNoContent)
		case "/api/report":
			w.WriteHeader(http.StatusOK)
			if _, wErr := w.Write([]byte(`{"ok":true}`)); wErr != nil {
				t.Errorf("write report response: %v", wErr)
			}
		case "/api/cookies/policy":
			cookiePolicyHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"enabled": false,
				"role":    "off",
				"policy":  map[string]any{"version": 1, "mode": "allowlist", "rules": []any{}},
			}); encErr != nil {
				t.Errorf("encode policy: %v", encErr)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	paths := NewPaths(home)
	cfg := Config{
		Hub:      srv.URL,
		ClientID: "c1",
		Token:    NewSecretString("tok-sync"),
		Machine:  "box-1",
	}
	if err := cfg.Save(paths.Config); err != nil {
		t.Fatal(err)
	}
	if err := (State{}).Save(paths.State); err != nil {
		t.Fatal(err)
	}

	origHTTP := defaultHubHTTP
	defaultHubHTTP = NewHubHTTPClientWith(srv.Client())
	t.Cleanup(func() { defaultHubHTTP = origHTTP })

	// 1. --dry-run MUST NOT invoke one-shot cookie sync.
	var out, errOut bytes.Buffer
	code, err := runSyncCmd(context.Background(), paths, []string{"--dry-run"}, &out, &errOut)
	if err != nil || code != 0 {
		t.Fatalf("runSyncCmd(--dry-run): code=%d err=%v", code, err)
	}
	if got := cookiePolicyHits.Load(); got != 0 {
		t.Fatalf("dry-run must not call /api/cookies/policy, got %d hits", got)
	}

	// 2. Full run MUST invoke one-shot cookie sync (and board sync).
	out.Reset()
	errOut.Reset()
	code, err = runSyncCmd(context.Background(), paths, nil, &out, &errOut)
	if err != nil || code != 0 {
		t.Fatalf("runSyncCmd(full): code=%d err=%v stderr=%s", code, err, errOut.String())
	}
	if got := cookiePolicyHits.Load(); got != 1 {
		t.Fatalf("expected 1 one-shot /api/cookies/policy hit after full run, got %d", got)
	}
}
