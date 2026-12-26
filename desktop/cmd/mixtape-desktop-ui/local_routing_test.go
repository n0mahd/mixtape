//go:build unix

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/ipc"
	"github.com/n0mahd/mixtape/desktop/internal/localui"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

const (
	testHubOrigin   = "https://hub.example.ts.net:7443"
	testLocalOrigin = "http://127.0.0.1:49101"
	testLocalBase   = "/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testArtOrigin   = "http://127.0.0.1:49102"
	testArtBase     = "/fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

func TestChooseInitialURL(t *testing.T) {
	tests := []struct {
		name string
		cfg  ipc.Bootstrap
		want string
	}{
		{
			name: "paired home boots directly on LocalOrigin",
			cfg: ipc.Bootstrap{
				WindowMode:       policy.ModeHub,
				HubOrigin:        testHubOrigin,
				InitialURL:       testHubOrigin + "/",
				InitialLocalPath: "/",
			},
			want: testLocalOrigin + testLocalBase + "/",
		},
		{
			name: "paired this-machine with fragment boots directly on LocalOrigin",
			cfg: ipc.Bootstrap{
				WindowMode:       policy.ModeHub,
				HubOrigin:        testHubOrigin,
				InitialURL:       testHubOrigin + "/_desktop/this-machine#app-updates",
				InitialLocalPath: "/_desktop/this-machine#app-updates",
			},
			want: testLocalOrigin + testLocalBase + "/_desktop/this-machine#app-updates",
		},
		{
			name: "local-first path in InitialURL without InitialLocalPath still routes local",
			cfg: ipc.Bootstrap{
				WindowMode: policy.ModeHub,
				HubOrigin:  testHubOrigin,
				InitialURL: testHubOrigin + "/mcp",
			},
			want: testLocalOrigin + testLocalBase + "/mcp",
		},
		{
			name: "hub-only /board loads HubOrigin directly",
			cfg: ipc.Bootstrap{
				WindowMode: policy.ModeHub,
				HubOrigin:  testHubOrigin,
				InitialURL: testHubOrigin + "/board",
			},
			want: testHubOrigin + "/board",
		},
		{
			name: "hub-only /settings loads HubOrigin directly",
			cfg: ipc.Bootstrap{
				WindowMode: policy.ModeHub,
				HubOrigin:  testHubOrigin,
				InitialURL: testHubOrigin + "/settings",
			},
			want: testHubOrigin + "/settings",
		},
		{
			name: "hub-only /machines loads HubOrigin directly",
			cfg: ipc.Bootstrap{
				WindowMode: policy.ModeHub,
				HubOrigin:  testHubOrigin,
				InitialURL: testHubOrigin + "/machines",
			},
			want: testHubOrigin + "/machines",
		},
		{
			name: "hub-only /cookies loads HubOrigin directly",
			cfg: ipc.Bootstrap{
				WindowMode: policy.ModeHub,
				HubOrigin:  testHubOrigin,
				InitialURL: testHubOrigin + "/cookies",
			},
			want: testHubOrigin + "/cookies",
		},
		{
			name: "live=1 query forces HubOrigin directly",
			cfg: ipc.Bootstrap{
				WindowMode: policy.ModeHub,
				HubOrigin:  testHubOrigin,
				InitialURL: testHubOrigin + "/skills?live=1",
			},
			want: testHubOrigin + "/skills?live=1",
		},
		{
			name: "edit/new route loads HubOrigin directly",
			cfg: ipc.Bootstrap{
				WindowMode: policy.ModeHub,
				HubOrigin:  testHubOrigin,
				InitialURL: testHubOrigin + "/skills/new",
			},
			want: testHubOrigin + "/skills/new",
		},
		{
			name: "untrusted /a/ path loads HubOrigin directly",
			cfg: ipc.Bootstrap{
				WindowMode: policy.ModeHub,
				HubOrigin:  testHubOrigin,
				InitialURL: testHubOrigin + "/a/untrusted",
			},
			want: testHubOrigin + "/a/untrusted",
		},
		{
			name: "ModeMain ignores local origin",
			cfg: ipc.Bootstrap{
				WindowMode: policy.ModeMain,
				MainOrigin: "http://127.0.0.1:49999",
				InitialURL: "http://127.0.0.1:49999/index.html",
			},
			want: "http://127.0.0.1:49999/index.html",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := chooseInitialURL(tc.cfg, testLocalOrigin, testLocalBase)
			if got != tc.want {
				t.Fatalf("chooseInitialURL() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveNavigateEventURL(t *testing.T) {
	tests := []struct {
		name   string
		rawURL string
		want   string
		ok     bool
	}{
		{"local-first home", testHubOrigin + "/", testLocalOrigin + testLocalBase + "/", true},
		{"local-first this-machine", testHubOrigin + "/_desktop/this-machine#app-updates", testLocalOrigin + testLocalBase + "/_desktop/this-machine#app-updates", true},
		{"local-first mcp", testHubOrigin + "/mcp", testLocalOrigin + testLocalBase + "/mcp", true},
		{"hub-only board", testHubOrigin + "/board", testHubOrigin + "/board", true},
		{"hub-only machines", testHubOrigin + "/machines", testHubOrigin + "/machines", true},
		{"hub-only cookies", testHubOrigin + "/cookies", testHubOrigin + "/cookies", true},
		{"hub-only settings", testHubOrigin + "/settings", testHubOrigin + "/settings", true},
		{"hub-only live=1", testHubOrigin + "/skills?live=1", testHubOrigin + "/skills?live=1", true},
		{"hub-only edit route", testHubOrigin + "/skills/private/demo/edit", testHubOrigin + "/skills/private/demo/edit", true},
		{"already local URL", testLocalOrigin + testLocalBase + "/skills", testLocalOrigin + testLocalBase + "/skills", true},
		{"reject artifact origin", testArtOrigin + testArtBase + "/a/demo/v/1/", "", false},
		{"reject external origin", "https://evil.example/skills", "", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := resolveNavigateEventURL(tc.rawURL, policy.ModeHub, testHubOrigin, "", testLocalOrigin, testLocalBase)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("resolveNavigateEventURL(%q) = (%q, %t), want (%q, %t)", tc.rawURL, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestUIControllerLocalIPCAndEvents(t *testing.T) {
	home := t.TempDir()
	localSrv, err := localui.New(localui.Config{Home: home, InitialOnline: false})
	if err != nil {
		t.Fatalf("localui.New: %v", err)
	}
	defer func() {
		if closeErr := localSrv.Close(); closeErr != nil {
			t.Errorf("localSrv.Close: %v", closeErr)
		}
	}()

	var (
		mu       sync.Mutex
		navs     []string
		evals    []string
		focused  bool
		reloaded bool
	)
	reach := newHubReachability(testHubOrigin, localSrv)
	ctrl := &uiController{
		mode:        policy.ModeHub,
		hubOrigin:   testHubOrigin,
		localOrigin: localSrv.LocalOrigin(),
		localBase:   localSrv.LocalBase(),
		localSrv:    localSrv,
		reach:       reach,
		navigate: func(u string) {
			mu.Lock()
			navs = append(navs, u)
			mu.Unlock()
		},
		eval: func(js string) {
			mu.Lock()
			evals = append(evals, js)
			mu.Unlock()
		},
		focus: func() {
			mu.Lock()
			focused = true
			mu.Unlock()
		},
		reload: func() {
			mu.Lock()
			reloaded = true
			mu.Unlock()
		},
	}

	// open_local accepts local-first paths and navigates in-place without daemon round-trip.
	res, handled, err := ctrl.handleLocalIPC("open_local", json.RawMessage(`{"path":"/skills"}`))
	if !handled || err != nil || res == nil {
		t.Fatalf("open_local(/skills) = (%v, %t, %v), want handled & nil err", res, handled, err)
	}

	// open_local rejects Hub-only paths, ?live=1, and traversal.
	for _, bad := range []string{"/board", "/settings", "/skills?live=1", "/../etc/passwd", "https://evil.example/"} {
		payload, mErr := json.Marshal(map[string]string{"path": bad})
		if mErr != nil {
			t.Fatalf("marshal path %q: %v", bad, mErr)
		}
		_, h, bErr := ctrl.handleLocalIPC("open_local", payload)
		if !h || !errors.Is(bErr, policy.ErrSecurity) {
			t.Errorf("open_local(%q) should fail with ErrSecurity, got handled=%t err=%v", bad, h, bErr)
		}
	}

	// open_hub accepts Hub paths (including ?live=1 and #fragment) and rejects untrusted artifact paths / traversal.
	if _, h, hErr := ctrl.handleLocalIPC("open_hub", json.RawMessage(`{"path":"/board"}`)); !h || hErr != nil {
		t.Fatalf("open_hub(/board) failed: handled=%t err=%v", h, hErr)
	}
	if _, h, hErr := ctrl.handleLocalIPC("open_hub", json.RawMessage(`{"path":"/skills?live=1#top"}`)); !h || hErr != nil {
		t.Fatalf("open_hub(/skills?live=1#top) failed: handled=%t err=%v", h, hErr)
	}
	for _, bad := range []string{"/a/demo", "/s/share", "/board/preview/x", "/../secret", "https://evil.example/"} {
		payload, mErr := json.Marshal(map[string]string{"path": bad})
		if mErr != nil {
			t.Fatalf("marshal path %q: %v", bad, mErr)
		}
		_, h, bErr := ctrl.handleLocalIPC("open_hub", payload)
		if !h || !errors.Is(bErr, policy.ErrSecurity) {
			t.Errorf("open_hub(%q) should fail with ErrSecurity, got handled=%t err=%v", bad, h, bErr)
		}
	}

	// local_reachability returns snapshot directly.
	rRes, handled, err := ctrl.handleLocalIPC("local_reachability", nil)
	if !handled || err != nil {
		t.Fatalf("local_reachability failed: handled=%t err=%v", handled, err)
	}
	snap, ok := rRes.(reachabilitySnapshot)
	if !ok || snap.Online || snap.HubOrigin != testHubOrigin {
		t.Fatalf("unexpected reachability snapshot: %+v", rRes)
	}

	// Unhandled daemon methods pass through (handled=false).
	if _, h, uErr := ctrl.handleLocalIPC("get_status", nil); h || uErr != nil {
		t.Fatalf("get_status should not be handled locally: handled=%t err=%v", h, uErr)
	}

	// Verify navigations recorded.
	mu.Lock()
	wantNavs := []string{
		localSrv.LocalURL("/skills"),
		testHubOrigin + "/board",
		testHubOrigin + "/skills?live=1#top",
	}
	if len(navs) != len(wantNavs) {
		mu.Unlock()
		t.Fatalf("navs = %v, want %v", navs, wantNavs)
	}
	for i := range wantNavs {
		if navs[i] != wantNavs[i] {
			mu.Unlock()
			t.Fatalf("navs[%d] = %q, want %q", i, navs[i], wantNavs[i])
		}
	}
	mu.Unlock()

	// EventLocalSynced triggers SSE event: state on localui /ui/events!
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer sseCancel()
	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, localSrv.LocalURL("/ui/events"), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /ui/events: %v", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	lines := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()

	waitDataLine := func() string {
		t.Helper()
		for {
			select {
			case l, open := <-lines:
				if !open {
					t.Fatal("SSE stream closed unexpectedly")
				}
				if strings.HasPrefix(l, "data: ") {
					return l
				}
			case <-sseCtx.Done():
				t.Fatal("timed out waiting for SSE data line")
			}
		}
	}

	firstGen := waitDataLine()
	ctrl.handleControlEvent(ipc.ControlEvent{Kind: ipc.EventLocalSynced})
	secondGen := waitDataLine()
	if firstGen == secondGen {
		t.Fatalf("EventLocalSynced did not bump SSE gen: first=%q second=%q", firstGen, secondGen)
	}

	// EventEvalUpdate pushes both HubOrigin and LocalOrigin update scripts.
	ctrl.handleControlEvent(ipc.ControlEvent{Kind: ipc.EventEvalUpdate, Payload: json.RawMessage(`{"state":"available"}`)})
	ctrl.handleControlEvent(ipc.ControlEvent{Kind: ipc.EventFocus})
	ctrl.handleControlEvent(ipc.ControlEvent{Kind: ipc.EventReload})

	mu.Lock()
	defer mu.Unlock()
	if !focused || !reloaded {
		t.Fatalf("expected focus=%t reload=%t", focused, reloaded)
	}
	if len(evals) != 2 {
		t.Fatalf("expected 2 eval scripts (Hub + Local), got %d", len(evals))
	}
	if !strings.Contains(evals[0], testHubOrigin) || !strings.Contains(evals[1], localSrv.LocalOrigin()) {
		t.Fatalf("eval scripts missing expected origins:\n[0]=%s\n[1]=%s", evals[0], evals[1])
	}
}

func TestHubReachabilityNonBlockingProbe(t *testing.T) {
	home := t.TempDir()
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	clientTOML := "hub = \"" + hubSrv.URL + "\"\nmachine = \"test-box\"\n"
	cfgPath := filepath.Join(home, ".config", "mixtape", "client.toml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(clientTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	localSrv, err := localui.New(localui.Config{Home: home, InitialOnline: false})
	if err != nil {
		hubSrv.Close()
		t.Fatalf("localui.New: %v", err)
	}
	defer func() {
		if closeErr := localSrv.Close(); closeErr != nil {
			t.Errorf("localSrv.Close: %v", closeErr)
		}
	}()

	reach := newHubReachability(hubSrv.URL, localSrv)
	// Starts offline immediately without blocking.
	if reach.Snapshot().Online {
		t.Fatal("reachability should start offline before first background probe")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reach.probeInterval = 50 * time.Millisecond
	go reach.Start(ctx)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !reach.Snapshot().Online {
		time.Sleep(15 * time.Millisecond)
	}
	if !reach.Snapshot().Online {
		hubSrv.Close()
		t.Fatal("reachability did not flip online while Hub was running")
	}

	// Stop Hub and verify probe flips back to offline.
	hubSrv.Close()
	reach.TriggerProbe()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && reach.Snapshot().Online {
		time.Sleep(15 * time.Millisecond)
	}
	if reach.Snapshot().Online {
		t.Fatal("reachability did not flip offline after Hub stopped")
	}
}

func TestValidateNavigationPathLocalDetailRoutes(t *testing.T) {
	home := t.TempDir()
	localSrv, err := localui.New(localui.Config{Home: home, InitialOnline: false})
	if err != nil {
		t.Fatalf("localui.New: %v", err)
	}
	defer func() {
		if closeErr := localSrv.Close(); closeErr != nil {
			t.Errorf("localSrv.Close: %v", closeErr)
		}
	}()

	var navs []string
	ctrl := &uiController{
		mode:        policy.ModeHub,
		hubOrigin:   testHubOrigin,
		localOrigin: localSrv.LocalOrigin(),
		localBase:   localSrv.LocalBase(),
		localSrv:    localSrv,
		navigate:    func(u string) { navs = append(navs, u) },
	}

	validDetailRoutes := []string{
		"/instructions/global/AGENTS.md",
		"/memory/foo.md",
		"/skills/project:slug/name",
		"/skills/private/name/files/SKILL.md",
		"/agents",
		"/agents/openbot-ops?file=SOUL.md",
		"/routines",
		"/routines/devbox-nightly-digest-a1b2c3",
		"/artifacts/my-report/v/2?tab=files",
	}
	for _, p := range validDetailRoutes {
		payload, mErr := json.Marshal(map[string]string{"path": p})
		if mErr != nil {
			t.Fatalf("marshal %q: %v", p, mErr)
		}
		if _, handled, ipcErr := ctrl.handleLocalIPC("open_local", payload); !handled || ipcErr != nil {
			t.Errorf("open_local(%q) failed: handled=%t err=%v", p, handled, ipcErr)
		}
	}
	if len(navs) != len(validDetailRoutes) {
		t.Fatalf("recorded %d navigations, want %d", len(navs), len(validDetailRoutes))
	}

	deniedLocalRoutes := []string{
		"/hooks/global/my-hook",
		"/skills/private/name/drawer",
		"/agents/connect",
		"/routines/settings",
		"/routines/devbox-nightly-digest-a1b2c3/remove",
		"/artifacts/my-report/v/0",
		"/instructions/./AGENTS.md",
		"/memory/../secret.md",
		"/skills/private/a..b/files/SKILL.md",
	}
	for _, bad := range deniedLocalRoutes {
		payload, mErr := json.Marshal(map[string]string{"path": bad})
		if mErr != nil {
			t.Fatalf("marshal %q: %v", bad, mErr)
		}
		if _, handled, ipcErr := ctrl.handleLocalIPC("open_local", payload); !handled || !errors.Is(ipcErr, policy.ErrSecurity) {
			t.Errorf("open_local(%q) = (handled=%t, err=%v), want ErrSecurity", bad, handled, ipcErr)
		}
	}
}

func TestHubReachabilityWindowIdlePauseAndWake(t *testing.T) {
	var (
		mu     sync.Mutex
		probes int
	)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		probes++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer hub.Close()

	reach := newHubReachability(hub.URL, nil)
	reach.probeInterval = 40 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		reach.Start(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Wait for initial probe.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := probes
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Pause probes on idle.
	reach.SetWindowIdle(true)
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	idleCount := probes
	mu.Unlock()

	time.Sleep(180 * time.Millisecond)
	mu.Lock()
	afterIdleCount := probes
	mu.Unlock()
	if afterIdleCount != idleCount {
		t.Fatalf("probes continued while idle: before=%d after=%d", idleCount, afterIdleCount)
	}

	// Wake triggers immediate probe and resumes periodic probing.
	reach.SetWindowIdle(false)
	wakeDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(wakeDeadline) {
		mu.Lock()
		n := probes
		mu.Unlock()
		if n > afterIdleCount {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("SetWindowIdle(false) did not trigger immediate wake probe (count stayed %d)", afterIdleCount)
}
