//go:build unix

package agents

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
)

type stubResolver struct {
	addrs map[string][]netip.Addr
}

func (r stubResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if ips, ok := r.addrs[strings.ToLower(host)]; ok {
		return ips, nil
	}
	return nil, errors.New("no such host")
}

func TestCheckAgentDialIPSSRFAndTailnetMatrix(t *testing.T) {
	cases := []struct {
		name         string
		ip           string
		allowTailnet bool
		isLiteral    bool
		wantAllow    bool
	}{
		// Public IPs
		{name: "public v4 literal", ip: "93.184.216.34", allowTailnet: false, isLiteral: true, wantAllow: true},
		{name: "public v4 dns", ip: "93.184.216.34", allowTailnet: false, isLiteral: false, wantAllow: true},
		{name: "public v6 dns", ip: "2606:2800:220:1:248:1893:25c8:1946", allowTailnet: false, isLiteral: false, wantAllow: true},

		// Explicit loopback literal allowed, DNS rebinding to loopback ALWAYS blocked
		{name: "loopback v4 literal", ip: "127.0.0.1", allowTailnet: false, isLiteral: true, wantAllow: true},
		{name: "loopback v6 literal", ip: "::1", allowTailnet: false, isLiteral: true, wantAllow: true},
		{name: "loopback v4 via dns", ip: "127.0.0.1", allowTailnet: false, isLiteral: false, wantAllow: false},
		{name: "loopback v4 via dns tailnet", ip: "127.0.0.1", allowTailnet: true, isLiteral: false, wantAllow: false},
		{name: "loopback v6 via dns", ip: "::1", allowTailnet: true, isLiteral: false, wantAllow: false},
		{name: "ipv4-mapped loopback via dns", ip: "::ffff:127.0.0.1", allowTailnet: true, isLiteral: false, wantAllow: false},

		// Cloud metadata / link-local / unspecified / multicast / broadcast ALWAYS blocked
		{name: "metadata v4 literal", ip: "169.254.169.254", allowTailnet: true, isLiteral: true, wantAllow: false},
		{name: "metadata v4 dns", ip: "169.254.169.254", allowTailnet: true, isLiteral: false, wantAllow: false},
		{name: "ipv4-mapped metadata", ip: "::ffff:169.254.169.254", allowTailnet: true, isLiteral: true, wantAllow: false},
		{name: "ipv4-compat metadata", ip: "::169.254.169.254", allowTailnet: true, isLiteral: false, wantAllow: false},
		{name: "link-local v6", ip: "fe80::1", allowTailnet: true, isLiteral: true, wantAllow: false},
		{name: "unspecified v4", ip: "0.0.0.0", allowTailnet: true, isLiteral: true, wantAllow: false},
		{name: "unspecified v6", ip: "::", allowTailnet: true, isLiteral: true, wantAllow: false},
		{name: "multicast v4", ip: "224.0.0.1", allowTailnet: true, isLiteral: true, wantAllow: false},
		{name: "broadcast v4", ip: "255.255.255.255", allowTailnet: true, isLiteral: true, wantAllow: false},
		{name: "multicast v6", ip: "ff02::1", allowTailnet: true, isLiteral: true, wantAllow: false},

		// RFC1918 LAN and non-Tailscale ULA ALWAYS blocked
		{name: "rfc1918 10/8 literal", ip: "10.0.0.1", allowTailnet: true, isLiteral: true, wantAllow: false},
		{name: "rfc1918 172.16/12 dns", ip: "172.16.0.5", allowTailnet: true, isLiteral: false, wantAllow: false},
		{name: "rfc1918 192.168/16 dns", ip: "192.168.1.10", allowTailnet: true, isLiteral: false, wantAllow: false},
		{name: "ipv4-mapped rfc1918", ip: "::ffff:10.0.0.1", allowTailnet: true, isLiteral: true, wantAllow: false},
		{name: "non-tailscale ula", ip: "fd00::1", allowTailnet: true, isLiteral: true, wantAllow: false},

		// Tailscale CGNAT & ULA gated strictly by allowTailnet
		{name: "tailnet v4 denied when false", ip: "100.64.1.2", allowTailnet: false, isLiteral: true, wantAllow: false},
		{name: "tailnet v4 allowed literal when true", ip: "100.64.1.2", allowTailnet: true, isLiteral: true, wantAllow: true},
		{name: "tailnet v4 allowed dns when true", ip: "100.100.100.100", allowTailnet: true, isLiteral: false, wantAllow: true},
		{name: "tailnet v6 denied when false", ip: "fd7a:115c:a1e0::1", allowTailnet: false, isLiteral: true, wantAllow: false},
		{name: "tailnet v6 allowed when true", ip: "fd7a:115c:a1e0::1", allowTailnet: true, isLiteral: false, wantAllow: true},
		{name: "ipv4-mapped tailnet when true", ip: "::ffff:100.64.1.2", allowTailnet: true, isLiteral: true, wantAllow: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ip := netip.MustParseAddr(tc.ip)
			err := checkAgentDialIP(ip, tc.allowTailnet, tc.isLiteral)
			if tc.wantAllow && err != nil {
				t.Fatalf("expected allow for %s (allowTailnet=%v literal=%v), got %v", tc.ip, tc.allowTailnet, tc.isLiteral, err)
			}
			if !tc.wantAllow && err == nil {
				t.Fatalf("expected block for %s (allowTailnet=%v literal=%v), got nil", tc.ip, tc.allowTailnet, tc.isLiteral)
			}
		})
	}
}

func TestAgentHTTPClientBlocksDNSRebindingAndNonLiteralHTTP(t *testing.T) {
	resolver := stubResolver{
		addrs: map[string][]netip.Addr{
			"rebind-loopback.example": {netip.MustParseAddr("127.0.0.1")},
			"rebind-meta.example":     {netip.MustParseAddr("169.254.169.254")},
			"rebind-lan.example":      {netip.MustParseAddr("192.168.1.5")},
			"rebind-mapped.example":   {netip.MustParseAddr("::ffff:169.254.169.254")},
			"ts-host.ts.net":          {netip.MustParseAddr("100.64.5.6")},
		},
	}

	clientStrict := newAgentHTTPClientWithResolver(false, resolver)
	clientTailnet := newAgentHTTPClientWithResolver(true, resolver)

	blocked := []struct {
		client *http.Client
		rawURL string
	}{
		{clientStrict, "https://rebind-loopback.example/v1/agents"},
		{clientTailnet, "https://rebind-loopback.example/v1/agents"},
		{clientTailnet, "https://rebind-meta.example/v1/agents"},
		{clientTailnet, "https://rebind-lan.example/v1/agents"},
		{clientTailnet, "https://rebind-mapped.example/v1/agents"},
		{clientStrict, "https://ts-host.ts.net/v1/agents"},
		{clientTailnet, "http://ts-host.ts.net/v1/agents"},
		{clientStrict, "http://100.64.5.6:8080/v1/agents"},
		{clientStrict, "http://localhost:8080/v1/agents"},
		{clientTailnet, "http://169.254.169.254/latest/meta-data"},
		{clientTailnet, "https://10.0.0.1/v1/agents"},
	}

	for _, tc := range blocked {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, tc.rawURL, nil)
		if err != nil {
			t.Fatalf("new req %s: %v", tc.rawURL, err)
		}
		resp, doErr := tc.client.Do(req)
		if resp != nil && resp.Body != nil {
			if cErr := resp.Body.Close(); cErr != nil {
				t.Errorf("close resp body: %v", cErr)
			}
		}
		if doErr == nil {
			t.Fatalf("expected SSRF block for %s, got HTTP %d", tc.rawURL, resp.StatusCode)
		}
	}
}

func TestRemoteProviderRedirectRefusalNeverLeaksBearerToken(t *testing.T) {
	var redirectTargetHit atomic.Bool
	var leakedAuth atomic.Value
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectTargetHit.Store(true)
		leakedAuth.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusFound)
	}))
	defer redirector.Close()

	prov := NewRemoteProvider(coreagents.ProviderOpenBot)
	auth := kernel.NewSecretString("test-remote-token-never-redirect")
	defer auth.Clear()

	_, err := prov.Discover(context.Background(), coreagents.WorkspaceConfig{
		Slug:     "bot-1",
		Provider: coreagents.ProviderOpenBot,
		Endpoint: redirector.URL,
	}, auth)
	if !errors.Is(err, ErrRemoteRedirectRefused) {
		t.Fatalf("expected ErrRemoteRedirectRefused, got %v", err)
	}
	if redirectTargetHit.Load() {
		t.Fatalf("redirect target was contacted! leaked auth=%v", leakedAuth.Load())
	}
}

func TestRemoteProviderDiscoverFallbacksAndBodyCap(t *testing.T) {
	// 1. OpenBot /v1/bots fallback when /v1/agents returns 404.
	var sawAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/v1/agents":
			w.WriteHeader(http.StatusNotFound)
		case "/v1/bots":
			w.Header().Set("Content-Type", "application/json")
			if _, wErr := w.Write([]byte(`{"bots":[{"id":"bot-alpha","name":"Alpha Bot","role":"Ops","notes_count":4,"routines_count":2,"can_push":true}]}`)); wErr != nil {
				t.Errorf("write bots: %v", wErr)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	prov := NewRemoteProvider(coreagents.ProviderOpenBot)
	auth := kernel.NewSecretString("tok-bots-123")
	defer auth.Clear()

	items, err := prov.Discover(context.Background(), coreagents.WorkspaceConfig{
		Slug:     "alpha",
		Provider: coreagents.ProviderOpenBot,
		Endpoint: srv.URL,
	}, auth)
	if err != nil {
		t.Fatalf("Discover /v1/bots fallback: %v", err)
	}
	if sawAuth != "Bearer tok-bots-123" {
		t.Fatalf("expected Bearer auth header, got %q", sawAuth)
	}
	if len(items) != 1 || items[0].ExternalID != "bot-alpha" || items[0].NotesCount != 4 || !items[0].CanPush {
		t.Fatalf("unexpected discovered items: %+v", items)
	}

	// 2. MCP resources/list + resources/read fallback.
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var rpc struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if dErr := json.NewDecoder(r.Body).Decode(&rpc); dErr != nil {
			t.Errorf("decode rpc: %v", dErr)
		}
		w.Header().Set("Content-Type", "application/json")
		switch rpc.Method {
		case "resources/list":
			if _, wErr := w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"resources":[{"uri":"agent://bot/INSTRUCTIONS.md","name":"INSTRUCTIONS.md"},{"uri":"agent://bot/memory/ops.md","name":"memory/ops.md"}]}}`)); wErr != nil {
				t.Errorf("write resources/list: %v", wErr)
			}
		case "resources/read":
			uri, okURI := rpc.Params["uri"].(string)
			if !okURI {
				t.Errorf("missing uri param")
			}
			if strings.HasSuffix(uri, "INSTRUCTIONS.md") {
				if _, wErr := w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"contents":[{"uri":"` + uri + `","text":"# Remote Instructions\n"}]}}`)); wErr != nil {
					t.Errorf("write instructions: %v", wErr)
				}
			} else {
				if _, wErr := w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"contents":[{"uri":"` + uri + `","text":"# Ops Note\n"}]}}`)); wErr != nil {
					t.Errorf("write ops: %v", wErr)
				}
			}
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer mcpSrv.Close()

	mcpItems, err := prov.Discover(context.Background(), coreagents.WorkspaceConfig{
		Slug:        "mcp-bot",
		Provider:    coreagents.ProviderOpenBot,
		DisplayName: "MCP Bot",
		Endpoint:    mcpSrv.URL,
	}, nil)
	if err != nil {
		t.Fatalf("Discover MCP fallback: %v", err)
	}
	if len(mcpItems) != 1 || mcpItems[0].NotesCount != 1 {
		t.Fatalf("unexpected MCP discovered items: %+v", mcpItems)
	}

	mcpSnap, err := prov.Fetch(context.Background(), coreagents.WorkspaceConfig{
		Slug:     "mcp-bot",
		Provider: coreagents.ProviderOpenBot,
		Endpoint: mcpSrv.URL,
	}, nil)
	if err != nil {
		t.Fatalf("Fetch MCP fallback: %v", err)
	}
	if len(mcpSnap.Files) != 2 || !mcpSnap.CompleteInventory {
		t.Fatalf("unexpected MCP snapshot: %+v", mcpSnap)
	}

	// 3. 4 MiB response body cap.
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		chunk := strings.Repeat("a", 64*1024)
		for range 70 { // > 4 MiB
			if _, wErr := w.Write([]byte(chunk)); wErr != nil {
				return
			}
		}
	}))
	defer bigSrv.Close()

	_, bigErr := prov.Discover(context.Background(), coreagents.WorkspaceConfig{
		Slug:     "big",
		Provider: coreagents.ProviderOpenBot,
		Endpoint: bigSrv.URL,
	}, nil)
	if !errors.Is(bigErr, ErrRemoteResponseTooLarge) {
		t.Fatalf("expected ErrRemoteResponseTooLarge, got %v", bigErr)
	}
}

func TestRemoteProviderFetchFailClosedSecretRedaction(t *testing.T) {
	secretVal := "sk-live-" + "SUPERSECRET1234567890ABCDEFGH"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/agents/bot-1/snapshot" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		payload, mErr := json.Marshal(map[string]any{
			"provider":           "openbot",
			"external_id":        "bot-1",
			"complete_inventory": true,
			"files": []map[string]any{
				{
					"rel_path":   "INSTRUCTIONS.md",
					"content":    "# Safe header\nAPI_KEY=" + secretVal + "\nKeep calm.\n",
					"remote_rev": "rev-1",
				},
				{
					// Unterminated heredoc triggers RedactFailClosed => ok=false (omit file + CompleteInventory=false).
					"rel_path": "memory/ambiguous.md",
					"content":  "SECRET_KEY=$(cat <<EOF\nvery-secret-body\n",
				},
			},
		})
		if mErr != nil {
			t.Errorf("marshal snapshot: %v", mErr)
		}
		w.Header().Set("Content-Type", "application/json")
		if _, wErr := w.Write(payload); wErr != nil {
			t.Errorf("write snapshot: %v", wErr)
		}
	}))
	defer srv.Close()

	prov := NewRemoteProvider(coreagents.ProviderOpenBot)
	snap, err := prov.Fetch(context.Background(), coreagents.WorkspaceConfig{
		Slug:       "bot-1",
		Provider:   coreagents.ProviderOpenBot,
		ExternalID: "bot-1",
		Endpoint:   srv.URL,
	}, nil)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if snap.CompleteInventory {
		t.Fatalf("expected CompleteInventory=false when an ambiguous file is omitted fail-closed")
	}
	if len(snap.Files) != 1 || snap.Files[0].RelPath != "INSTRUCTIONS.md" {
		t.Fatalf("expected only redacted INSTRUCTIONS.md, got %+v", snap.Files)
	}
	if strings.Contains(snap.Files[0].Content, secretVal) {
		t.Fatalf("secret was not redacted from fetched content: %q", snap.Files[0].Content)
	}
}

func TestRemoteProviderPushIfMatchSecretRefusalAnd405(t *testing.T) {
	var gotIfMatch string
	var gotMethod string
	var gotPath string
	var putCalled atomic.Bool
	statusCode := http.StatusOK

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		putCalled.Store(true)
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotIfMatch = r.Header.Get("If-Match")
		w.WriteHeader(statusCode)
	}))
	defer srv.Close()

	prov := NewRemoteProvider(coreagents.ProviderOpenBot)
	cfg := coreagents.WorkspaceConfig{
		Slug:       "bot-push",
		Provider:   coreagents.ProviderOpenBot,
		ExternalID: "agent-42",
		Endpoint:   srv.URL,
	}
	auth := kernel.NewSecretString("push-secret-token")
	defer auth.Clear()

	// 1. Secret refusal BEFORE transmitting any request.
	err := prov.Push(context.Background(), cfg, auth, []coreagents.RemoteFile{{
		RelPath: "INSTRUCTIONS.md",
		Content: "OPENAI_API_KEY=" + "sk-proj-" + "1234567890abcdefghijklmnop\n",
	}})
	if err == nil || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected secret refusal error, got %v", err)
	}
	if putCalled.Load() {
		t.Fatalf("HTTP request must NOT be sent when secret.FirstLine refuses a file")
	}

	// 2. Optimistic If-Match push succeeds.
	err = prov.Push(context.Background(), cfg, auth, []coreagents.RemoteFile{{
		RelPath:   "INSTRUCTIONS.md",
		Content:   "# Clean instructions\n",
		RemoteRev: `"rev-abc"`,
	}})
	if err != nil {
		t.Fatalf("Push clean file: %v", err)
	}
	if gotMethod != http.MethodPut || gotPath != "/v1/agents/agent-42/files" || gotIfMatch != `"rev-abc"` {
		t.Fatalf("unexpected push request: method=%s path=%s if-match=%q", gotMethod, gotPath, gotIfMatch)
	}

	// 3. HTTP 405 -> ErrPushUnsupported.
	statusCode = http.StatusMethodNotAllowed
	err = prov.Push(context.Background(), cfg, auth, []coreagents.RemoteFile{{
		RelPath: "INSTRUCTIONS.md",
		Content: "# Clean instructions\n",
	}})
	if !errors.Is(err, ErrPushUnsupported) {
		t.Fatalf("expected ErrPushUnsupported on 405, got %v", err)
	}

	// 4. HTTP 412 -> ErrPushConflict.
	statusCode = http.StatusPreconditionFailed
	err = prov.Push(context.Background(), cfg, auth, []coreagents.RemoteFile{{
		RelPath:   "INSTRUCTIONS.md",
		Content:   "# Clean instructions\n",
		RemoteRev: `"rev-stale"`,
	}})
	if !errors.Is(err, ErrPushConflict) {
		t.Fatalf("expected ErrPushConflict on 412, got %v", err)
	}
}

func TestRemoteProviderReusesSharedHTTPClientsPerAllowTailnet(t *testing.T) {
	prov := NewRemoteProvider(coreagents.ProviderOpenBot)

	strict1 := prov.httpClientFor(false)
	strict2 := prov.httpClientFor(false)
	if strict1 == nil || strict1 != strict2 {
		t.Fatalf("expected shared strict *http.Client across calls: %p vs %p", strict1, strict2)
	}

	tailnet1 := prov.httpClientFor(true)
	tailnet2 := prov.httpClientFor(true)
	if tailnet1 == nil || tailnet1 != tailnet2 {
		t.Fatalf("expected shared tailnet *http.Client across calls: %p vs %p", tailnet1, tailnet2)
	}
	if strict1 == tailnet1 {
		t.Fatalf("strict and tailnet clients must be distinct instances")
	}
}

func TestRemoteSnapshotDisplayName(t *testing.T) {
	// Populates sanitized display_name from wire payload.
	snap, err := parseAndRedactRemoteSnapshot([]byte(`{
		"provider": "openbot",
		"external_id": "agent-11111111-2222-3333-4444-555555555555",
		"display_name": "  Beacon  ",
		"files": [{"rel_path": "INSTRUCTIONS.md", "content": "# Beacon\n"}]
	}`), coreagents.ProviderOpenBot, "agent-11111111-2222-3333-4444-555555555555")
	if err != nil {
		t.Fatalf("parseAndRedactRemoteSnapshot(display_name): %v", err)
	}
	if snap.DisplayName != "Beacon" {
		t.Fatalf("snap.DisplayName = %q, want %q", snap.DisplayName, "Beacon")
	}

	// Missing display_name/name leaves DisplayName empty (never falls back to external_id).
	snapEmpty, err := parseAndRedactRemoteSnapshot([]byte(`{
		"provider": "openbot",
		"external_id": "agent-11111111-2222-3333-4444-555555555555",
		"files": [{"rel_path": "INSTRUCTIONS.md", "content": "# Beacon\n"}]
	}`), coreagents.ProviderOpenBot, "agent-11111111-2222-3333-4444-555555555555")
	if err != nil {
		t.Fatalf("parseAndRedactRemoteSnapshot(missing display_name): %v", err)
	}
	if snapEmpty.DisplayName != "" {
		t.Fatalf("snapEmpty.DisplayName = %q, want empty string", snapEmpty.DisplayName)
	}

	// Secret-like display_name fails closed to empty string.
	syntheticSecret := "ghp_" + strings.Repeat("A1b2C3d4E", 4)
	snapSecret, err := parseAndRedactRemoteSnapshot([]byte(`{
		"provider": "openbot",
		"external_id": "agent-11111111-2222-3333-4444-555555555555",
		"display_name": "`+syntheticSecret+`",
		"files": [{"rel_path": "INSTRUCTIONS.md", "content": "# Beacon\n"}]
	}`), coreagents.ProviderOpenBot, "agent-11111111-2222-3333-4444-555555555555")
	if err != nil {
		t.Fatalf("parseAndRedactRemoteSnapshot(secret display_name): %v", err)
	}
	if snapSecret.DisplayName != "" {
		t.Fatalf("expected secret display_name dropped, got %q", snapSecret.DisplayName)
	}
}
