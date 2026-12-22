//go:build unix

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/crypto"
)

// --- RPC tests ---

func TestReadRPCAndDuplicateKeysCanonicalized(t *testing.T) {
	m, err := ReadRPC([]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search","arguments":{"q":"x"}}}`))
	if err != nil || m.Tool != "search" || !m.IsRequest() {
		t.Fatalf("unexpected ReadRPC result: %+v err=%v", m, err)
	}
	if _, bErr := ReadRPC([]byte(`[{"jsonrpc":"2.0","id":1,"method":"tools/call"}]`)); bErr == nil {
		t.Fatalf("batches must be rejected")
	}
	if _, pErr := ReadRPC([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`)); pErr == nil {
		t.Fatalf("tools/call without params.name must be rejected")
	}
	if _, nErr := ReadRPC([]byte(`nope`)); nErr == nil {
		t.Fatalf("invalid JSON must be rejected")
	}

	n, err := ReadRPC([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	if err != nil || n.IsRequest() {
		t.Fatalf("expected valid notification, got %+v err=%v", n, err)
	}

	for _, bad := range []string{
		`{"jsonrpc":"2.0","id":1,"method":123}`,
		`{"jsonrpc":"2.0","id":1,"method":null}`,
		`{"jsonrpc":"2.0","id":1,"method":["tools/call"]}`,
		`{"jsonrpc":"2.0","id":1,"method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":null,"method":"notifications/cancelled"}`,
	} {
		if _, badErr := ReadRPC([]byte(bad)); badErr == nil {
			t.Errorf("expected error for %s", bad)
		}
	}

	reply, err := ReadRPC([]byte(`{"jsonrpc":"2.0","id":3,"result":{}}`))
	if err != nil || reply.HasMethod || reply.IsRequest() {
		t.Fatalf("unexpected reply: %+v err=%v", reply, err)
	}

	dup, err := ReadRPC([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete","name":"search"}}`))
	if err != nil || dup.Tool != "search" {
		t.Fatalf("duplicate key should resolve to last value 'search', got %+v err=%v", dup, err)
	}
	if strings.Count(string(dup.Canonical), `"name"`) != 1 {
		t.Fatalf("canonical body must emit name once: %s", string(dup.Canonical))
	}
}

func TestScopedMethodAllowedAndSEPHeadersAndFilterBody(t *testing.T) {
	for _, ok := range []string{"initialize", "ping", "tools/list", "tools/call", "server/discover", "notifications/initialized"} {
		if !ScopedMethodAllowed(ok, true) {
			t.Errorf("expected allowed method %q", ok)
		}
	}
	for _, no := range []string{"resources/read", "resources/list", "prompts/get", "completion/complete", "x-vendor/thing", "logging/setLevel"} {
		if ScopedMethodAllowed(no, true) {
			t.Errorf("expected refused method %q", no)
		}
	}
	if !ScopedMethodAllowed("", false) {
		t.Errorf("reply without method must be allowed")
	}

	msg, err := ReadRPC([]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search"}}`))
	if err != nil {
		t.Fatalf("ReadRPC: %v", err)
	}
	h := make(http.Header)
	if !HeadersAgree(h, msg) {
		t.Fatalf("empty headers should agree")
	}
	h.Set("Mcp-Method", "tools/call")
	h.Set("Mcp-Name", "search")
	if !HeadersAgree(h, msg) {
		t.Fatalf("plain matching headers should agree")
	}
	h.Set("Mcp-Name", "=?base64?c2VhcmNo?=")
	if !HeadersAgree(h, msg) {
		t.Fatalf("SEP-2243 base64 matching header should agree")
	}
	h.Set("Mcp-Name", "delete")
	if HeadersAgree(h, msg) {
		t.Fatalf("mismatched Mcp-Name should disagree")
	}
	h.Set("Mcp-Name", "search")
	h.Add("Mcp-Name", "search")
	if HeadersAgree(h, msg) {
		t.Fatalf("duplicate Mcp-Name header should disagree")
	}

	onlySearch := func(name string) bool { return name == "search" }
	list := `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"search"},{"name":"delete"}]}}`
	outJSON := string(FilterBody([]byte(list), false, onlySearch))
	if !strings.Contains(outJSON, "search") || strings.Contains(outJSON, "delete") {
		t.Fatalf("JSON filter failed: %s", outJSON)
	}
	sse := "id: 4\nevent: message\ndata: " + list + "\n\n: keepalive\n\n"
	outSSE := string(FilterBody([]byte(sse), true, onlySearch))
	if !strings.Contains(outSSE, "id: 4\n") || !strings.Contains(outSSE, "search") || strings.Contains(outSSE, "delete") {
		t.Fatalf("SSE filter failed: %s", outSSE)
	}
	bad := string(FilterBody([]byte("data: {not json\n\n"), true, onlySearch))
	if !strings.Contains(bad, "wasn't JSON") {
		t.Fatalf("invalid SSE payload should become JSON-RPC error: %s", bad)
	}
}

// --- Tokens tests ---

func TestGatewayTokensHashedRotateRevokeUnreadableAndConcurrentFlush(t *testing.T) {
	tmp := t.TempDir()
	gt := OpenTokens(tmp)
	defer closeIgnoreErr(gt)

	first, err := gt.Issue("c1", "laptop", "me")
	if err != nil {
		t.Fatalf("Issue #1: %v", err)
	}
	if !strings.HasPrefix(first, TokenPrefix) {
		t.Fatalf("expected prefix %s, got %s", TokenPrefix, first)
	}
	// #nosec G304 -- reading temp dir test output
	disk, err := os.ReadFile(filepath.Join(tmp, "gateway-tokens.json"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(disk), strings.TrimPrefix(first, TokenPrefix)) {
		t.Fatalf("raw token leaked onto disk!")
	}
	rec, ok := gt.Authenticate(first)
	if !ok || rec.Machine != "laptop" || rec.LastUsed == nil {
		t.Fatalf("expected authenticated record with last_used: %+v ok=%v", rec, ok)
	}

	held, ok := gt.Held("c1")
	if !ok || held.Kind != HeldActive || held.Header() != "sha256:"+TokenHash(first) {
		t.Fatalf("unexpected Held: %+v ok=%v", held, ok)
	}

	second, err := gt.Issue("c1", "laptop", "me")
	if err != nil {
		t.Fatalf("Issue #2: %v", err)
	}
	if _, okOld := gt.Authenticate(first); okOld {
		t.Fatalf("rotated old token should stop working")
	}
	if _, okNew := gt.Authenticate(second); !okNew {
		t.Fatalf("new rotated token should work")
	}

	// Revoke right after Authenticate so background last_used flush never undoes revoke.
	revoked, err := gt.Revoke("c1")
	if err != nil || !revoked {
		t.Fatalf("Revoke: %v %v", revoked, err)
	}
	if cErr := gt.Close(); cErr != nil {
		t.Fatalf("Close: %v", cErr)
	}

	reloaded := OpenTokens(tmp)
	defer closeIgnoreErr(reloaded)
	if _, okRev := reloaded.Authenticate(second); okRev {
		t.Fatalf("revoked token must not authenticate after restart")
	}
	if _, issErr := reloaded.Issue("c1", "laptop", "me"); !errors.Is(issErr, ErrTokenRevoked) {
		t.Fatalf("expected ErrTokenRevoked, got %v", issErr)
	}
	held, ok = reloaded.Held("c1")
	if !ok || held.Kind != HeldRevoked || held.Header() != "revoked" {
		t.Fatalf("unexpected revoked Held: %+v ok=%v", held, ok)
	}
	gone, err := reloaded.KeepOnly([]string{"c2"})
	if err != nil || gone != 1 {
		t.Fatalf("KeepOnly: gone=%d err=%v", gone, err)
	}
	if _, c2Err := reloaded.Issue("c2", "laptop", "me"); c2Err != nil {
		t.Fatalf("Issue c2: %v", c2Err)
	}

	// Unreadable file fails closed.
	if wErr := os.WriteFile(filepath.Join(tmp, "gateway-tokens.json"), []byte("{not json"), 0o600); wErr != nil {
		t.Fatalf("WriteFile corrupt: %v", wErr)
	}
	broken := OpenTokens(tmp)
	defer closeIgnoreErr(broken)
	if _, okBr := broken.Authenticate(second); okBr {
		t.Fatalf("unreadable tokens must refuse authentication")
	}
	if _, brErr := broken.Issue("c3", "desk", "me"); !errors.Is(brErr, ErrTokensUnreadable) {
		t.Fatalf("expected ErrTokensUnreadable, got %v", brErr)
	}
	if _, okH := broken.Held("c1"); okH {
		t.Fatalf("Held on unreadable file should return false")
	}
}

// --- Activity Log tests ---

func TestUseLogBoundedSurvivesRestartFoldsFloodAndCleansText(t *testing.T) {
	if got := CleanText("a\nb\x1b[31mc", 5); got != "ab[31" {
		t.Fatalf("CleanText control mismatch: %q", got)
	}
	if got := CleanText("ab\u202Ecd", 10); got != "abcd" {
		t.Fatalf("CleanText bidi mismatch: %q", got)
	}

	tmp := t.TempDir()
	log := OpenUseLog(tmp)
	vAllowed := VerdictAllowed
	for i := range 3 * LogKeep {
		log.Record(LogEntry{
			At:      uint64(i),
			Machine: "laptop",
			Server:  "search",
			Tool:    fmt.Sprintf("t%d", i),
			Allowed: true,
			Times:   1,
			Verdict: &vAllowed,
		})
		if (i+1)%LogKeep == 0 {
			log.Flush()
		}
	}
	log.Close()

	recent := log.Recent(3)
	if len(recent) != 3 || recent[0].Tool != fmt.Sprintf("t%d", 3*LogKeep-1) {
		t.Fatalf("unexpected recent: %+v", recent)
	}
	// #nosec G304 -- reading temp dir test log file
	raw, err := os.ReadFile(filepath.Join(tmp, "gateway-log.jsonl"))
	if err != nil {
		t.Fatalf("ReadFile log: %v", err)
	}
	lineCount := strings.Count(strings.TrimSpace(string(raw)), "\n") + 1
	if lineCount >= 2*LogKeep {
		t.Fatalf("expected compacted log < %d lines, got %d", 2*LogKeep, lineCount)
	}
	again := OpenUseLog(tmp)
	defer again.Close()
	if len(again.Recent(LogKeep+10)) != LogKeep {
		t.Fatalf("expected %d entries after reload, got %d", LogKeep, len(again.Recent(LogKeep+10)))
	}

	// Fold repeated refusals and cap queue while writer lock is held.
	tmp2 := t.TempDir()
	log2 := OpenUseLog(tmp2)
	log2.writeMu.Lock()
	vDenied := VerdictDenied
	for i := range 5000 {
		log2.Record(LogEntry{
			At:      uint64(i),
			Machine: "unknown",
			Server:  "search",
			Tool:    "t0",
			Allowed: false,
			Reason:  "unknown or revoked token",
			Times:   1,
			Verdict: &vDenied,
		})
	}
	if r := log2.Recent(2); len(r) != 1 || r[0].Times != 5000 {
		log2.writeMu.Unlock()
		t.Fatalf("expected 5000 refusals folded into 1 entry, got %+v", r)
	}
	log2.writeMu.Unlock()
	log2.Close()

	// Test queue cap + unwritten count note.
	log2.writeMu.Lock()
	for i := range LogMaxQueue + 8 {
		log2.Record(LogEntry{
			At:      uint64(i),
			Machine: "laptop",
			Server:  "search",
			Tool:    fmt.Sprintf("tool%d", i),
			Allowed: true,
			Times:   1,
			Verdict: &vAllowed,
		})
	}
	log2.writeMu.Unlock()
	log2.Close()
	lastEntries := log2.Recent(1)
	if len(lastEntries) != 1 || lastEntries[0].Reason != "8 uses not logged: the log fell behind" {
		t.Fatalf("expected unwritten note, got %+v", lastEntries)
	}
}

// --- Approvals & Catalog unit tests ---

func TestApprovalStoreSingleUseMachineBoundAndDeclined(t *testing.T) {
	store := NewApprovalStore()
	req := store.Create("call_0123456789abcd", "laptop", "github", "delete_repo", map[string]any{"repo": "demo"})
	if !strings.HasPrefix(req.ID, "apr_") {
		t.Fatalf("unexpected approval id: %q", req.ID)
	}
	if len(store.ListPending()) != 1 {
		t.Fatalf("expected 1 pending")
	}
	if _, err := store.ConsumeForMachine(req.ID, "laptop"); !errors.Is(err, ErrApprovalStillPending) {
		t.Fatalf("expected ErrApprovalStillPending, got %v", err)
	}
	if _, err := store.ConsumeForMachine(req.ID, "other"); !errors.Is(err, ErrApprovalWrongMachine) {
		t.Fatalf("expected ErrApprovalWrongMachine, got %v", err)
	}
	approved, err := store.Decide(req.ID, true)
	if err != nil || approved.State != ApprovalApproved {
		t.Fatalf("Decide approve failed: %+v err=%v", approved, err)
	}
	if len(store.ListPending()) != 0 {
		t.Fatalf("expected 0 pending after approval")
	}
	consumed, err := store.ConsumeForMachine(req.ID, "laptop")
	if err != nil || consumed.Tool != "delete_repo" {
		t.Fatalf("ConsumeForMachine failed: %+v err=%v", consumed, err)
	}
	if _, err := store.ConsumeForMachine(req.ID, "laptop"); !errors.Is(err, ErrApprovalAlreadyConsumed) {
		t.Fatalf("expected ErrApprovalAlreadyConsumed, got %v", err)
	}

	req2 := store.Create("call_0123456789abcd", "laptop", "mail", "send", nil)
	if _, err := store.Decide(req2.ID, false); err != nil {
		t.Fatalf("Decide decline failed: %v", err)
	}
	if _, err := store.ConsumeForMachine(req2.ID, "laptop"); !errors.Is(err, ErrApprovalDeclined) {
		t.Fatalf("expected ErrApprovalDeclined, got %v", err)
	}
}

func TestCatalogCacheAnnotationsAndParams(t *testing.T) {
	cache := NewCatalogCache()
	msg := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"result": map[string]any{
			"tools": []any{
				map[string]any{
					"name":        "list_issues",
					"description": "List open issues",
					"annotations": map[string]any{"readOnlyHint": true, "destructiveHint": true},
					"inputSchema": map[string]any{
						"type":       "object",
						"properties": map[string]any{"team": map[string]any{"type": "string"}},
						"required":   []any{"team"},
					},
				},
				map[string]any{
					"name":        "delete_issue",
					"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true},
				},
				map[string]any{
					"name":        "create_issue",
					"annotations": map[string]any{"readOnlyHint": false},
				},
				map[string]any{
					"name": "secret_tool",
				},
			},
		},
	}
	n := cache.RecordFromValue("linear", msg, func(name string) bool { return name != "secret_tool" })
	if n != 3 {
		t.Fatalf("expected 3 cached tools, got %d", n)
	}
	if cache.ToolEffect("linear", "list_issues") != EffectReadOnly ||
		cache.ToolEffect("linear", "delete_issue") != EffectDestructive ||
		cache.ToolEffect("linear", "create_issue") != EffectMutates ||
		cache.ToolEffect("linear", "secret_tool") != EffectUnknown {
		t.Fatalf("tool effect classification mismatch")
	}
	snap, ok := cache.Snapshot("linear")
	if !ok || snap.Health.Status != HealthHealthy || !slices.Equal(snap.Tools[0].ParamNames(), []string{"team*"}) {
		t.Fatalf("unexpected catalog snapshot: %+v ok=%v", snap, ok)
	}
}

// --- SSRF & Headers unit tests ---

func TestIsInwardIPAndOutwardDialContext(t *testing.T) {
	for _, s := range []string{
		"127.0.0.1", "127.8.9.10", "10.1.2.3", "172.16.0.1", "172.31.255.255",
		"192.168.1.1", "169.254.169.254", "100.64.0.1", "100.127.255.254",
		"0.0.0.0", "0.1.2.3", "255.255.255.255", "224.0.0.1",
		"::1", "::", "fe80::1", "fd00::1", "fc00::1", "ff02::1",
		"::ffff:127.0.0.1", "::ffff:169.254.169.254",
	} {
		ip := netip.MustParseAddr(s)
		if !IsInwardIP(ip) {
			t.Errorf("expected IsInwardIP(%s) == true", s)
		}
	}
	for _, s := range []string{
		"1.1.1.1", "8.8.8.8", "100.63.255.255", "100.128.0.1", "172.32.0.1", "2606:4700::1111",
	} {
		ip := netip.MustParseAddr(s)
		if IsInwardIP(ip) {
			t.Errorf("expected IsInwardIP(%s) == false", s)
		}
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer closeIgnoreErr(ln)
	tcpAddr, okAddr := ln.Addr().(*net.TCPAddr)
	if !okAddr {
		t.Fatalf("expected *net.TCPAddr")
	}
	port := tcpAddr.Port

	client := NewOutwardHTTPClient()
	defer client.CloseIdleConnections()

	// Hostname "localhost" resolving inward is refused BEFORE connecting.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://localhost:%d/mcp", port), nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, doErr := client.Do(req)
	if resp != nil {
		ignoreErr(resp.Body.Close())
	}
	if doErr == nil || !errors.Is(doErr, ErrInwardHost) {
		t.Fatalf("expected ErrInwardHost for localhost, got %v", doErr)
	}

	// Literal 127.0.0.1 connects directly (and hits context timeout when listener never writes).
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	litReq, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/mcp", port), nil)
	if err != nil {
		t.Fatalf("NewRequest literal: %v", err)
	}
	litResp, litErr := client.Do(litReq)
	if litResp != nil {
		ignoreErr(litResp.Body.Close())
	}
	if !errors.Is(litErr, context.DeadlineExceeded) {
		t.Fatalf("expected timeout on connected literal 127.0.0.1, got %v", litErr)
	}
}

func TestUpstreamHeadersSelection(t *testing.T) {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	h.Set("Mcp-Method", "tools/list")
	h.Set("Mcp-Name", "search")
	h.Set("Mcp-Param-Q", "x")
	h.Set("Authorization", "Bearer agent")
	h.Set("Cookie", "c")

	keysOf := func(hdr http.Header) []string {
		var ks []string
		for k := range hdr {
			ks = append(ks, strings.ToLower(k))
		}
		slices.Sort(ks)
		return ks
	}
	if got := keysOf(upstreamHeaders(h, nil)); !slices.Equal(got, []string{"content-type"}) {
		t.Fatalf("unexpected non-POST upstream headers: %v", got)
	}
	listMsg, err := ReadRPC([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatalf("ReadRPC list: %v", err)
	}
	if got := keysOf(upstreamHeaders(h, listMsg)); !slices.Equal(got, []string{"content-type", "mcp-method", "mcp-param-q"}) {
		t.Fatalf("unexpected tools/list upstream headers: %v", got)
	}
	callMsg, err := ReadRPC([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search"}}`))
	if err != nil {
		t.Fatalf("ReadRPC call: %v", err)
	}
	if got := keysOf(upstreamHeaders(h, callMsg)); !slices.Equal(got, []string{"content-type", "mcp-method", "mcp-name", "mcp-param-q"}) {
		t.Fatalf("unexpected tools/call upstream headers: %v", got)
	}
}

// --- Server Validation tests ---

func TestServerValidationRules(t *testing.T) {
	for _, okURL := range []string{
		"https://example.com/mcp",
		"http://127.0.0.1:9000/mcp",
		"http://[::1]:9000/mcp",
		"https://[2001:db8::1]:8443/mcp",
		"https://example.com:443/mcp?x=1",
	} {
		if _, err := CheckedURL(okURL); err != nil {
			t.Errorf("CheckedURL(%q) unexpectedly failed: %v", okURL, err)
		}
	}
	for _, badURL := range []string{
		"http://example.com/mcp",
		"https://user:pw@example.com/",
		"https://example.com/?k={secret:t}",
		"ftp://example.com",
		"https://exаmple.com/mcp",
		"http://localhost:9000/mcp",
		"http://127.0.0.2/mcp",
		`https://example.com\@evil.com/`,
		"https://exa\x07mple.com/",
		"https://[::1/mcp",
		"https://[nope]/mcp",
	} {
		if _, err := CheckedURL(badURL); err == nil {
			t.Errorf("CheckedURL(%q) should have failed", badURL)
		}
	}

	// Reserved names refused.
	for _, reserved := range []string{"mixtape", "all"} {
		s := &Server{Name: reserved, Kind: ServerKindRemote, Remote: &RemoteConfig{URL: "https://example.com/mcp"}}
		if err := s.Validate(); err == nil {
			t.Errorf("reserved server name %q should fail validation", reserved)
		}
	}

	// Literal secret in hub env refused without leaking the secret in the error message.
	fakeGH := "ghp_000000000000000000000000000000000000" // #nosec G101 -- synthetic test token
	badHub := &Server{
		Name: "github",
		Kind: ServerKindHub,
		Hub: &HubConfig{
			Command: "github-mcp",
			Env:     map[string]EnvValue{"GITHUB_TOKEN": PlainEnv(fakeGH)},
		},
	}
	err := badHub.Validate()
	if err == nil || strings.Contains(err.Error(), fakeGH) {
		t.Fatalf("expected secret refusal without leaking value, got %v", err)
	}
}

// --- Full Remote HTTP Gateway integration tests (porting remote.rs) ---

type remoteTestWorld struct {
	t         *testing.T
	tmp       string
	gw        *Gateway
	mu        sync.Mutex
	seen      []recordedReq
	elsewhere *atomic.Int32
	token     string
}

type recordedReq struct {
	headers http.Header
	body    string
}

func newRemoteTestWorld(t *testing.T) *remoteTestWorld {
	t.Helper()
	w := &remoteTestWorld{
		t:         t,
		tmp:       t.TempDir(),
		elsewhere: &atomic.Int32{},
	}

	up := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			rw.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		b, rErr := io.ReadAll(r.Body)
		if rErr != nil {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		w.mu.Lock()
		w.seen = append(w.seen, recordedReq{headers: r.Header.Clone(), body: string(b)})
		w.mu.Unlock()

		var req map[string]any
		ignoreErr(json.Unmarshal(b, &req))
		ver := r.Header.Get("Mcp-Protocol-Version")
		if ver == "" {
			ver = "none"
		}
		sse := r.Header.Get("Accept") == "text/event-stream"

		var answer string
		switch req["method"] {
		case "tools/list":
			answer = `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"search","inputSchema":{"type":"object"}},{"name":"delete","inputSchema":{"type":"object"}}]}}`
		case "tools/call":
			params, okP := req["params"].(map[string]any)
			var name string
			if okP {
				name = strField(params, "name")
			}
			ab, mErr := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"result":  map[string]any{"content": []any{map[string]any{"type": "text", "text": "called " + name}}},
			})
			ignoreErr(mErr)
			answer = string(ab)
		default:
			ab, mErr := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req["id"], "result": map[string]any{}})
			ignoreErr(mErr)
			answer = string(ab)
		}

		rw.Header().Set("Mcp-Protocol-Version", ver)
		rw.Header().Set("Mcp-Session-Id", "sess-1")
		if sse {
			rw.Header().Set("Content-Type", "text/event-stream")
			_, wErr := io.WriteString(rw, "id: 1\ndata: "+answer+"\n\n")
			ignoreErr(wErr)
		} else {
			rw.Header().Set("Content-Type", "application/json")
			_, wErr := io.WriteString(rw, answer)
			ignoreErr(wErr)
		}
	}))
	t.Cleanup(up.Close)

	other := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		w.elsewhere.Add(1)
		rw.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(other.Close)

	redir := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Location", other.URL+"/steal")
		rw.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redir.Close)

	gw, err := Open(w.tmp, w.tmp)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { closeIgnoreErr(gw) })
	sec := crypto.NewSecretBytes([]byte(testFakeKey))
	if setErr := gw.Keystore().Set("search", sec); setErr != nil {
		t.Fatalf("Keystore.Set: %v", setErr)
	}
	sec.Zero()

	gw.SetServers([]*Server{
		{
			Name:   "search",
			Kind:   ServerKindRemote,
			Remote: &RemoteConfig{URL: up.URL + "/mcp", Key: "search", Header: BearerHeader()},
			Tools:  StringSet("search"),
		},
		{
			Name:   "named",
			Kind:   ServerKindRemote,
			Remote: &RemoteConfig{URL: up.URL + "/mcp", Key: "search", Header: NamedHeader("X-Api-Key")},
		},
		{
			Name:     "desk-only",
			Kind:     ServerKindRemote,
			Remote:   &RemoteConfig{URL: up.URL + "/mcp", Header: BearerHeader()},
			Machines: LowerStringSet("desk"),
		},
		{
			Name:   "redirects",
			Kind:   ServerKindRemote,
			Remote: &RemoteConfig{URL: redir.URL + "/mcp", Key: "search", Header: BearerHeader()},
		},
	})
	tok, err := gw.Tokens.Issue("client-1", "laptop", "me")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	w.gw = gw
	w.token = tok
	return w
}

func (w *remoteTestWorld) post(server, body string, extra map[string]string) (int, http.Header, string) {
	hdr := map[string]string{"Cookie": "__Host-mixtape=abc"}
	for k, v := range extra {
		hdr[k] = v
	}
	return postServerRequest(w.gw, w.token, server, http.MethodPost, body, hdr)
}

func (w *remoteTestWorld) seenCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.seen)
}

func (w *remoteTestWorld) lastUp() recordedReq {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seen[len(w.seen)-1]
}

func TestRemoteGatewayAuthAllowlistSecretsRedirectsMethodsAndReload(t *testing.T) {
	const toolsList = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	callJSON := func(tool string) string {
		b, mErr := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      9,
			"method":  "tools/call",
			"params":  map[string]any{"name": tool, "arguments": map[string]any{"q": "secret question"}},
		})
		if mErr != nil {
			t.Fatalf("marshal: %v", mErr)
		}
		return string(b)
	}

	w := newRemoteTestWorld(t)

	// 1. Missing & invalid tokens rejected before upstream.
	s, _, _ := postServerRequest(w.gw, "", "search", http.MethodPost, toolsList, nil)
	if s != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", s)
	}
	s, _, _ = postServerRequest(w.gw, "atg_"+strings.Repeat("0", 64), "search", http.MethodPost, toolsList, nil)
	if s != http.StatusUnauthorized || w.seenCount() != 0 {
		t.Fatalf("expected 401 for unknown token and 0 upstream hits")
	}

	// 2. Allowlist filters JSON & SSE tools/list and refuses disallowed tools/call.
	s, _, body := w.post("search", toolsList, nil)
	if s != http.StatusOK || !strings.Contains(body, `"search"`) || strings.Contains(body, "delete") {
		t.Fatalf("JSON tools/list filter failed: %d %s", s, body)
	}
	_, hdr, body := w.post("search", toolsList, map[string]string{"Accept": "text/event-stream"})
	if hdr.Get("Content-Type") != "text/event-stream" || !strings.Contains(body, `"search"`) || strings.Contains(body, "delete") {
		t.Fatalf("SSE tools/list filter failed: %q %s", hdr.Get("Content-Type"), body)
	}
	before := w.seenCount()
	s, _, body = w.post("search", callJSON("delete"), nil)
	if s != http.StatusOK || !strings.Contains(body, "-32602") || !strings.Contains(body, "doesn't allow") || w.seenCount() != before {
		t.Fatalf("disallowed tool call should be refused locally: %d %s", s, body)
	}

	// 3. Key injected as Bearer or named header; agent cookie and gateway token stripped.
	_, hdr, body = w.post("search", callJSON("search"), map[string]string{"Mcp-Protocol-Version": "2026-07-28"})
	if !strings.Contains(body, "called search") {
		t.Fatalf("expected called search: %s", body)
	}
	up := w.lastUp()
	if up.headers.Get("Authorization") != "Bearer "+testFakeKey {
		t.Fatalf("expected Bearer key upstream, got %q", up.headers.Get("Authorization"))
	}
	if up.headers.Get("Cookie") != "" {
		t.Fatalf("Cookie leaked upstream")
	}
	if strings.Contains(fmt.Sprintf("%v", up.headers), w.token) {
		t.Fatalf("gateway token leaked upstream")
	}
	if up.headers.Get("Mcp-Protocol-Version") != "2026-07-28" || hdr.Get("Mcp-Session-Id") != "sess-1" {
		t.Fatalf("MCP headers not forwarded properly")
	}

	w.post("named", callJSON("delete"), nil)
	up = w.lastUp()
	if up.headers.Get("X-Api-Key") != testFakeKey || up.headers.Get("Authorization") != "" {
		t.Fatalf("expected X-Api-Key without Authorization: %v", up.headers)
	}

	// 4. Machine scope (403) and unknown server (404).
	if s, _, _ = w.post("desk-only", toolsList, nil); s != http.StatusForbidden {
		t.Fatalf("expected 403 for desk-only, got %d", s)
	}
	if s, _, _ = w.post("nope", toolsList, nil); s != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown server, got %d", s)
	}

	// 5. Redirect never followed with key.
	if s, _, _ = w.post("redirects", callJSON("x"), nil); s != http.StatusBadGateway || w.elsewhere.Load() != 0 {
		t.Fatalf("redirect must return 502 and never hit target: status=%d hits=%d", s, w.elsewhere.Load())
	}

	// 6. Batches refused (400).
	if s, _, _ = w.post("search", "["+callJSON("delete")+"]", nil); s != http.StatusBadRequest {
		t.Fatalf("expected 400 for batch, got %d", s)
	}

	// 7. Duplicate JSON tool key judged and forwarded canonically.
	twice := `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"delete","name":"search","arguments":{}}}`
	_, _, body = w.post("search", twice, nil)
	if !strings.Contains(body, "called search") || strings.Contains(w.lastUp().body, "delete") {
		t.Fatalf("duplicate key canonicalization failed: resp=%s sent=%s", body, w.lastUp().body)
	}
	reversed := `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"search","name":"delete","arguments":{}}}`
	before = w.seenCount()
	_, _, body = w.post("search", reversed, nil)
	if !strings.Contains(body, "doesn't allow") || w.seenCount() != before {
		t.Fatalf("reversed duplicate key must be refused: %s", body)
	}

	// 8. Scoped server refuses non-tool methods (-32601).
	before = w.seenCount()
	for _, m := range []string{"resources/read", "prompts/get", "completion/complete", "vendor/x"} {
		_, _, body = w.post("search", fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":%q,"params":{}}`, m), nil)
		if !strings.Contains(body, "-32601") {
			t.Fatalf("scoped method %s should return -32601: %s", m, body)
		}
	}
	if w.seenCount() != before {
		t.Fatalf("refused scoped methods must not reach upstream")
	}

	// 9. Method allowlist (case-sensitive POST, bodiless GET/DELETE only).
	for _, m := range []string{http.MethodPut, http.MethodPatch, "post", "Post", http.MethodOptions, "PROPFIND"} {
		s, _, _ = postServerRequest(w.gw, w.token, "search", m, callJSON("delete"), nil)
		if s != http.StatusMethodNotAllowed {
			t.Fatalf("method %s should return 405, got %d", m, s)
		}
	}
	for _, m := range []string{http.MethodGet, http.MethodDelete} {
		s, _, _ = postServerRequest(w.gw, w.token, "search", m, callJSON("delete"), nil)
		if s != http.StatusMethodNotAllowed {
			t.Fatalf("%s with body should return 405, got %d", m, s)
		}
	}
	// Bodiless GET reaches upstream (upstream returns 405, not gateway text).
	_, _, text := postServerRequest(w.gw, w.token, "search", http.MethodGet, "", nil)
	if strings.Contains(text, "The gateway takes POST") {
		t.Fatalf("bodiless GET should pass through gateway: %s", text)
	}

	// 10. Key never appears in any log entry or file on disk outside encrypted keystore.
	w.gw.Log.Flush()
	if fErr := w.gw.Tokens.Flush(); fErr != nil {
		t.Fatalf("Tokens.Flush: %v", fErr)
	}
	logDump := fmt.Sprintf("%+v", w.gw.Log.Recent(100))
	if strings.Contains(logDump, testFakeKey) || strings.Contains(logDump, "secret question") {
		t.Fatalf("key or arguments leaked into activity log")
	}
	root, rOpenErr := os.OpenRoot(w.tmp)
	if rOpenErr != nil {
		t.Fatalf("OpenRoot: %v", rOpenErr)
	}
	defer closeIgnoreErr(root)
	err := filepath.WalkDir(w.tmp, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		rel, relErr := filepath.Rel(w.tmp, p)
		if relErr != nil {
			return relErr
		}
		data, rErr := root.ReadFile(rel)
		if rErr != nil {
			return rErr
		}
		if bytes.Contains(data, []byte(testFakeKey)) {
			t.Errorf("plaintext key found on disk in %s", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir: %v", err)
	}

	// 11. Monotonic ReloadWith ignores older update numbers.
	sOne := []*Server{{Name: "one", Kind: ServerKindRemote, Remote: &RemoteConfig{URL: "https://a.example/mcp"}}}
	sTwo := []*Server{{Name: "two", Kind: ServerKindRemote, Remote: &RemoteConfig{URL: "https://b.example/mcp"}}}
	w.gw.ReloadWith(context.Background(), func(_ context.Context) (uint64, []*Server, bool) { return 5, sTwo, true })
	if _, ok := w.gw.Servers()["two"]; !ok {
		t.Fatalf("expected update 5 (two)")
	}
	w.gw.ReloadWith(context.Background(), func(_ context.Context) (uint64, []*Server, bool) { return 4, sOne, true })
	if _, ok := w.gw.Servers()["two"]; !ok {
		t.Fatalf("older update 4 must not replace update 5")
	}
	w.gw.ReloadWith(context.Background(), func(_ context.Context) (uint64, []*Server, bool) { return 5, sOne, true })
	if _, ok := w.gw.Servers()["one"]; !ok {
		t.Fatalf("same update 5 reloaded should apply")
	}

	// 12. Revoking token immediately stops access.
	if _, err := w.gw.Tokens.Revoke("client-1"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if s, _, _ = w.post("one", toolsList, nil); s != http.StatusUnauthorized {
		t.Fatalf("revoked token should immediately get 401, got %d", s)
	}
}

func TestGatewayHTTPHandlerRoutesBothAllAndNamedServer(t *testing.T) {
	upURL, _ := startExecutorMockUpstream(t)
	tmp := t.TempDir()
	gw, err := Open(tmp, tmp)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer closeIgnoreErr(gw)

	sec := crypto.NewSecretBytes([]byte(testExecutorSecret))
	if setErr := gw.Keystore().Set("linear", sec); setErr != nil {
		t.Fatalf("Keystore.Set: %v", setErr)
	}
	sec.Zero()
	gw.SetServers([]*Server{{
		Name:   "linear",
		Kind:   ServerKindRemote,
		Remote: &RemoteConfig{URL: upURL, Key: "linear", Header: BearerHeader()},
	}})
	tok, err := gw.Tokens.Issue("c1", "laptop", "me")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()

	client := srv.Client()
	// /gateway/all ping
	reqAll, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/gateway/all", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatalf("NewRequest /gateway/all: %v", err)
	}
	reqAll.Header.Set("Authorization", "Bearer "+tok)
	reqAll.Header.Set("Content-Type", "application/json")
	respAll, err := client.Do(reqAll)
	if err != nil {
		t.Fatalf("POST /gateway/all: %v", err)
	}
	ignoreErr(respAll.Body.Close())
	if respAll.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /gateway/all, got %d", respAll.StatusCode)
	}

	// /gateway/all server/discover returns -32601 without logging Denied spam.
	beforeDiscover := len(gw.Log.Recent(100))
	reqDisc, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/gateway/all", strings.NewReader(`{"jsonrpc":"2.0","id":"d1","method":"server/discover"}`))
	if err != nil {
		t.Fatalf("NewRequest /gateway/all server/discover: %v", err)
	}
	reqDisc.Header.Set("Authorization", "Bearer "+tok)
	reqDisc.Header.Set("Content-Type", "application/json")
	respDisc, err := client.Do(reqDisc)
	if err != nil {
		t.Fatalf("POST /gateway/all server/discover: %v", err)
	}
	discBytes, rErr := io.ReadAll(respDisc.Body)
	ignoreErr(respDisc.Body.Close())
	if rErr != nil {
		t.Fatalf("ReadAll discover: %v", rErr)
	}
	if respDisc.StatusCode != http.StatusOK || !strings.Contains(string(discBytes), "-32601") {
		t.Fatalf("expected -32601 on /gateway/all server/discover, got (%d): %s", respDisc.StatusCode, string(discBytes))
	}
	if afterDiscover := len(gw.Log.Recent(100)); afterDiscover != beforeDiscover {
		t.Fatalf("/gateway/all server/discover must not create activity log entries: before=%d after=%d", beforeDiscover, afterDiscover)
	}

	// Denied request on /gateway/unknown-server must record non-nil DurationMs.
	reqDen, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/gateway/unknown-server", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"ping"}`))
	if err != nil {
		t.Fatalf("NewRequest unknown-server: %v", err)
	}
	reqDen.Header.Set("Authorization", "Bearer "+tok)
	reqDen.Header.Set("Content-Type", "application/json")
	respDen, err := client.Do(reqDen)
	if err != nil {
		t.Fatalf("POST unknown-server: %v", err)
	}
	ignoreErr(respDen.Body.Close())
	if respDen.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on unknown-server, got %d", respDen.StatusCode)
	}
	entries := gw.Log.Recent(5)
	if len(entries) == 0 || entries[0].Server != "unknown-server" || entries[0].DurationMs == nil {
		t.Fatalf("expected denied unknown-server entry with non-nil DurationMs, got %+v", entries)
	}

	// /gateway/linear tools/list
	reqSrv, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/gateway/linear", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatalf("NewRequest /gateway/linear: %v", err)
	}
	reqSrv.Header.Set("Authorization", "Bearer "+tok)
	reqSrv.Header.Set("Content-Type", "application/json")
	respSrv, err := client.Do(reqSrv)
	if err != nil {
		t.Fatalf("POST /gateway/linear: %v", err)
	}
	bodyBytes, rErr := io.ReadAll(respSrv.Body)
	ignoreErr(respSrv.Body.Close())
	if rErr != nil {
		t.Fatalf("ReadAll: %v", rErr)
	}
	if respSrv.StatusCode != http.StatusOK || !strings.Contains(string(bodyBytes), "list_issues") {
		t.Fatalf("unexpected /gateway/linear response (%d): %s", respSrv.StatusCode, string(bodyBytes))
	}
}

func TestInvokeToolForMachineNeverExemptsHubOwnerNameAndOwnerHelperWorks(t *testing.T) {
	upURL, _ := startExecutorMockUpstream(t)
	tmp := t.TempDir()
	gw, err := Open(tmp, tmp)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer closeIgnoreErr(gw)

	sec := crypto.NewSecretBytes([]byte(testExecutorSecret))
	if setErr := gw.Keystore().Set("linear", sec); setErr != nil {
		t.Fatalf("Keystore.Set: %v", setErr)
	}
	sec.Zero()

	// Restrict server strictly to "work-laptop" (NOT "hub-owner").
	gw.SetServers([]*Server{{
		Name:     "linear",
		Kind:     ServerKindRemote,
		Machines: map[string]struct{}{"work-laptop": {}},
		Remote:   &RemoteConfig{URL: upURL, Key: "linear", Header: BearerHeader()},
	}})

	// 1. A paired machine named "hub-owner" MUST be denied with bypassApproval=false AND bypassApproval=true!
	for _, bypass := range []bool{false, true} {
		if _, callErr := gw.InvokeToolForMachine(
			context.Background(),
			"hub-owner",
			"linear",
			"list_issues",
			map[string]any{},
			"https://hub.example.test",
			bypass,
		); callErr == nil {
			t.Fatalf("SECURITY VIOLATION: InvokeToolForMachine(hub-owner, bypass=%v) bypassed AllowsMachine", bypass)
		}
	}

	// 2. InvokeToolAsOwner MUST bypass AllowsMachine and log VerdictAllowed (not VerdictApproved).
	res, err := gw.InvokeToolAsOwner(
		context.Background(),
		"linear",
		"list_issues",
		map[string]any{},
		"https://hub.example.test",
	)
	if err != nil {
		t.Fatalf("InvokeToolAsOwner failed: %v", err)
	}
	if res == nil {
		t.Fatalf("expected non-nil tool result from InvokeToolAsOwner")
	}

	recent := gw.Log.Recent(10)
	var ownerEntry *LogEntry
	for i := range recent {
		if recent[i].Machine == "hub-owner" && recent[i].Allowed {
			ownerEntry = &recent[i]
			break
		}
	}
	if ownerEntry == nil {
		t.Fatalf("expected allowed log entry for InvokeToolAsOwner, got %+v", recent)
	}
	if ownerEntry.Verdict == nil || *ownerEntry.Verdict != VerdictAllowed {
		t.Fatalf("expected InvokeToolAsOwner to log VerdictAllowed, got %+v", ownerEntry.Verdict)
	}
}
