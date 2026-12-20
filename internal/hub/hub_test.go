package hub_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/hub"
)

func TestConfigParseAndValidation(t *testing.T) {
	// Tailscale backwards compatibility.
	tsCfg, err := hub.ParseConfigTOML([]byte(`
allowed_logins = ["owner@github"]
knowledge = "~/Knowledge"
public_url = "https://hub.example.ts.net:7443"
`))
	if err != nil {
		t.Fatalf("ParseConfigTOML tailscale: %v", err)
	}
	plan, err := hub.ValidateConfig(tsCfg)
	if err != nil || plan.Mode != hub.AuthModeTailscale {
		t.Fatalf("ValidateConfig tailscale: plan=%+v err=%v", plan, err)
	}

	// Passkey mode defaults to 127.0.0.1:7443.
	pkCfg, err := hub.ParseConfigTOML([]byte(`
auth = "passkey"
knowledge = "~/Knowledge"
public_url = "https://hub.example.com"
`))
	if err != nil {
		t.Fatalf("ParseConfigTOML passkey: %v", err)
	}
	plan, err = hub.ValidateConfig(pkCfg)
	if err != nil || plan.Mode != hub.AuthModePasskey || plan.TCP == nil || plan.TCP.String() != hub.DefaultPasskeyBind {
		t.Fatalf("ValidateConfig passkey: plan=%+v err=%v", plan, err)
	}

	// Unknown field refused.
	if _, err := hub.ParseConfigTOML([]byte("unknown_key = \"x\"\nknowledge = \"~/Knowledge\"\n")); err == nil {
		t.Fatalf("expected unknown field error")
	}

	// Bare IP refused in public_url.
	if err := hub.ValidatePublicURL("https://192.168.1.10:7443"); err == nil {
		t.Fatalf("expected bare IP public_url refusal")
	}

	// Ephemeral quick tunnel refused.
	if err := hub.ValidatePublicURL("https://random-words.trycloudflare.com"); err == nil {
		t.Fatalf("expected ephemeral tunnel host refusal")
	}
}

func TestHubInitKeystoreAndServeLifecycle(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "hub.toml")
	knowPath := filepath.Join(tmp, "Knowledge")
	stateDir := filepath.Join(tmp, "state")

	// 1. mxtp hub init creates starter Knowledge repo, PQ keystore, and mode-0600 hub.toml.
	report, err := hub.RunInit(tmp, []string{
		"--local",
		"--bind", "127.0.0.1:0",
		"--config", cfgPath,
		"--knowledge", knowPath,
		"--state-dir", stateDir,
	})
	if err != nil {
		t.Fatalf("RunInit: %v", err)
	}
	if !report.KnowledgeCreated {
		t.Fatalf("expected KnowledgeCreated=true")
	}
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("stat hub.toml: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected hub.toml mode 0600, got %o", info.Mode().Perm())
	}

	// Refuses overwrite without --force.
	if _, overwriteErr := hub.RunInit(tmp, []string{
		"--local",
		"--config", cfgPath,
		"--knowledge", knowPath,
	}); overwriteErr == nil {
		t.Fatalf("expected error overwriting hub.toml without --force")
	}

	// 2. Keystore CLI: set, list, status, export/restore, remove.
	var out, errOut bytes.Buffer
	if ksErr := hub.RunKeystore(stateDir, []string{"set", "demo_api_key"}, strings.NewReader("super-secret-value\n"), &out, &errOut); ksErr != nil {
		t.Fatalf("keystore set: %v", ksErr)
	}
	out.Reset()
	if ksErr := hub.RunKeystore(stateDir, []string{"list"}, strings.NewReader(""), &out, &errOut); ksErr != nil {
		t.Fatalf("keystore list: %v", ksErr)
	}
	if strings.TrimSpace(out.String()) != "demo_api_key" {
		t.Fatalf("expected demo_api_key in list, got %q", out.String())
	}
	out.Reset()
	if ksErr := hub.RunKeystore(stateDir, []string{"status"}, strings.NewReader(""), &out, &errOut); ksErr != nil {
		t.Fatalf("keystore status: %v", ksErr)
	}
	if !strings.Contains(out.String(), "ML-KEM-768 + X25519") {
		t.Fatalf("expected post-quantum keystore status, got %q", out.String())
	}

	backupFile := filepath.Join(tmp, "backup.age")
	if ksErr := hub.RunKeystore(stateDir, []string{"export", backupFile}, strings.NewReader("backup-passphrase\n"), &out, &errOut); ksErr != nil {
		t.Fatalf("keystore export: %v", ksErr)
	}
	if ksErr := hub.RunKeystore(stateDir, []string{"remove", "demo_api_key"}, strings.NewReader(""), &out, &errOut); ksErr != nil {
		t.Fatalf("keystore remove: %v", ksErr)
	}
	if ksErr := hub.RunKeystore(stateDir, []string{"restore", backupFile}, strings.NewReader("backup-passphrase\n"), &out, &errOut); ksErr != nil {
		t.Fatalf("keystore restore: %v", ksErr)
	}

	// 3. Boot real loopback Go Hub server via hub.Serve, verify HTTP endpoints, and shut down cleanly.
	t.Setenv("MIXTAPE_DISABLE_UPDATE_CHECK", "1")
	cfg := hub.Config{
		Auth:      hub.AuthModePasskey,
		Bind:      "127.0.0.1:0",
		Knowledge: knowPath,
		PublicURL: "http://localhost:7443",
		StateDir:  stateDir,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrCh := make(chan string, 1)
	doneCh := make(chan error, 1)
	go func() {
		_, sErr := hub.Serve(ctx, cfg, hub.ServeOptions{
			Home:    tmp,
			Version: "0.1.4",
			Stdout:  io.Discard,
			Stderr:  io.Discard,
			OnListen: func(addr string) {
				addrCh <- addr
			},
		})
		doneCh <- sErr
	}()

	var listenAddr string
	select {
	case listenAddr = <-addrCh:
	case sErr := <-doneCh:
		t.Fatalf("hub.Serve exited early: %v", sErr)
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for hub.Serve to listen")
	}

	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	doGet := func(target string) (int, http.Header, []byte) {
		t.Helper()
		req, rErr := http.NewRequestWithContext(context.Background(), http.MethodGet, target, http.NoBody)
		if rErr != nil {
			t.Fatalf("NewRequest %s: %v", target, rErr)
		}
		resp, gErr := client.Do(req)
		if gErr != nil || resp == nil {
			t.Fatalf("GET %s: %v", target, gErr)
		}
		body, readErr := io.ReadAll(resp.Body)
		if cErr := resp.Body.Close(); cErr != nil {
			t.Fatalf("close body %s: %v", target, cErr)
		}
		if readErr != nil {
			t.Fatalf("read body %s: %v", target, readErr)
		}
		return resp.StatusCode, resp.Header.Clone(), body
	}

	status, hdr, _ := doGet("http://" + listenAddr + "/")
	if status != http.StatusSeeOther || !strings.HasPrefix(hdr.Get("Location"), "/signin") {
		t.Fatalf("GET /: expected 303 /signin, got %d loc=%q", status, hdr.Get("Location"))
	}

	status, _, raw := doGet("http://" + listenAddr + "/signin")
	if status != http.StatusOK || !strings.Contains(string(raw), "Mixtape") {
		t.Fatalf("GET /signin: status=%d", status)
	}

	status, _, _ = doGet("http://" + listenAddr + "/updates/status")
	if status != http.StatusUnauthorized {
		t.Fatalf("GET /updates/status: expected 401, got %d", status)
	}

	cancel()
	select {
	case sErr := <-doneCh:
		if sErr != nil {
			t.Fatalf("hub.Serve shutdown error: %v", sErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for graceful shutdown")
	}
}

func TestValidateExecBinaryRejectsUnsafePaths(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	// 1. Valid regular executable file passes.
	goodBin := filepath.Join(base, "mxtp-good")
	if wErr := os.WriteFile(goodBin, []byte("#!/bin/sh\nexit 0\n"), 0o700); wErr != nil { // #nosec G306 -- test executable script
		t.Fatalf("write goodBin: %v", wErr)
	}
	if err := hub.ValidateExecBinary(goodBin); err != nil {
		t.Fatalf("ValidateExecBinary(goodBin) = %v, want nil", err)
	}

	// 2. Relative path rejected.
	if err := hub.ValidateExecBinary("relative/mxtp"); err == nil {
		t.Fatalf("expected error for relative path")
	}

	// 3. Symlink to valid executable rejected.
	symBin := filepath.Join(base, "mxtp-link")
	if sErr := os.Symlink(goodBin, symBin); sErr != nil {
		t.Fatalf("Symlink: %v", sErr)
	}
	if err := hub.ValidateExecBinary(symBin); err == nil {
		t.Fatalf("expected error for symlink path")
	}

	// 4. Directory rejected.
	subDir := filepath.Join(base, "subdir")
	if mkErr := os.Mkdir(subDir, 0o750); mkErr != nil {
		t.Fatalf("Mkdir: %v", mkErr)
	}
	if err := hub.ValidateExecBinary(subDir); err == nil {
		t.Fatalf("expected error for directory path")
	}

	// 5. Non-executable regular file rejected.
	nonExec := filepath.Join(base, "mxtp-noexec")
	if wErr := os.WriteFile(nonExec, []byte("not executable"), 0o600); wErr != nil {
		t.Fatalf("write nonExec: %v", wErr)
	}
	if err := hub.ValidateExecBinary(nonExec); err == nil {
		t.Fatalf("expected error for non-executable file")
	}
}
