//go:build unix

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/control"
	"github.com/n0mahd/mixtape/desktop/internal/ipc"
	"github.com/n0mahd/mixtape/desktop/internal/passkey"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
	"github.com/n0mahd/mixtape/desktop/internal/tray"
	"github.com/n0mahd/mixtape/desktop/internal/updater"
	mxcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/harness"
)

type fakeTray struct {
	mu      sync.Mutex
	updates []tray.MenuState
}

func (f *fakeTray) Active() bool { return true }
func (f *fakeTray) Close() error { return nil }
func (f *fakeTray) Update(st tray.MenuState) {
	f.mu.Lock()
	f.updates = append(f.updates, st)
	f.mu.Unlock()
}
func (f *fakeTray) snapshot() []tray.MenuState {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]tray.MenuState, len(f.updates))
	copy(out, f.updates)
	return out
}

func TestPathGatedIPCEnforcementAcrossAllModes(t *testing.T) {
	const hubOrigin = "https://hub.example.ts.net:7443"
	const mainOrigin = "http://127.0.0.1:49152"

	thisMachine12 := []string{
		"get_status",
		"sync_now",
		"cli_status",
		"set_cookie_consent",
		"sync_cookies_now",
		"launch_cookie_browser",
		"set_t3_overlay",
		"set_herdr_overlay",
		"set_board_remote_actions",
		"apply_app_theme",
		"remove_app_theme",
		"connect_local_hub",
	}
	updater4 := []string{
		"get_update_status",
		"check_for_updates",
		"install_app_update",
		"restart_to_update",
	}
	passkey3 := []string{
		"passkey_status",
		"passkey_create",
		"passkey_get",
	}
	mainOnly8 := []string{
		"take_pending_pair",
		"parse_pair_input",
		"pair_machine",
		"open_hub",
		"open_hub_path",
		"hub_setup_checks",
		"open_hub_first_run",
		"setup_local_hub",
	}
	prompt3 := []string{
		"passkey_prompt_info",
		"passkey_prompt_submit",
		"passkey_prompt_cancel",
	}

	// 1. /_desktop/this-machine allows all 12 + install_linux_passkey_helper (13 total).
	for _, m := range append(append([]string(nil), thisMachine12...), "install_linux_passkey_helper") {
		if err := policy.VerifyMethodOriginForMode(policy.ModeHub, m, hubOrigin+policy.ThisMachinePath, hubOrigin, ""); err != nil {
			t.Errorf("ModeHub %s on /_desktop/this-machine failed: %v", m, err)
		}
		// Must be rejected on /skills and on untrusted artifact paths!
		if err := policy.VerifyMethodOriginForMode(policy.ModeHub, m, hubOrigin+"/skills", hubOrigin, ""); err == nil {
			t.Errorf("ModeHub %s on /skills should be rejected", m)
		}
		for _, badPath := range []string{"/a/demo", "/%2561/demo", "/s/share", "/board/preview/m1/a.png"} {
			if err := policy.VerifyMethodOriginForMode(policy.ModeHub, m, hubOrigin+badPath, hubOrigin, ""); err == nil {
				t.Errorf("ModeHub %s on %s MUST be rejected", m, badPath)
			}
		}
	}

	// 2. /settings allows install_linux_passkey_helper and rejects the other 12 this-machine IPCs.
	if err := policy.VerifyMethodOriginForMode(policy.ModeHub, "install_linux_passkey_helper", hubOrigin+"/settings", hubOrigin, ""); err != nil {
		t.Errorf("install_linux_passkey_helper on /settings failed: %v", err)
	}
	for _, m := range thisMachine12 {
		if err := policy.VerifyMethodOriginForMode(policy.ModeHub, m, hubOrigin+"/settings", hubOrigin, ""); err == nil {
			t.Errorf("ModeHub %s on /settings should be rejected", m)
		}
	}

	// 3. 4 updater + 3 passkey IPCs allowed on non-artifact hub pages, rejected on /a, /s, /board/preview, and foreign origins.
	for _, m := range append(append([]string(nil), updater4...), passkey3...) {
		if err := policy.VerifyMethodOriginForMode(policy.ModeHub, m, hubOrigin+"/skills", hubOrigin, ""); err != nil {
			t.Errorf("ModeHub %s on /skills failed: %v", m, err)
		}
		for _, badURL := range []string{hubOrigin + "/a/x", hubOrigin + "/s/y", hubOrigin + "/board/preview/z", "https://evil.example/skills"} {
			if err := policy.VerifyMethodOriginForMode(policy.ModeHub, m, badURL, hubOrigin, ""); err == nil {
				t.Errorf("ModeHub %s on %s MUST be rejected", m, badURL)
			}
		}
	}

	// 4. ModeHub NEVER allows the 8 main-only or 3 prompt IPCs.
	for _, m := range append(append([]string(nil), mainOnly8...), prompt3...) {
		if err := policy.VerifyMethodOriginForMode(policy.ModeHub, m, hubOrigin+policy.ThisMachinePath, hubOrigin, ""); err == nil {
			t.Errorf("ModeHub MUST reject %s", m)
		}
	}

	// 5. ModeMain allows 8 main-only + 13 this-machine + 4 updater on mainOrigin, and REJECTS passkey3 + prompt3 + wrong origin.
	allowedMain := make([]string, 0, 25)
	allowedMain = append(allowedMain, mainOnly8...)
	allowedMain = append(allowedMain, thisMachine12...)
	allowedMain = append(allowedMain, "install_linux_passkey_helper")
	allowedMain = append(allowedMain, updater4...)
	for _, m := range allowedMain {
		if err := policy.VerifyMethodOriginForMode(policy.ModeMain, m, mainOrigin+"/index.html", "", mainOrigin); err != nil {
			t.Errorf("ModeMain %s failed: %v", m, err)
		}
		if err := policy.VerifyMethodOriginForMode(policy.ModeMain, m, hubOrigin+"/index.html", hubOrigin, mainOrigin); err == nil {
			t.Errorf("ModeMain %s on wrong origin MUST be rejected", m)
		}
	}
	for _, m := range append(append([]string(nil), passkey3...), prompt3...) {
		if err := policy.VerifyMethodOriginForMode(policy.ModeMain, m, mainOrigin+"/index.html", "", mainOrigin); err == nil {
			t.Errorf("ModeMain MUST reject %s", m)
		}
	}

	// 6. ModePasskeyPrompt allows ONLY the 3 prompt IPCs on mainOrigin.
	for _, m := range prompt3 {
		if err := policy.VerifyMethodOriginForMode(policy.ModePasskeyPrompt, m, mainOrigin+"/passkey-prompt.html", "", mainOrigin); err != nil {
			t.Errorf("ModePasskeyPrompt %s failed: %v", m, err)
		}
	}
	for _, m := range append(append([]string(nil), thisMachine12...), mainOnly8...) {
		if err := policy.VerifyMethodOriginForMode(policy.ModePasskeyPrompt, m, mainOrigin+"/passkey-prompt.html", "", mainOrigin); err == nil {
			t.Errorf("ModePasskeyPrompt MUST reject %s", m)
		}
	}
}

func TestDaemonLiveNavigateFocusChannelAndNineItemTray(t *testing.T) {
	tmp, err := os.MkdirTemp("/tmp", "mt-app-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Logf("cleanup %s: %v", tmp, rmErr)
		}
	})

	ipcDir := filepath.Join(tmp, "ipc")
	if mkErr := os.MkdirAll(ipcDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	vault, err := passkey.OpenVaultOnly(filepath.Join(tmp, "passkeys.json"), mxcrypto.DesktopTestingKDF)
	if err != nil {
		t.Fatal(err)
	}

	const hubOrigin = "https://hub.example.ts.net:7443"
	d := NewDaemon(Config{
		Home:              tmp,
		HubOriginOverride: hubOrigin,
		ClientIDOverride:  "a1b2c3d4e5f60708",
		IPCDir:            ipcDir,
		PasskeyStore:      vault,
	})
	defer d.Shutdown()

	// 9-item tray state updates and deduplication.
	ft := &fakeTray{}
	d.SetTray(ft)
	ups := ft.snapshot()
	if len(ups) != 1 {
		t.Fatalf("expected 1 initial tray update, got %d", len(ups))
	}
	st0 := ups[0]
	if !st0.HomeEnabled || !st0.ReloadEnabled || !st0.HubBrowserEnabled || !st0.SyncEnabled {
		t.Fatalf("paired tray state should enable hub/sync items: %+v", st0)
	}
	if st0.SyncLabel != "Sync now" || st0.UpdatesLabel != "Check for updates…" {
		t.Fatalf("unexpected initial tray labels: %+v", st0)
	}
	// Deduplication: second RefreshTray with unchanged state produces no duplicate Update.
	d.RefreshTray()
	if len(ft.snapshot()) != 1 {
		t.Fatalf("expected deduplicated tray refresh, got %d updates", len(ft.snapshot()))
	}

	// Simulate syncing=true -> SyncLabel becomes "Syncing…" and SyncEnabled=false.
	d.syncing.Store(true)
	d.RefreshTray()
	ups = ft.snapshot()
	if len(ups) != 2 || ups[1].SyncLabel != "Syncing…" || ups[1].SyncEnabled {
		t.Fatalf("expected syncing tray state, got %+v", ups)
	}
	d.syncing.Store(false)

	// Verify TrayUpdateLabel across update states.
	ver := "0.2.5"
	if got := TrayUpdateLabel(updater.UpdateStatus{State: updater.StateAvailable, LatestVersion: &ver}); got != "Update available (v0.2.5)" {
		t.Fatalf("available label = %q", got)
	}
	if got := TrayUpdateLabel(updater.UpdateStatus{State: updater.StateReadyToRestart, LatestVersion: &ver}); got != "Restart to update (v0.2.5)" {
		t.Fatalf("ready label = %q", got)
	}
	if got := TrayUpdateLabel(updater.UpdateStatus{State: updater.StateDownloading}); got != "Downloading update…" {
		t.Fatalf("downloading label = %q", got)
	}

	// Live daemon -> open UI child navigate / focus / reload / eval_update channel!
	srv, token, err := ipc.NewServerWithConfig(ipc.ServerConfig{
		SocketDir: ipcDir,
		Mode:      policy.ModeHub,
		HubOrigin: hubOrigin,
		Handler:   d.HandleIPC,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := srv.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	client := ipc.NewClient(ipc.Bootstrap{
		IPCSocket:  srv.SocketPath(),
		Token:      token,
		WindowMode: policy.ModeHub,
		HubOrigin:  hubOrigin,
	})
	defer client.Close()

	evCh := make(chan ipc.ControlEvent, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		if subErr := client.Subscribe(ctx, func(ev ipc.ControlEvent) {
			evCh <- ev
		}); subErr != nil {
			_ = subErr
		}
	}()

	// Wait for subscriber to attach.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !srv.HasSubscriber() {
		time.Sleep(10 * time.Millisecond)
	}
	if !srv.HasSubscriber() {
		t.Fatal("UI subscriber failed to connect")
	}

	// Verify real RPC call over the same socket works alongside the open event stream.
	resp, err := client.Call("passkey_status", hubOrigin+"/settings", nil)
	if err != nil || !resp.OK {
		t.Fatalf("passkey_status failed: %v", err)
	}
	var pkStat passkey.Status
	if err := json.Unmarshal(resp.Result, &pkStat); err != nil {
		t.Fatal(err)
	}
	if !pkStat.Available || pkStat.HasCredential {
		t.Fatalf("unexpected passkey_status: %+v", pkStat)
	}

	// Push navigate, focus, and reload events directly through the live channel!
	wantEvents := []ipc.ControlEvent{
		{Kind: ipc.EventNavigate, URL: hubOrigin + policy.ThisMachinePath},
		{Kind: ipc.EventFocus},
		{Kind: ipc.EventReload},
	}
	for _, want := range wantEvents {
		if !srv.SendEvent(want) {
			t.Fatalf("SendEvent(%+v) returned false", want)
		}
		select {
		case got := <-evCh:
			if got.Kind != want.Kind || got.URL != want.URL {
				t.Fatalf("got event %+v, want %+v", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for event %+v", want)
		}
	}
}

func TestSecretRedactionStartupPlanAndPostPairSettlement(t *testing.T) {
	// SecretToken & SecretString never leak via fmt or JSON/text marshaling.
	tok := SecretToken{raw: "SUPER-SECRET-TOKEN-999"}
	if strings.Contains(fmt.Sprint(tok), "SUPER-SECRET") || strings.Contains(fmt.Sprintf("%#v", tok), "SUPER-SECRET") {
		t.Fatal("SecretToken leaked via fmt")
	}
	if _, err := json.Marshal(tok); err == nil {
		t.Fatal("SecretToken must refuse MarshalJSON")
	}
	if _, err := tok.MarshalText(); err == nil {
		t.Fatal("SecretToken must refuse MarshalText")
	}

	var ss SecretString
	if err := json.Unmarshal([]byte(`"cf-tunnel-secret-xyz"`), &ss); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(ss), "cf-tunnel") || strings.Contains(fmt.Sprintf("%#v", ss), "cf-tunnel") {
		t.Fatal("SecretString leaked via fmt")
	}
	if _, err := json.Marshal(ss); err == nil {
		t.Fatal("SecretString must refuse MarshalJSON")
	}
	ss.Zero()
	if ss.Trimmed() != "" {
		t.Fatal("SecretString.Zero did not clear value")
	}

	// StartupPlan & ShouldResetHub.
	local := &LocalHubInfo{Origin: "http://localhost:7443"}
	if p := PlanStartupState("https://hub.example.ts.net:7443", "c1", local, true); p.Kind != PlanPaired {
		t.Fatalf("expected PlanPaired, got %+v", p)
	}
	if p := PlanStartupState("", "", local, true); p.Kind != PlanUnpairedLocalHubReadyToPair {
		t.Fatalf("expected PlanUnpairedLocalHubReadyToPair, got %+v", p)
	}
	if p := PlanStartupState("", "", local, false); p.Kind != PlanUnpairedLocalHubNeedsPasskey {
		t.Fatalf("expected PlanUnpairedLocalHubNeedsPasskey, got %+v", p)
	}
	if p := PlanStartupState("", "", nil, false); p.Kind != PlanUnpairedNoHub {
		t.Fatalf("expected PlanUnpairedNoHub, got %+v", p)
	}

	if ShouldResetHub("", "http://localhost:7443", "http://localhost:7443", "") {
		t.Fatal("must preserve local hub during first-run setup")
	}
	if !ShouldResetHub("", "https://old.example.ts.net:7443", "http://localhost:7443", "") {
		t.Fatal("must reset stale remote hub after unpair")
	}

	// Post-pair settlement waits for active passkey ceremony + delegation.json.
	polls := 0
	settled := WaitForPostPairSettlement(
		PostPairWaitConfig{
			Grace:            20 * time.Millisecond,
			PromptMax:        50 * time.Millisecond,
			PostCeremonyWait: 30 * time.Millisecond,
			GracePoll:        5 * time.Millisecond,
			PostPoll:         5 * time.Millisecond,
			Settle:           5 * time.Millisecond,
		},
		func() bool { return polls >= 4 },
		func() bool {
			polls++
			return polls <= 2
		},
		func(time.Duration) {},
	)
	if !settled {
		t.Fatal("expected post-pair settlement to succeed once ceremony and delegation finish")
	}

	// ParsePairCommand parity check.
	parsed, err := policy.ParsePairCommand("curl -fsSL https://hub.example.ts.net:7443/install | sh -s -- k7qf-9xmr2d")
	if err != nil || parsed.Hub != "https://hub.example.ts.net:7443" || parsed.Code != "K7QF-9XMR2D" {
		t.Fatalf("ParsePairCommand failed: %+v err=%v", parsed, err)
	}
	if _, err := policy.ParsePairCommand("curl -fsSL https://hub.example.ts.net/install | sh -s -- K7QF; id"); err == nil {
		t.Fatal("expected shell injection to be rejected")
	}
}

func TestDaemonStatusParallelCacheAndInvalidation(t *testing.T) {
	tmp := t.TempDir()
	d := NewDaemon(Config{Home: tmp})
	defer d.Shutdown()

	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	)
	d.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(delta time.Duration) {
		clockMu.Lock()
		now = now.Add(delta)
		clockMu.Unlock()
	}

	d.mxtpBinFn = func() string { return "/usr/local/bin/mxtp-fake" }
	d.statusCacheTTL = 2500 * time.Millisecond
	d.statusTimeout = 2 * time.Second

	var mxtpCalls, herdrCalls, svcCalls atomic.Int32
	probeDelay := 70 * time.Millisecond
	d.queryMxtpFn = func(ctx context.Context, _ string) (MachineStatus, bool) {
		mxtpCalls.Add(1)
		if _, ok := ctx.Deadline(); !ok {
			t.Errorf("QueryMxtpContext missing bounded deadline")
		}
		select {
		case <-time.After(probeDelay):
		case <-ctx.Done():
			return MachineStatus{}, false
		}
		u := uint64(42)
		hub := "https://hub.example.ts.net:7443"
		return MachineStatus{
			Paired:        true,
			HubURL:        &hub,
			AppliedUpdate: &u,
		}, true
	}
	d.queryHerdrFn = func(ctx context.Context, _ string) *HerdrOverlayStatus {
		herdrCalls.Add(1)
		select {
		case <-time.After(probeDelay):
		case <-ctx.Done():
			return nil
		}
		return &HerdrOverlayStatus{HerdrDetected: true, Enabled: true, Listening: true, Port: 47391}
	}
	d.checkServicesFn = func(ctx context.Context, _ string) Services {
		svcCalls.Add(1)
		select {
		case <-time.After(probeDelay):
		case <-ctx.Done():
			return Services{Manager: "systemd"}
		}
		return Services{Timer: ServiceActive, Wake: ServiceActive, Hub: ServiceMissing, Manager: "systemd"}
	}

	// 1. First call runs all 3 probes concurrently (should finish well under 3 * probeDelay).
	start := time.Now()
	st1 := d.Status()
	elapsed := time.Since(start)
	if !st1.Paired || st1.AppliedUpdate == nil || *st1.AppliedUpdate != 42 {
		t.Fatalf("unexpected status: %+v", st1)
	}
	if st1.HerdrOverlay == nil || !st1.HerdrOverlay.Enabled || st1.Services.Timer != ServiceActive {
		t.Fatalf("missing concurrent probe results: herdr=%+v svcs=%+v", st1.HerdrOverlay, st1.Services)
	}
	if elapsed >= 2*probeDelay+40*time.Millisecond {
		t.Errorf("expected parallel status probes (< %v), took %v", 2*probeDelay+40*time.Millisecond, elapsed)
	}
	if mxtpCalls.Load() != 1 || herdrCalls.Load() != 1 || svcCalls.Load() != 1 {
		t.Fatalf("expected 1 call each, got mxtp=%d herdr=%d svc=%d", mxtpCalls.Load(), herdrCalls.Load(), svcCalls.Load())
	}

	// 2. Second call within TTL hits cache without re-running probes.
	advance(1 * time.Second)
	st2 := d.Status()
	if !st2.Paired || mxtpCalls.Load() != 1 || herdrCalls.Load() != 1 || svcCalls.Load() != 1 {
		t.Fatalf("expected cache hit within TTL, got calls mxtp=%d herdr=%d svc=%d", mxtpCalls.Load(), herdrCalls.Load(), svcCalls.Load())
	}

	// 3. After TTL expires, probes run again.
	advance(2 * time.Second)
	_ = d.Status()
	if mxtpCalls.Load() != 2 || herdrCalls.Load() != 2 || svcCalls.Load() != 2 {
		t.Fatalf("expected cache miss after TTL expiry, got calls mxtp=%d herdr=%d svc=%d", mxtpCalls.Load(), herdrCalls.Load(), svcCalls.Load())
	}

	// 4. Mutating IPCs immediately invalidate cache (even within TTL).
	// Use missing mxtp binary so mutating IPCs return cleanly without spawning a real binary,
	// while still calling notifyChanged() -> invalidateStatusCache().
	d.mxtpBinFn = func() string { return "" }
	mutatingIPCs := []struct {
		method string
		params string
	}{
		{"sync_now", `{}`},
		{"set_cookie_consent", `{"role":"source","enabled":true}`},
		{"sync_cookies_now", `{}`},
		{"set_t3_overlay", `{"enabled":true}`},
		{"set_herdr_overlay", `{"enabled":true}`},
		{"set_board_remote_actions", `{"enabled":true}`},
		{"apply_app_theme", `{"appId":"t3","mode":"auto"}`},
		{"remove_app_theme", `{"appId":"t3"}`},
	}
	for _, tc := range mutatingIPCs {
		// Prime cache with fake binary.
		d.mxtpBinFn = func() string { return "/usr/local/bin/mxtp-fake" }
		_ = d.Status()
		before := mxtpCalls.Load()

		// Invoke mutating IPC (with empty bin so it runs fast & calls notifyChanged).
		d.mxtpBinFn = func() string { return "" }
		if _, err := d.HandleIPC(tc.method, "https://hub.example.ts.net:7443/_desktop/this-machine", json.RawMessage(tc.params)); err != nil {
			t.Fatalf("HandleIPC(%s) returned error: %v", tc.method, err)
		}

		// Next Status() within TTL MUST re-query probes.
		d.mxtpBinFn = func() string { return "/usr/local/bin/mxtp-fake" }
		_ = d.Status()
		if mxtpCalls.Load() != before+1 {
			t.Fatalf("HandleIPC(%s) did not invalidate Status() cache: calls before=%d after=%d", tc.method, before, mxtpCalls.Load())
		}
	}

	// 5. Concurrent Status() + invalidation under -race must be race-free.
	probeDelay = 2 * time.Millisecond
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				_ = d.Status()
				d.invalidateStatusCache()
			}
		}()
	}
	wg.Wait()
}

func TestDaemonLocalSyncedEventsAndOriginIPCEnforcement(t *testing.T) {
	tmp, err := os.MkdirTemp("/tmp", "mt-app-local-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Logf("cleanup %s: %v", tmp, rmErr)
		}
	})

	ipcDir := filepath.Join(tmp, "ipc")
	if mkErr := os.MkdirAll(ipcDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	vault, err := passkey.OpenVaultOnly(filepath.Join(tmp, "passkeys.json"), mxcrypto.DesktopTestingKDF)
	if err != nil {
		t.Fatal(err)
	}

	const hubOrigin = "https://hub.example.ts.net:7443"

	d := NewDaemon(Config{
		Home:              tmp,
		HubOriginOverride: hubOrigin,
		ClientIDOverride:  "a1b2c3d4e5f60708",
		IPCDir:            ipcDir,
		PasskeyStore:      vault,
	})
	defer d.Shutdown()
	d.mxtpBinFn = func() string { return "" }

	srv, token, err := ipc.NewServerWithConfig(ipc.ServerConfig{
		SocketDir: ipcDir,
		Mode:      policy.ModeHub,
		HubOrigin: hubOrigin,
		Handler:   d.HandleIPC,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := srv.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	// Attach activeIPC as a ModeHub child so Daemon emits EventLocalSynced to it.
	d.childMu.Lock()
	d.activeIPC = srv
	d.activeMode = policy.ModeHub
	d.activeOrigin = hubOrigin
	d.activeClientID = "a1b2c3d4e5f60708"
	d.childMu.Unlock()

	client := ipc.NewClient(ipc.Bootstrap{
		IPCSocket:  srv.SocketPath(),
		Token:      token,
		WindowMode: policy.ModeHub,
		HubOrigin:  hubOrigin,
	})
	defer client.Close()

	// Origin & path confinement parity on HubOrigin.
	if resp, err := client.CallRaw("passkey_status", hubOrigin+"/settings", nil); err != nil || !resp.OK {
		t.Fatalf("passkey_status on HubOrigin failed: %v", err)
	}
	if resp, err := client.CallRaw("get_status", hubOrigin+policy.ThisMachinePath, nil); err != nil || !resp.OK {
		t.Fatalf("get_status on HubOrigin/_desktop/this-machine failed: %v", err)
	}
	if _, err := client.CallRaw("get_status", hubOrigin+"/skills", nil); err == nil {
		t.Fatal("get_status on HubOrigin/skills MUST be denied")
	}
	if _, err := client.CallRaw("passkey_status", hubOrigin+"/a/demo/v/1/", nil); err == nil {
		t.Fatal("passkey_status on untrusted artifact path MUST be hard-denied")
	}

	// 2. Subscribe for daemon -> UI live events.
	evCh := make(chan ipc.ControlEvent, 16)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		if subErr := client.Subscribe(ctx, func(ev ipc.ControlEvent) {
			evCh <- ev
		}); subErr != nil {
			_ = subErr
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !srv.HasSubscriber() {
		time.Sleep(10 * time.Millisecond)
	}
	if !srv.HasSubscriber() {
		t.Fatal("subscriber failed to attach")
	}

	// 3. RunSync() emits EventLocalSynced upon completion.
	_ = d.RunSync()
	select {
	case ev := <-evCh:
		if ev.Kind != ipc.EventLocalSynced {
			t.Fatalf("RunSync emitted %q, want %q", ev.Kind, ipc.EventLocalSynced)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for EventLocalSynced from RunSync()")
	}

	// 4. RefreshTray() emits EventLocalSynced when applied_update changes (even with trayHandle == nil).
	statePath := filepath.Join(tmp, ".local", "state", "mixtape-client", "state.json")
	if mkErr := os.MkdirAll(filepath.Dir(statePath), 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	if wErr := os.WriteFile(statePath, []byte(`{"last_applied":7}`), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	// First observation after RunSync (which already saw nil -> now 7) emits EventLocalSynced.
	d.RefreshTray()
	select {
	case ev := <-evCh:
		if ev.Kind != ipc.EventLocalSynced {
			t.Fatalf("RefreshTray emitted %q, want %q", ev.Kind, ipc.EventLocalSynced)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for EventLocalSynced when applied_update changed nil -> 7")
	}

	// Unchanged applied_update=7 emits NO duplicate EventLocalSynced.
	d.RefreshTray()
	select {
	case ev := <-evCh:
		t.Fatalf("unexpected event on unchanged applied_update: %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}

	// Advancing applied_update 7 -> 8 emits EventLocalSynced.
	if wErr := os.WriteFile(statePath, []byte(`{"last_applied":8}`), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	d.RefreshTray()
	select {
	case ev := <-evCh:
		if ev.Kind != ipc.EventLocalSynced {
			t.Fatalf("RefreshTray emitted %q, want %q", ev.Kind, ipc.EventLocalSynced)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for EventLocalSynced when applied_update changed 7 -> 8")
	}

	// Clear activeIPC before Shutdown so Shutdown doesn't try to kill a nil cmd.
	d.childMu.Lock()
	d.activeIPC = nil
	d.childMu.Unlock()
}

func TestConfigureTailscaleServeNotes(t *testing.T) {
	// Zero port or missing tailscale binary produces no note and runs nothing.
	called := false
	noopRun := func(string, []string, time.Duration, []string) RunOutput {
		called = true
		return RunOutput{OK: true}
	}
	if note := configureTailscaleServe(0, 7443, func() string { return "/usr/bin/tailscale" }, noopRun); note != "" || called {
		t.Fatalf("tailscalePort=0: got note=%q called=%t, want empty & false", note, called)
	}
	if note := configureTailscaleServe(7443, 0, func() string { return "/usr/bin/tailscale" }, noopRun); note != "" || called {
		t.Fatalf("listenPort=0: got note=%q called=%t, want empty & false", note, called)
	}
	if note := configureTailscaleServe(7443, 7443, func() string { return "" }, noopRun); note != "" || called {
		t.Fatalf("missing tailscale: got note=%q called=%t, want empty & false", note, called)
	}

	// Success case runs `tailscale serve --bg --https=<port> http://127.0.0.1:<listenPort>`.
	var gotProg string
	var gotArgs []string
	okNote := configureTailscaleServe(7443, 7443, func() string { return "/usr/bin/tailscale" }, func(prog string, args []string, _ time.Duration, _ []string) RunOutput {
		gotProg = prog
		gotArgs = append([]string(nil), args...)
		return RunOutput{OK: true}
	})
	if gotProg != "/usr/bin/tailscale" || strings.Join(gotArgs, " ") != "serve --bg --https=7443 http://127.0.0.1:7443" {
		t.Fatalf("unexpected tailscale invocation: %q %v", gotProg, gotArgs)
	}
	if okNote != "Published the hub on Tailscale HTTPS port 7443." {
		t.Fatalf("unexpected ok note: %q", okNote)
	}

	// Failure case surfaces clean operator-permission remediation note.
	failNote := configureTailscaleServe(8443, 7443, func() string { return "/usr/bin/tailscale" }, func(string, []string, time.Duration, []string) RunOutput {
		return RunOutput{OK: false, Text: "operator permission denied"}
	})
	wantSub := "tailscale serve --bg --https=8443 http://127.0.0.1:7443"
	if !strings.Contains(failNote, "operator permission") || !strings.Contains(failNote, wantSub) {
		t.Fatalf("unexpected failure note: %q", failNote)
	}
}

func TestParseSimpleTOMLMultilineArraysAndSectionComments(t *testing.T) {
	clientTOML := `
hub = "https://hub.example.ts.net:7443"
machine = "dev-box"
token = "tok-secret"
adopt = [
  "~/adopted", # comment containing ] bracket
  "~/with[bracket]",
] # trailing comment
project_roots = [
  "~/Projects",
  "~/Work"
]
board_remote_actions = true

[artifacts] # mirror
mirror = true
max_mb = 2048

[[extra]] # array table comment
name = "ignored"
`
	cfg, err := parseClientTOML(clientTOML)
	if err != nil {
		t.Fatalf("parseClientTOML failed on valid multiline arrays + section comments: %v", err)
	}
	if cfg.Hub != "https://hub.example.ts.net:7443" || cfg.Machine != "dev-box" || !cfg.BoardRemoteActions {
		t.Fatalf("unexpected parsed client config: %+v", cfg)
	}

	// Also verify LocalHubInfoAt handles hub.toml with trailing section comments & multiline arrays.
	home := t.TempDir()
	hubCfg := filepath.Join(home, ".config", "mixtape", "hub.toml")
	if mkErr := os.MkdirAll(filepath.Dir(hubCfg), 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	hubTOML := `
public_url = "https://hub.example.ts.net:7443"
bind = "127.0.0.1:7443"
allowed_origins = [
  "https://hub.example.ts.net:7443",
]

[tailscale] # serve config
serve_uid = 0
`
	if wErr := os.WriteFile(hubCfg, []byte(hubTOML), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	info, ok := LocalHubInfoAt(home)
	if !ok || info.Origin != "https://hub.example.ts.net:7443" || info.ListenPort != 7443 {
		t.Fatalf("LocalHubInfoAt = (%+v, %t), want valid origin & port 7443", info, ok)
	}

	// Malformed headers and unterminated arrays must still fail closed.
	for _, bad := range []string{
		"[artifacts\nmirror = true\n",
		"[artifacts] garbage\nmirror = true\n",
		"[artifacts]]\nmirror = true\n",
		"[a] [b]\nmirror = true\n",
		"[\"unterminated]\nmirror = true\n",
		"['unterminated]\nmirror = true\n",
		"[[artifacts]\nmirror = true\n",
		"[[artifacts]]]\nmirror = true\n",
		"[[a] [b]]\nmirror = true\n",
		"[] # empty header\n",
		"[[]] # empty array table\n",
		"adopt = [\n  \"~/a\",\n",
		"adopt = [\"~/a\"] trailing\n",
		"hub = 'unterminated\n",
		"hub = 'ok' trailing\n",
	} {
		if _, pErr := parseSimpleTOMLTopLevel(bad); pErr == nil {
			t.Errorf("parseSimpleTOMLTopLevel(%q) succeeded, want error", bad)
		}
	}

	// Valid quoted & dotted section headers with optional comments must succeed.
	for _, good := range []string{
		"hub = \"https://hub.example.ts.net:7443\"\n[\"artifacts\"] # quoted\nmirror = true\n",
		"hub = \"https://hub.example.ts.net:7443\"\n['a]b'] # literal with bracket\nmirror = true\n",
		"hub = \"https://hub.example.ts.net:7443\"\n[servers.\"my.srv\"]\nurl = \"https://x\"\n",
		"hub = \"https://hub.example.ts.net:7443\"\n[[items.sub]] # comment\nname = \"ok\"\n",
	} {
		if _, pErr := parseSimpleTOMLTopLevel(good); pErr != nil {
			t.Errorf("parseSimpleTOMLTopLevel(%q) unexpected error: %v", good, pErr)
		}
	}
}

func TestMainWindowURLAppUpdatesFocus(t *testing.T) {
	base := "http://127.0.0.1:41234/index.html"
	if got := mainWindowURL(base, "app-updates"); got != base+"#app-updates" {
		t.Fatalf("mainWindowURL(app-updates) = %q, want %q", got, base+"#app-updates")
	}
	if got := mainWindowURL(base, "browser-signins"); got != base+"#browser-signins" {
		t.Fatalf("mainWindowURL(browser-signins) = %q, want %q", got, base+"#browser-signins")
	}
	if got := mainWindowURL(base, ""); got != base {
		t.Fatalf("mainWindowURL(\"\") = %q, want %q", got, base)
	}
}

func TestDetectAgentsParityWithHarnessLayouts(t *testing.T) {
	home := t.TempDir()
	// Create markers for Antigravity, Muse, Herdr, Claude Desktop, and Claude Code,
	// plus stale legacy paths (.gemini/antigravity, .muse) that must NOT match.
	for _, rel := range []string{
		".claude",
		".gemini/config",
		".config/muse",
		".config/herdr",
		harness.ClaudeDesktopDir,
	} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(rel)), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	found := DetectAgents(home)
	byID := make(map[string]DetectedAgent, len(found))
	for _, a := range found {
		byID[a.ID] = a
	}
	for _, want := range []struct {
		id     string
		marker string
		host   bool
	}{
		{"claude-code", ".claude", false},
		{"antigravity", ".gemini/config", false},
		{"muse", ".config/muse", false},
		{"herdr", ".config/herdr", true},
		{"claude-desktop", harness.ClaudeDesktopDir, true},
	} {
		got, ok := byID[want.id]
		if !ok {
			t.Errorf("DetectAgents missing %q; found=%+v", want.id, found)
			continue
		}
		if got.Marker != want.marker || got.Host != want.host {
			t.Errorf("DetectAgents[%q] = %+v, want marker=%q host=%t", want.id, got, want.marker, want.host)
		}
	}

	// Agents must sort before hosts.
	seenHost := false
	for _, a := range found {
		if a.Host {
			seenHost = true
		} else if seenHost {
			t.Fatalf("non-host agent %+v appeared after a host in %+v", a, found)
		}
	}

	// Legacy stale markers alone must not falsely detect Antigravity or Muse.
	staleHome := t.TempDir()
	for _, stale := range []string{".gemini/antigravity", ".muse"} {
		if err := os.MkdirAll(filepath.Join(staleHome, filepath.FromSlash(stale)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if staleFound := DetectAgents(staleHome); len(staleFound) != 0 {
		t.Fatalf("stale markers falsely detected agents: %+v", staleFound)
	}
}

func TestLinuxUIEnvDefaults(t *testing.T) {
	// 1. Empty base env receives malloc low-RAM and Wayland/GL vblank defaults (zero WebKit env vars).
	got := linuxUIEnvDefaults(nil)
	wantDefaults := map[string]string{
		"MALLOC_ARENA_MAX":    "2",
		"GLIBC_TUNABLES":      "glibc.malloc.trim_threshold=131072:glibc.malloc.mmap_threshold=131072",
		"vblank_mode":         "0",
		"__GL_SYNC_TO_VBLANK": "0",
	}
	if len(got) != len(wantDefaults) {
		t.Fatalf("linuxUIEnvDefaults(nil) len = %d, want %d: %v", len(got), len(wantDefaults), got)
	}
	gotMap := make(map[string]string, len(got))
	for _, entry := range got {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			t.Fatalf("malformed env entry %q", entry)
		}
		gotMap[k] = v
	}
	for k, wantV := range wantDefaults {
		if gotMap[k] != wantV {
			t.Errorf("default %s = %q, want %q", k, gotMap[k], wantV)
		}
	}

	// 2. Explicit user overrides are strictly preserved and never duplicated.
	base := []string{
		"PATH=/usr/bin",
		"MALLOC_ARENA_MAX=4",
		"GLIBC_TUNABLES=custom.tunable=1",
		"vblank_mode=1",
		"__GL_SYNC_TO_VBLANK=1",
	}
	baseSnap := append([]string(nil), base...)
	preserved := linuxUIEnvDefaults(base)
	if len(preserved) != len(base) {
		t.Fatalf("linuxUIEnvDefaults(all overridden) len = %d, want %d: %v", len(preserved), len(base), preserved)
	}
	for i := range base {
		if base[i] != baseSnap[i] {
			t.Fatalf("linuxUIEnvDefaults mutated caller slice at index %d", i)
		}
		if preserved[i] != baseSnap[i] {
			t.Errorf("override[%d] = %q, want %q", i, preserved[i], baseSnap[i])
		}
	}

	// 3. Partial override injects only the unset defaults.
	partial := linuxUIEnvDefaults([]string{"HOME=/tmp/test", "MALLOC_ARENA_MAX=4", "vblank_mode=2"})
	counts := make(map[string]int)
	vals := make(map[string]string)
	for _, entry := range partial {
		k, v, _ := strings.Cut(entry, "=")
		counts[k]++
		vals[k] = v
	}
	if counts["MALLOC_ARENA_MAX"] != 1 || vals["MALLOC_ARENA_MAX"] != "4" {
		t.Errorf("partial override MALLOC_ARENA_MAX count=%d val=%q, want count=1 val=4", counts["MALLOC_ARENA_MAX"], vals["MALLOC_ARENA_MAX"])
	}
	if counts["vblank_mode"] != 1 || vals["vblank_mode"] != "2" {
		t.Errorf("partial override vblank_mode count=%d val=%q, want count=1 val=2", counts["vblank_mode"], vals["vblank_mode"])
	}
	if counts["GLIBC_TUNABLES"] != 1 || vals["GLIBC_TUNABLES"] != wantDefaults["GLIBC_TUNABLES"] {
		t.Errorf("partial default GLIBC_TUNABLES count=%d val=%q", counts["GLIBC_TUNABLES"], vals["GLIBC_TUNABLES"])
	}
	if counts["__GL_SYNC_TO_VBLANK"] != 1 || vals["__GL_SYNC_TO_VBLANK"] != wantDefaults["__GL_SYNC_TO_VBLANK"] {
		t.Errorf("partial default __GL_SYNC_TO_VBLANK count=%d val=%q", counts["__GL_SYNC_TO_VBLANK"], vals["__GL_SYNC_TO_VBLANK"])
	}
}

func TestDaemonStartPollersIdleBackoffAndWake(t *testing.T) {
	t.Setenv("MIXTAPE_DISABLE_UPDATE_CHECK", "1")
	tmp := t.TempDir()
	d := NewDaemon(Config{Home: tmp})
	defer d.Shutdown()

	d.mxtpBinFn = func() string { return "/usr/local/bin/mxtp-fake" }
	d.trayActivePollInterval = 40 * time.Millisecond
	d.trayIdlePollInterval = 260 * time.Millisecond

	var (
		mu       sync.Mutex
		healthy  = true
		pollCnt  atomic.Int32
		pollTick = make(chan struct{}, 32)
	)
	d.queryMxtpFn = func(_ context.Context, _ string) (MachineStatus, bool) {
		pollCnt.Add(1)
		select {
		case pollTick <- struct{}{}:
		default:
		}
		mu.Lock()
		ok := healthy
		mu.Unlock()
		hub := "https://hub.example.ts.net:7443"
		upd := uint64(10)
		if ok {
			return MachineStatus{
				Paired:        true,
				HubURL:        &hub,
				AppliedUpdate: &upd,
			}, true
		}
		return MachineStatus{
			Paired:   true,
			HubURL:   &hub,
			Problems: []Problem{{Text: "hub unreachable", Fault: true}},
		}, true
	}

	// Prime healthy/idle state while window is closed -> backoff interval must be idle.
	d.RefreshTray()
	if got := d.nextTrayPollInterval(); got != d.trayIdlePollInterval {
		t.Fatalf("closed+healthy interval = %v, want idle %v", got, d.trayIdlePollInterval)
	}

	// Open UI window -> interval must switch to active (15s in prod).
	d.childMu.Lock()
	d.activeIPC = &ipc.Server{}
	d.childMu.Unlock()
	if got := d.nextTrayPollInterval(); got != d.trayActivePollInterval {
		t.Fatalf("open+healthy interval = %v, want active %v", got, d.trayActivePollInterval)
	}
	d.childMu.Lock()
	d.activeIPC = nil
	d.childMu.Unlock()

	// Unhealthy status while closed -> interval must stay active.
	mu.Lock()
	healthy = false
	mu.Unlock()
	d.RefreshTray()
	if got := d.nextTrayPollInterval(); got != d.trayActivePollInterval {
		t.Fatalf("closed+unhealthy interval = %v, want active %v", got, d.trayActivePollInterval)
	}

	// Syncing while closed + previously healthy -> interval must stay active.
	mu.Lock()
	healthy = true
	mu.Unlock()
	d.RefreshTray()
	d.syncing.Store(true)
	if got := d.nextTrayPollInterval(); got != d.trayActivePollInterval {
		t.Fatalf("closed+syncing interval = %v, want active %v", got, d.trayActivePollInterval)
	}
	d.syncing.Store(false)

	// Start real poller under long idle backoff and verify TriggerTrayRefresh wakes immediately.
	d.trayIdlePollInterval = 5 * time.Second
	d.RefreshTray()
	for len(pollTick) > 0 {
		<-pollTick
	}
	before := pollCnt.Load()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.StartPollers(ctx)

	// No spurious immediate poll during the 5s idle sleep.
	select {
	case <-pollTick:
		t.Fatal("unexpected tray poll during 5s idle backoff")
	case <-time.After(120 * time.Millisecond):
	}

	// TriggerTrayRefresh must wake the poller immediately without waiting 5s.
	t0 := time.Now()
	d.TriggerTrayRefresh()
	select {
	case <-pollTick:
		if elapsed := time.Since(t0); elapsed > 500*time.Millisecond {
			t.Fatalf("TriggerTrayRefresh took %v, want immediate wake", elapsed)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for TriggerTrayRefresh immediate wake")
	}
	if pollCnt.Load() <= before {
		t.Fatalf("poll count did not advance after TriggerTrayRefresh: before=%d after=%d", before, pollCnt.Load())
	}

	// While unhealthy (closed), active interval (40ms) runs multiple polls rapidly.
	mu.Lock()
	healthy = false
	mu.Unlock()
	d.RefreshTray()
	for len(pollTick) > 0 {
		<-pollTick
	}
	var activeTicks int
	deadline := time.After(220 * time.Millisecond)
	for activeTicks < 2 {
		select {
		case <-pollTick:
			activeTicks++
		case <-deadline:
			t.Fatalf("expected >= 2 fast active polls while unhealthy, got %d", activeTicks)
		}
	}
}

func TestDaemonTrayDedupAndSyntheticPromptOrigin(t *testing.T) {
	// Verify synthetic native passkey prompt origin satisfies ModePasskeyPrompt origin confinement.
	for _, m := range []string{"passkey_prompt_info", "passkey_prompt_submit", "passkey_prompt_cancel"} {
		if err := policy.VerifyMethodOriginForMode(
			policy.ModePasskeyPrompt,
			m,
			nativePasskeyPromptOrigin+"/passkey-prompt.html",
			"",
			nativePasskeyPromptOrigin,
		); err != nil {
			t.Fatalf("VerifyMethodOriginForMode(%s) on synthetic origin failed: %v", m, err)
		}
	}
	if err := policy.VerifyMethodOriginForMode(
		policy.ModePasskeyPrompt,
		"get_status",
		nativePasskeyPromptOrigin+"/passkey-prompt.html",
		"",
		nativePasskeyPromptOrigin,
	); err == nil {
		t.Fatal("ModePasskeyPrompt must reject non-prompt method get_status")
	}

	// Verify Daemon tray dedup catches ReloadEnabled and skips no-op updates.
	tmp := t.TempDir()
	d := NewDaemon(Config{Home: tmp})
	defer d.Shutdown()
	d.mxtpBinFn = func() string { return "" }

	ft := &fakeTray{}
	d.SetTray(ft)
	if got := len(ft.snapshot()); got != 1 {
		t.Fatalf("initial tray updates = %d, want 1", got)
	}
	d.RefreshTray()
	d.RefreshTray()
	if got := len(ft.snapshot()); got != 1 {
		t.Fatalf("duplicate RefreshTray produced %d updates, want 1", got)
	}
}

func envSliceToMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			out[k] = v
		}
	}
	return out
}

func TestDaemonDisplayEnvForwardingAndStaleOverride(t *testing.T) {
	d := NewDaemon(Config{Home: t.TempDir()})
	d.systemctlShowEnvFn = func(context.Context) (string, error) {
		return "", errors.New("systemctl disabled in test")
	}
	defer d.Shutdown()

	// 1. Headless daemon receives forwarded display_env (with malicious keys that must be stripped).
	d.mergeDisplayEnv(map[string]string{
		"WAYLAND_DISPLAY":  "wayland-1",
		"XDG_SESSION_TYPE": "wayland",
		"LD_PRELOAD":       "/tmp/evil.so",
		"PATH":             "/tmp/evil",
	})
	headlessEnv := []string{"HOME=/home/test", "PATH=/usr/bin"}
	got := envSliceToMap(d.linuxChildEnv(headlessEnv))
	if got["WAYLAND_DISPLAY"] != "wayland-1" {
		t.Fatalf("WAYLAND_DISPLAY = %q, want wayland-1", got["WAYLAND_DISPLAY"])
	}
	if got["XDG_SESSION_TYPE"] != "wayland" {
		t.Fatalf("XDG_SESSION_TYPE = %q, want wayland", got["XDG_SESSION_TYPE"])
	}
	if got["PATH"] != "/usr/bin" {
		t.Fatalf("PATH was overwritten: %q", got["PATH"])
	}
	if _, ok := got["LD_PRELOAD"]; ok {
		t.Fatalf("LD_PRELOAD leaked into child env")
	}

	// 2. Wayland compositor restart updates stale WAYLAND_DISPLAY=wayland-1 -> wayland-2.
	d.mergeDisplayEnv(map[string]string{
		"WAYLAND_DISPLAY":             "wayland-2",
		"HYPRLAND_INSTANCE_SIGNATURE": "new_sig_2",
	})
	staleEnv := []string{
		"HOME=/home/test",
		"WAYLAND_DISPLAY=wayland-1",
		"HYPRLAND_INSTANCE_SIGNATURE=old_sig_1",
	}
	updated := envSliceToMap(d.linuxChildEnv(staleEnv))
	if updated["WAYLAND_DISPLAY"] != "wayland-2" {
		t.Fatalf("stale WAYLAND_DISPLAY = %q, want wayland-2", updated["WAYLAND_DISPLAY"])
	}
	if updated["HYPRLAND_INSTANCE_SIGNATURE"] != "new_sig_2" {
		t.Fatalf("stale HYPRLAND_INSTANCE_SIGNATURE = %q, want new_sig_2", updated["HYPRLAND_INSTANCE_SIGNATURE"])
	}
}

func TestDaemonSystemctlAndWaylandSocketFallback(t *testing.T) {
	// 1. systemctl parser allows only strict display vars.
	parsed := parseSystemctlDisplayEnv(strings.Join([]string{
		"WAYLAND_DISPLAY=wayland-1",
		"DISPLAY=:0",
		"XDG_SESSION_TYPE=wayland",
		"XDG_CURRENT_DESKTOP=Hyprland",
		"HYPRLAND_INSTANCE_SIGNATURE=sig123",
		"LD_PRELOAD=/tmp/evil.so",
		"PATH=/tmp/evil",
		"XDG_RUNTIME_DIR=/tmp/evil",
	}, "\n"))
	if len(parsed) != 5 || parsed["WAYLAND_DISPLAY"] != "wayland-1" || parsed["DISPLAY"] != ":0" {
		t.Fatalf("parseSystemctlDisplayEnv = %+v", parsed)
	}
	if _, ok := parsed["LD_PRELOAD"]; ok {
		t.Fatalf("LD_PRELOAD leaked from systemctl parser")
	}

	// 2. Headless daemon recovers display vars from systemctl fallback.
	dSys := NewDaemon(Config{Home: t.TempDir()})
	dSys.systemctlShowEnvFn = func(context.Context) (string, error) {
		return "WAYLAND_DISPLAY=wayland-7\nXDG_SESSION_TYPE=wayland\nLD_PRELOAD=/bad.so\n", nil
	}
	defer dSys.Shutdown()
	gotSys := envSliceToMap(dSys.linuxChildEnv([]string{"HOME=/home/test"}))
	if gotSys["WAYLAND_DISPLAY"] != "wayland-7" || gotSys["XDG_SESSION_TYPE"] != "wayland" {
		t.Fatalf("systemctl fallback env = %+v", gotSys)
	}
	if _, ok := gotSys["LD_PRELOAD"]; ok {
		t.Fatalf("LD_PRELOAD leaked via systemctl fallback")
	}

	// 3. Live wayland-0 Unix socket fallback in RuntimeDir (ignores symlinks & regular files).
	rtDir, err := os.MkdirTemp("/tmp", "mt-rt-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rtDir) })

	// Create a regular file named wayland-00 (sorts before wayland-0) -> must be ignored.
	if err := os.WriteFile(filepath.Join(rtDir, "wayland-00"), []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Create a real Unix socket at wayland-1 and a symlink wayland-0 -> wayland-1;
	// symlink must be skipped and real socket wayland-1 must be picked.
	realSock := filepath.Join(rtDir, "wayland-1")
	ln, err := net.Listen("unix", realSock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer func() { _ = ln.Close() }()
	if err := os.Symlink(realSock, filepath.Join(rtDir, "wayland-0")); err != nil {
		t.Fatal(err)
	}

	dSock := NewDaemon(Config{Home: t.TempDir(), RuntimeDir: rtDir})
	dSock.systemctlShowEnvFn = func(context.Context) (string, error) {
		return "", errors.New("unavailable")
	}
	defer dSock.Shutdown()

	gotSock := envSliceToMap(dSock.linuxChildEnv([]string{"HOME=/home/test"}))
	if gotSock["WAYLAND_DISPLAY"] != "wayland-1" {
		t.Fatalf("socket fallback WAYLAND_DISPLAY = %q, want wayland-1", gotSock["WAYLAND_DISPLAY"])
	}
}

func TestDaemonUIChildNonZeroExitLogsBoundedSanitizedStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell script test")
	}
	tmp, err := os.MkdirTemp("/tmp", "mt-ui-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })

	// Fake UI script prints > 6 KiB to stderr including a secret token and ANSI codes, then exits 42.
	fakeSecret := "super-secret-pairing-token-9876543210"
	fakeUI := filepath.Join(tmp, "fake-ui.sh")
	script := "#!/bin/sh\n" +
		"python3 -c 'import sys; sys.stderr.write(\"A\"*6000 + \"\\x1b[31mboom token=" + fakeSecret + "\\x1b[0m\\n\")' 2>&2 || " +
		"{ printf '%6000s' '' | tr ' ' A >&2; printf '\\033[31mboom token=" + fakeSecret + "\\033[0m\\n' >&2; }\n" +
		"exit 42\n"
	if err := os.WriteFile(fakeUI, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	// Write a pairing config containing fakeSecret so daemon's secret redaction includes it.
	cfgDir := filepath.Join(tmp, ".config", "mixtape")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "client.toml"), []byte("hub = \"https://hub.example.ts.net:7443\"\nmachine = \"test-box\"\ntoken = \""+fakeSecret+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ipcDir := filepath.Join(tmp, "ipc")
	if err := os.MkdirAll(ipcDir, 0o700); err != nil {
		t.Fatal(err)
	}

	var logMu sync.Mutex
	var logBuf bytes.Buffer
	d := NewDaemon(Config{
		Home:   tmp,
		UIBin:  fakeUI,
		IPCDir: ipcDir,
	})
	d.baseEnvFn = func() []string { return []string{"PATH=" + os.Getenv("PATH"), "WAYLAND_DISPLAY=wayland-1"} }
	d.stderrLog = writerFunc(func(p []byte) (int, error) {
		logMu.Lock()
		defer logMu.Unlock()
		return logBuf.Write(p)
	})
	defer d.Shutdown()

	d.HandleControlCommand(control.Command{Kind: control.KindOpen, Path: "/"})

	deadline := time.Now().Add(5 * time.Second)
	var logged string
	for time.Now().Before(deadline) {
		logMu.Lock()
		logged = logBuf.String()
		logMu.Unlock()
		if strings.Contains(logged, "UI child exited with error") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(logged, "UI child exited with error") {
		t.Fatalf("expected non-zero UI child exit to be logged, got %q", logged)
	}
	if !strings.Contains(logged, "exit status 42") {
		t.Errorf("expected exit status 42 in log, got %q", logged)
	}
	if !strings.Contains(logged, "(truncated)") {
		t.Errorf("expected bounded truncation marker in log, got len=%d", len(logged))
	}
	if !strings.Contains(logged, "boom token=<redacted>") {
		t.Errorf("expected sanitized stderr tail with redacted token, got %q", logged)
	}
	if strings.Contains(logged, fakeSecret) {
		t.Errorf("secret leaked into daemon stderr log!")
	}
	if len(logged) > maxUIShutdownStderrBytes+512 {
		t.Errorf("logged stderr exceeded 4 KiB bound: len=%d", len(logged))
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestDaemonStopUISuppressesIntentionalTerminationErrorLog(t *testing.T) {
	tmp, err := os.MkdirTemp("/tmp", "mt-ui-stop-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(tmp); err != nil {
			t.Logf("cleanup %s: %v", tmp, err)
		}
	})

	// Fake UI script sleeps until SIGTERM.
	fakeUI := filepath.Join(tmp, "sleep-ui.sh")
	if err := os.WriteFile(fakeUI, []byte("#!/bin/sh\nsleep 30\n"), 0o700); err != nil { // #nosec G306 -- executable test helper script
		t.Fatal(err)
	}
	ipcDir := filepath.Join(tmp, "ipc")
	if err := os.MkdirAll(ipcDir, 0o700); err != nil {
		t.Fatal(err)
	}

	var logMu sync.Mutex
	var logBuf bytes.Buffer
	d := NewDaemon(Config{
		Home:   tmp,
		UIBin:  fakeUI,
		IPCDir: ipcDir,
	})
	d.baseEnvFn = func() []string { return []string{"PATH=" + os.Getenv("PATH"), "WAYLAND_DISPLAY=wayland-1"} }
	d.stderrLog = writerFunc(func(p []byte) (int, error) {
		logMu.Lock()
		defer logMu.Unlock()
		return logBuf.Write(p)
	})
	defer d.Shutdown()

	d.HandleControlCommand(control.Command{Kind: control.KindOpen, Path: "/"})

	// Wait until the child is active.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		d.childMu.Lock()
		active := d.activeCmd != nil
		d.childMu.Unlock()
		if active {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	d.StopUI()

	logMu.Lock()
	logged := logBuf.String()
	logMu.Unlock()
	if strings.Contains(logged, "UI child exited with error") {
		t.Fatalf("StopUI() must suppress intentional termination error log, got %q", logged)
	}
}

func TestOpenHubFirstRunUsesOSBrowserAndValidatesSetupURL(t *testing.T) {
	tmp := t.TempDir()
	uiSpawnMarker := filepath.Join(tmp, "ui-spawned")
	fakeUI := filepath.Join(tmp, "fake-ui.sh")
	script := fmt.Sprintf("#!/bin/sh\ntouch %q\n", uiSpawnMarker)
	if err := os.WriteFile(fakeUI, []byte(script), 0o700); err != nil { // #nosec G306 -- test helper script
		t.Fatal(err)
	}

	validTok := strings.Repeat("0123456789abcdef", 4)
	const mainPage = "http://127.0.0.1:49152/index.html"

	var openedMu sync.Mutex
	var openedURLs []string

	d := NewDaemon(Config{
		Home:  tmp,
		UIBin: fakeUI,
	})
	defer d.Shutdown()
	d.openExternalURLFn = func(rawURL string) error {
		openedMu.Lock()
		openedURLs = append(openedURLs, rawURL)
		openedMu.Unlock()
		return nil
	}
	d.firstRunSetupPathFn = func(string) (string, string, error) {
		return "http://localhost:7443", "/setup/" + validTok, nil
	}

	res, err := d.HandleIPC("open_hub_first_run", mainPage, nil)
	if err != nil {
		t.Fatalf("open_hub_first_run returned error: %v", err)
	}
	if m, ok := res.(map[string]bool); !ok || !m["ok"] {
		t.Fatalf("open_hub_first_run result = %#v, want map[ok:true]", res)
	}

	openedMu.Lock()
	gotOpened := append([]string(nil), openedURLs...)
	openedMu.Unlock()
	wantURL := "http://localhost:7443/setup/" + validTok
	if len(gotOpened) != 1 || gotOpened[0] != wantURL {
		t.Fatalf("openExternalURLFn calls = %v, want [%q]", gotOpened, wantURL)
	}
	if _, statErr := os.Stat(uiSpawnMarker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("open_hub_first_run must NOT spawn Gio UI child on /setup/<tok>")
	}

	// Off-origin or malformed setup paths MUST be refused before invoking the OS browser opener.
	badCases := []struct {
		origin string
		path   string
	}{
		{"http://evil.example:7443", "/setup/" + validTok},
		{"http://localhost:7443", "/setup/too-short"},
		{"http://localhost:7443", "/setup/" + validTok + "?next=https://evil.example"},
		{"http://localhost:7443", "/signin"},
	}
	for _, bc := range badCases {
		d.firstRunSetupPathFn = func(string) (string, string, error) {
			return bc.origin, bc.path, nil
		}
		if _, badErr := d.HandleIPC("open_hub_first_run", mainPage, nil); !errors.Is(badErr, policy.ErrSecurity) {
			t.Errorf("open_hub_first_run(%q, %q) err = %v, want policy.ErrSecurity", bc.origin, bc.path, badErr)
		}
	}
	openedMu.Lock()
	if len(openedURLs) != 1 {
		t.Fatalf("refused setup URLs must never invoke openExternalURLFn; calls = %v", openedURLs)
	}
	openedMu.Unlock()
}
