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

	"github.com/n0mahd/mixtape/desktop/internal/control"
	"github.com/n0mahd/mixtape/desktop/internal/ipc"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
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
	if startErr := daemonCmd.Start(); startErr != nil {
		t.Fatalf("start daemon: %v", startErr)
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

// TestDaemonLocalFirstOfflineSingleWindowAndSecurity verifies the compiled CGO_ENABLED=0
// daemon end-to-end with an unreachable/offline Hub:
//   - Offline startup populates Bootstrap.Home + Bootstrap.InitialLocalPath without touching Hub.
//   - Local <-> Hub route switching via control socket reuses the exact same UI child PID
//     (zero StopUI teardown, zero respawn).
//   - sync_now from LocalOrigin/_desktop/this-machine emits ipc.EventLocalSynced to the child.
//   - Daemon enforces VerifyMethodOriginWithLocal strictly for LocalOrigin and ArtifactOrigin.
func TestDaemonLocalFirstOfflineSingleWindowAndSecurity(t *testing.T) {
	if os.Getenv("MIXTAPE_TEST_LOCAL_CHILD") == "1" {
		runFakeLocalFirstUIChild(t)
		return
	}

	tmp, err := os.MkdirTemp("/tmp", "mt-lf-*")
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

	// Create a closed/unreachable Hub address so any Hub network attempt would immediately fail.
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	offlineHubOrigin := strings.Replace(closedSrv.URL, "127.0.0.1", "localhost", 1)
	closedSrv.Close()

	// Write realistic paired client.toml pointing to the offline Hub.
	cfgDir := filepath.Join(tmp, ".config", "mixtape")
	if mkErr := os.MkdirAll(cfgDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	clientTOML := fmt.Sprintf("hub = %q\nclient_id = \"a1b2c3d4e5f60708\"\nmachine = \"offline-box\"\ntoken = \"unused-test-token\"\n", offlineHubOrigin)
	if wErr := os.WriteFile(filepath.Join(cfgDir, "client.toml"), []byte(clientTOML), 0o600); wErr != nil {
		t.Fatal(wErr)
	}

	testSelf, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	readyPath := filepath.Join(tmp, "child-ready")
	reportPath := filepath.Join(tmp, "child-report.json")
	spawnLogPath := filepath.Join(tmp, "spawn-pids.log")
	wrapper := filepath.Join(tmp, "fake-local-ui")
	script := fmt.Sprintf(
		"#!/bin/sh\necho $$ >> %q\nexport MIXTAPE_TEST_LOCAL_CHILD=1\nexport MIXTAPE_TEST_READY=%q\nexport MIXTAPE_TEST_REPORT=%q\nexec %q -test.run=^TestDaemonLocalFirstOfflineSingleWindowAndSecurity$\n",
		spawnLogPath, readyPath, reportPath, testSelf,
	)
	if wErr := os.WriteFile(wrapper, []byte(script), 0o700); wErr != nil { // #nosec G306 -- executable test wrapper
		t.Fatal(wErr)
	}

	rtDir := filepath.Join(tmp, "rt")
	sockPath := filepath.Join(rtDir, "mixtape-desktop.sock")
	daemonCmd := exec.CommandContext(ctx, daemonBin, // #nosec G204 -- test daemon binary
		"--socket", sockPath,
		"--ui-bin", wrapper,
		"--no-tray",
		"--start-hidden",
	)
	var daemonOut strings.Builder
	daemonCmd.Stdout = &daemonOut
	daemonCmd.Stderr = &daemonOut
	daemonCmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + tmp,
		"XDG_RUNTIME_DIR=" + rtDir,
	}
	if startErr := daemonCmd.Start(); startErr != nil {
		t.Fatalf("start daemon: %v", startErr)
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

	// Wait for control socket.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Lstat(sockPath); statErr == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 1. Open "/" with Hub completely stopped/offline.
	if !control.TryActivate(sockPath, control.Command{Kind: control.KindOpen, Path: "/"}) {
		t.Fatal("TryActivate(/) failed")
	}

	// Wait for the child to register LocalOrigin and attach Subscribe.
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Stat(readyPath); statErr == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, statErr := os.Stat(readyPath); statErr != nil {
		t.Fatal("child never became ready")
	}

	// 2. Switch across Hub-only and local-first routes in the SAME single window!
	for _, p := range []string{"/board", policy.ThisMachinePath, "/settings", "/mcp"} {
		if !control.TryActivate(sockPath, control.Command{Kind: control.KindOpen, Path: p}) {
			t.Fatalf("TryActivate(%s) failed", p)
		}
		time.Sleep(40 * time.Millisecond)
	}

	// Wait for child to finish verifying events, sync_now -> EventLocalSynced, and security checks.
	deadline = time.Now().Add(6 * time.Second)
	var reportBytes []byte
	for time.Now().Before(deadline) {
		b, rErr := os.ReadFile(reportPath) // #nosec G304 -- test report file
		if rErr == nil && len(b) > 0 {
			reportBytes = b
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(reportBytes) == 0 {
		t.Fatal("timed out waiting for local-first child report")
	}

	var rep struct {
		OK                      bool     `json:"ok"`
		Error                   string   `json:"error"`
		ChildPID                int      `json:"childPid"`
		BootstrapHome           string   `json:"bootstrapHome"`
		InitialLocalPath        string   `json:"initialLocalPath"`
		NavURLs                 []string `json:"navUrls"`
		GotLocalSynced          bool     `json:"gotLocalSynced"`
		LocalThisMachineOK      bool     `json:"localThisMachineOk"`
		LocalSkillsStatusDenied bool     `json:"localSkillsStatusDenied"`
		LocalPasskeyDenied      bool     `json:"localPasskeyDenied"`
		ArtifactAllDenied       bool     `json:"artifactAllDenied"`
	}
	if uErr := json.Unmarshal(reportBytes, &rep); uErr != nil {
		t.Fatalf("parse child report: %v (%s)", uErr, reportBytes)
	}
	if !rep.OK {
		t.Fatalf("local-first child failed: %s", rep.Error)
	}
	if rep.BootstrapHome != tmp {
		t.Errorf("Bootstrap.Home = %q, want %q", rep.BootstrapHome, tmp)
	}
	if rep.InitialLocalPath != "/" {
		t.Errorf("Bootstrap.InitialLocalPath = %q, want %q", rep.InitialLocalPath, "/")
	}
	if len(rep.NavURLs) != 4 {
		t.Errorf("expected 4 EventNavigate deliveries in same window, got %d: %v", len(rep.NavURLs), rep.NavURLs)
	}
	if !rep.GotLocalSynced {
		t.Error("expected EventLocalSynced after sync_now")
	}
	if !rep.LocalThisMachineOK || !rep.LocalSkillsStatusDenied || !rep.LocalPasskeyDenied || !rep.ArtifactAllDenied {
		t.Errorf("security boundary checks failed: %+v", rep)
	}

	// Confirm the daemon spawned the UI child EXACTLY ONCE (zero StopUI teardown across switches).
	spawnsRaw, err := os.ReadFile(spawnLogPath) // #nosec G304 -- test spawn log
	if err != nil {
		t.Fatalf("read spawn log: %v", err)
	}
	pids := strings.Fields(strings.TrimSpace(string(spawnsRaw)))
	if len(pids) != 1 {
		t.Fatalf("expected exactly 1 UI child spawn across Local<->Hub switches, got %d (%v)", len(pids), pids)
	}
}

func runFakeLocalFirstUIChild(t *testing.T) {
	t.Helper()
	readyPath := os.Getenv("MIXTAPE_TEST_READY")
	reportPath := os.Getenv("MIXTAPE_TEST_REPORT")
	writeReport := func(v any) {
		b, mErr := json.Marshal(v)
		if mErr != nil {
			return
		}
		if wErr := os.WriteFile(reportPath, b, 0o600); wErr != nil { // #nosec G703 -- test report file
			_ = wErr
		}
	}

	cfg, err := ipc.ReadBootstrapFD(3)
	if err != nil {
		writeReport(map[string]any{"ok": false, "error": "ReadBootstrapFD: " + err.Error()})
		return
	}

	client := ipc.NewClient(cfg)
	defer client.Close()

	const (
		localOrigin = "http://127.0.0.1:49301"
		localBase   = "/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		artOrigin   = "http://127.0.0.1:49302"
		artBase     = "/fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	)

	if regErr := client.RegisterLocalOrigin(ipc.LocalOriginRegistration{
		LocalOrigin:    localOrigin,
		LocalBase:      localBase,
		ArtifactOrigin: artOrigin,
		ArtifactBase:   artBase,
	}); regErr != nil {
		writeReport(map[string]any{"ok": false, "error": "RegisterLocalOrigin: " + regErr.Error()})
		return
	}

	evCh := make(chan ipc.ControlEvent, 32)
	subCtx, subCancel := context.WithCancel(context.Background())
	defer subCancel()
	go func() {
		if subErr := client.Subscribe(subCtx, func(ev ipc.ControlEvent) {
			evCh <- ev
		}); subErr != nil {
			_ = subErr
		}
	}()
	// Small pause for subscribe handshake before signalling ready.
	time.Sleep(50 * time.Millisecond)
	if wErr := os.WriteFile(readyPath, []byte("ready\n"), 0o600); wErr != nil { // #nosec G703 -- test ready file
		writeReport(map[string]any{"ok": false, "error": "write ready: " + wErr.Error()})
		return
	}

	// Collect the 4 EventNavigate switches delivered to this same PID.
	var navURLs []string
	deadline := time.After(4 * time.Second)
	for len(navURLs) < 4 {
		select {
		case ev := <-evCh:
			if ev.Kind == ipc.EventNavigate {
				navURLs = append(navURLs, ev.URL)
			}
		case <-deadline:
			writeReport(map[string]any{"ok": false, "error": fmt.Sprintf("only received %d/4 EventNavigate: %v", len(navURLs), navURLs)})
			return
		}
	}

	// Security parity checks against the live CGO_ENABLED=0 daemon.
	stResp, stErr := client.Call("get_status", localOrigin+localBase+policy.ThisMachinePath, nil)
	localThisMachineOK := stErr == nil && stResp.OK

	_, skillsStErr := client.CallRaw("get_status", localOrigin+localBase+"/skills", nil)
	_, localPkErr := client.CallRaw("passkey_status", localOrigin+localBase+"/settings", nil)

	_, artStatusErr := client.CallRaw("get_status", artOrigin+artBase+"/a/demo/v/1/", nil)
	_, artUpdErr := client.CallRaw("get_update_status", artOrigin+artBase+"/a/demo/v/1/", nil)
	_, artPkErr := client.CallRaw("passkey_status", artOrigin+artBase+"/a/demo/v/1/", nil)

	// Trigger sync_now from LocalOrigin/_desktop/this-machine and verify EventLocalSynced arrives!
	if _, syncErr := client.Call("sync_now", localOrigin+localBase+policy.ThisMachinePath, nil); syncErr != nil {
		writeReport(map[string]any{"ok": false, "error": "sync_now: " + syncErr.Error()})
		return
	}

	gotLocalSynced := false
	syncDeadline := time.After(3 * time.Second)
syncWait:
	for !gotLocalSynced {
		select {
		case ev := <-evCh:
			if ev.Kind == ipc.EventLocalSynced {
				gotLocalSynced = true
			}
		case <-syncDeadline:
			break syncWait
		}
	}

	writeReport(map[string]any{
		"ok":                      true,
		"childPid":                os.Getpid(),
		"bootstrapHome":           cfg.Home,
		"initialLocalPath":        cfg.InitialLocalPath,
		"navUrls":                 navURLs,
		"gotLocalSynced":          gotLocalSynced,
		"localThisMachineOk":      localThisMachineOK,
		"localSkillsStatusDenied": skillsStErr != nil,
		"localPasskeyDenied":      localPkErr != nil,
		"artifactAllDenied":       artStatusErr != nil && artUpdErr != nil && artPkErr != nil,
	})
}

func TestParseStartupPairArgCaseInsensitive(t *testing.T) {
	cases := []string{
		"mixtape://pair?hub=https%3A%2F%2Fhub.example.ts.net%3A7443&code=k7qf-9xmr2d",
		"MIXTAPE://pair?hub=https%3A%2F%2Fhub.example.ts.net%3A7443&code=k7qf-9xmr2d",
		"MixTape://PAIR?hub=https%3A%2F%2Fhub.example.ts.net%3A7443&code=k7qf-9xmr2d",
	}
	for _, raw := range cases {
		got, found, err := parseStartupPairArg([]string{"--ignored", raw})
		if err != nil {
			t.Fatalf("parseStartupPairArg(%q) error = %v", raw, err)
		}
		if !found || got.Hub != "https://hub.example.ts.net:7443" || got.Code != "K7QF-9XMR2D" {
			t.Fatalf("parseStartupPairArg(%q) = (%+v, %t)", raw, got, found)
		}
	}

	if got, found, err := parseStartupPairArg([]string{"unrelated", "https://example.com"}); err != nil || found {
		t.Fatalf("unrelated args = (%+v, %t, %v), want (_, false, nil)", got, found, err)
	}
	if _, _, err := parseStartupPairArg([]string{"MIXTAPE://invalid"}); err == nil {
		t.Fatal("expected error for malformed uppercase MIXTAPE:// URI")
	}
}
