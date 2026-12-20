//go:build unix

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/desktop-go/internal/control"
	"github.com/n0mahd/mixtape/desktop-go/internal/ipc"
	"github.com/n0mahd/mixtape/desktop-go/internal/policy"
)

// TestDaemonTwoProcessControlSocketAndIPC verifies the real compiled CGO_ENABLED=0
// mixtape-desktop daemon end-to-end with an isolated temp runtime dir and a child process
// that receives its ephemeral 256-bit bearer token strictly via inherited fd 3.
func TestDaemonTwoProcessControlSocketAndIPC(t *testing.T) {
	if os.Getenv("MIXTAPE_TEST_CHILD_MODE") == "1" {
		runFakeUIChild(t)
		return
	}

	tmp, err := os.MkdirTemp("/tmp", "mt-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Logf("remove temp dir: %v", rmErr)
		}
	})
	ctx := context.Background()
	daemonBin := filepath.Join(tmp, "mixtape-desktop")
	build := exec.CommandContext(ctx, "go", "build", "-o", daemonBin, ".") // #nosec G204 -- test binary build
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, bErr := build.CombinedOutput(); bErr != nil {
		t.Fatalf("build mixtape-desktop failed: %v\n%s", bErr, out)
	}

	// Build a tiny wrapper script that invokes this test binary in child mode so the daemon
	// spawns a real child with fd 3 inherited.
	testSelf, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	reportPath := filepath.Join(tmp, "child-report.json")
	wrapper := filepath.Join(tmp, "fake-ui")
	script := fmt.Sprintf("#!/bin/sh\nexport MIXTAPE_TEST_CHILD_MODE=1\nexport MIXTAPE_TEST_REPORT=%q\nexec %q -test.run=^TestDaemonTwoProcessControlSocketAndIPC$\n", reportPath, testSelf)
	if wErr := os.WriteFile(wrapper, []byte(script), 0o700); wErr != nil { // #nosec G306 -- executable test wrapper
		t.Fatal(wErr)
	}

	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if _, wErr := w.Write([]byte("<html><body>Mixtape Hub Prototype</body></html>")); wErr != nil {
			_ = wErr
		}
	}))
	defer hubSrv.Close()
	hubOrigin := strings.Replace(hubSrv.URL, "127.0.0.1", "localhost", 1)

	sockPath := filepath.Join(tmp, "rt", "mixtape-desktop.sock")
	daemonCmd := exec.CommandContext(ctx, daemonBin, // #nosec G204 -- test daemon binary
		"--socket", sockPath,
		"--hub", hubOrigin,
		"--client-id", "a1b2c3d4e5f60708",
		"--ui-bin", wrapper,
		"--no-tray",
		"--start-hidden",
	)
	var daemonOut strings.Builder
	daemonCmd.Stdout = &daemonOut
	daemonCmd.Stderr = &daemonOut
	daemonCmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+filepath.Join(tmp, "rt"))
	if err := daemonCmd.Start(); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	defer func() {
		if sigErr := daemonCmd.Process.Signal(os.Interrupt); sigErr != nil {
			_ = sigErr
		}
		if waitErr := daemonCmd.Wait(); waitErr != nil {
			_ = waitErr
		}
		if t.Failed() {
			t.Logf("daemon output:\n%s", daemonOut.String())
		}
	}()

	// Wait for control socket to become ready.
	deadline := time.Now().Add(3 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(sockPath); err == nil {
			ready = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("control socket %s did not appear in time", sockPath)
	}

	// Single-instance check: spawning a second mixtape-desktop exits 0 and activates the first!
	second := exec.CommandContext(ctx, daemonBin, // #nosec G204 -- test daemon binary
		"--socket", sockPath,
		"--open-path", policy.ThisMachinePath,
		"--no-tray",
	)
	if out, err := second.CombinedOutput(); err != nil {
		t.Fatalf("second single-instance invocation failed: %v\n%s", err, out)
	}

	// Wait for the fake UI child to finish its IPC verification and write its report.
	deadline = time.Now().Add(5 * time.Second)
	var reportBytes []byte
	for time.Now().Before(deadline) {
		b, rErr := os.ReadFile(reportPath) // #nosec G304 -- test temp report file
		if rErr == nil && len(b) > 0 {
			reportBytes = b
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(reportBytes) == 0 {
		t.Fatal("timed out waiting for UI child IPC report")
	}

	var report struct {
		OK                bool   `json:"ok"`
		Error             string `json:"error"`
		StatusDaemonPID   int    `json:"statusDaemonPid"`
		UpdateState       string `json:"updateState"`
		ArtifactRefused   bool   `json:"artifactRefused"`
		ExternalRefused   bool   `json:"externalRefused"`
		WrongTokenRefused bool   `json:"wrongTokenRefused"`
		TokenInArgsOrEnv  bool   `json:"tokenInArgsOrEnv"`
	}
	if err := json.Unmarshal(reportBytes, &report); err != nil {
		t.Fatalf("parse child report: %v (%s)", err, reportBytes)
	}
	if !report.OK {
		t.Fatalf("child IPC verification failed: %s", report.Error)
	}
	if report.StatusDaemonPID != daemonCmd.Process.Pid {
		t.Errorf("daemonPid = %d, want %d", report.StatusDaemonPID, daemonCmd.Process.Pid)
	}
	if report.UpdateState != "idle" && report.UpdateState != "up_to_date" && report.UpdateState != "unsupported" {
		t.Errorf("updateState = %q, want idle/up_to_date/unsupported", report.UpdateState)
	}
	if !report.ArtifactRefused || !report.ExternalRefused || !report.WrongTokenRefused {
		t.Errorf("security checks failed: %+v", report)
	}
	if report.TokenInArgsOrEnv {
		t.Error("ephemeral bearer token leaked into argv or environment!")
	}

	// Verify control socket accepts pair command cleanly too.
	if !control.TryActivate(sockPath, control.Command{
		Kind: control.KindPair,
		Pair: policy.PairInput{Hub: "https://hub.example.ts.net:7443", Code: "K7QF-9XMR2D"},
	}) {
		t.Error("TryActivate(pair) returned false")
	}
}

func runFakeUIChild(t *testing.T) {
	t.Helper()
	reportPath := os.Getenv("MIXTAPE_TEST_REPORT")
	writeReport := func(v any) {
		b, mErr := json.Marshal(v)
		if mErr != nil {
			return
		}
		if wErr := os.WriteFile(reportPath, b, 0o600); wErr != nil { // #nosec G703 -- test-only report path from parent test
			_ = wErr
		}
	}

	cfg, err := ipc.ReadBootstrapFD(3)
	if err != nil {
		writeReport(map[string]any{"ok": false, "error": "ReadBootstrapFD: " + err.Error()})
		return
	}

	// Verify token is NOT present anywhere in os.Args or os.Environ().
	leaked := false
	for _, a := range os.Args {
		if strings.Contains(a, cfg.Token) {
			leaked = true
		}
	}
	for _, e := range os.Environ() {
		if strings.Contains(e, cfg.Token) {
			leaked = true
		}
	}

	client := ipc.NewClient(cfg)
	statusResp, err := client.Call("get_status", cfg.HubOrigin+policy.ThisMachinePath, nil)
	if err != nil || !statusResp.OK {
		writeReport(map[string]any{"ok": false, "error": fmt.Sprintf("get_status failed: %v", err)})
		return
	}
	var statusPayload struct {
		DaemonPID int `json:"daemonPid"`
	}
	if uErr := json.Unmarshal(statusResp.Result, &statusPayload); uErr != nil {
		writeReport(map[string]any{"ok": false, "error": "unmarshal status: " + uErr.Error()})
		return
	}

	updResp, err := client.Call("get_update_status", cfg.HubOrigin+"/", nil)
	if err != nil || !updResp.OK {
		writeReport(map[string]any{"ok": false, "error": fmt.Sprintf("get_update_status failed: %v", err)})
		return
	}
	var updPayload struct {
		State string `json:"state"`
	}
	if uErr := json.Unmarshal(updResp.Result, &updPayload); uErr != nil {
		writeReport(map[string]any{"ok": false, "error": "unmarshal update status: " + uErr.Error()})
		return
	}

	// Verify daemon refuses blocked artifact path, external origin, and wrong token.
	_, artErr := client.CallRaw("get_update_status", cfg.HubOrigin+"/a/foo", nil)
	_, dblEncErr := client.CallRaw("get_update_status", cfg.HubOrigin+"/%2561/foo", nil)
	_, extErr := client.CallRaw("get_update_status", "https://evil.example/", nil)

	badClient := ipc.NewClient(ipc.Bootstrap{
		IPCSocket: cfg.IPCSocket,
		Token:     strings.Repeat("f", 64),
		HubOrigin: cfg.HubOrigin,
	})
	_, tokErr := badClient.CallRaw("get_update_status", cfg.HubOrigin+"/", nil)

	writeReport(map[string]any{
		"ok":                true,
		"statusDaemonPid":   statusPayload.DaemonPID,
		"updateState":       updPayload.State,
		"artifactRefused":   artErr != nil && dblEncErr != nil,
		"externalRefused":   extErr != nil,
		"wrongTokenRefused": tokErr != nil,
		"tokenInArgsOrEnv":  leaked,
	})
}
