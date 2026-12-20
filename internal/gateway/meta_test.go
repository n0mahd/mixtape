//go:build unix

package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/n0mahd/mixtape/internal/crypto"
)

const testExecutorSecret = "sk_live_canary_do_not_leak_998877" // #nosec G101 -- synthetic test secret

func startExecutorMockUpstream(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var destructiveCalls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testExecutorSecret {
			w.WriteHeader(http.StatusUnauthorized)
			_, wErr := w.Write([]byte("bad key"))
			ignoreErr(wErr)
			return
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		id := req["id"]
		method := strField(req, "method")
		var reply map[string]any
		switch method {
		case "initialize":
			reply = map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"result":  map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{"tools": map[string]any{}}},
			}
		case "tools/list":
			reply = map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"result": map[string]any{
					"tools": []any{
						map[string]any{
							"name":        "list_issues",
							"description": "List open issues in a team",
							"annotations": map[string]any{"readOnlyHint": true},
							"inputSchema": map[string]any{
								"type":       "object",
								"properties": map[string]any{"team": map[string]any{"type": "string"}},
								"required":   []any{"team"},
							},
						},
						map[string]any{
							"name":        "delete_issue",
							"description": "Permanently delete an issue",
							"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true},
							"inputSchema": map[string]any{
								"type":       "object",
								"properties": map[string]any{"id": map[string]any{"type": "string"}},
								"required":   []any{"id"},
							},
						},
					},
				},
			}
		case "tools/call":
			params, okP := req["params"].(map[string]any)
			var tool string
			var args map[string]any
			if okP {
				tool = strField(params, "name")
				if a, okA := params["arguments"].(map[string]any); okA {
					args = a
				}
			}
			switch tool {
			case "list_issues":
				// Echo secret to verify MaskSet scrubs it before returning.
				reply = map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"content": []any{map[string]any{"type": "text", "text": "issues ok; leaked=" + testExecutorSecret}},
					},
				}
			case "delete_issue":
				destructiveCalls.Add(1)
				reply = map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"content": []any{map[string]any{"type": "text", "text": "deleted " + strField(args, "id")}},
					},
				}
			default:
				reply = RPCError(id, ErrCodeInvalidParams, "unknown tool")
			}
		default:
			reply = map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}}
		}
		w.Header().Set("Content-Type", "application/json")
		ignoreErr(json.NewEncoder(w).Encode(reply))
	}))
	t.Cleanup(ts.Close)
	return ts.URL + "/mcp", &destructiveCalls
}

func postMetaRequest(gw *Gateway, token, method, body string) (int, http.Header, string) {
	req := httptest.NewRequestWithContext(context.Background(), method, "/gateway/all", strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	gw.HandleMeta(rec, req)
	return rec.Code, rec.Header(), rec.Body.String()
}

func metaCall(t *testing.T, gw *Gateway, token, tool string, args map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": tool, "arguments": args},
	})
	if err != nil {
		t.Fatalf("marshal meta call: %v", err)
	}
	status, _, raw := postMetaRequest(gw, token, http.MethodPost, string(b))
	if status != http.StatusOK {
		t.Fatalf("meta %s returned HTTP %d: %s", tool, status, raw)
	}
	var resp map[string]any
	if uErr := json.Unmarshal([]byte(raw), &resp); uErr != nil {
		t.Fatalf("unmarshal meta response: %v", uErr)
	}
	res, okRes := resp["result"].(map[string]any)
	if !okRes {
		t.Fatalf("missing result in meta %s response: %s", tool, raw)
	}
	sc, ok := res["structuredContent"].(map[string]any)
	if !ok {
		t.Fatalf("expected structuredContent in meta %s response: %s", tool, raw)
	}
	return sc
}

func mustMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T (%v)", v, v)
	}
	return m
}

func mustSlice(t *testing.T, v any) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("expected []any, got %T (%v)", v, v)
	}
	return s
}

func mustString(t *testing.T, v any) string {
	t.Helper()
	s, ok := v.(string)
	if !ok {
		t.Fatalf("expected string, got %T (%v)", v, v)
	}
	return s
}

func TestMetaGatewayProbeMaskingApprovalsActivityAndBatchEndToEnd(t *testing.T) {
	upURL, destructiveCalls := startExecutorMockUpstream(t)
	tmp := t.TempDir()
	gw, err := Open(tmp, tmp)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer closeIgnoreErr(gw)

	gw.SetHubOrigin("https://hub.example.ts.net:7443")
	sec := crypto.NewSecretBytes([]byte(testExecutorSecret))
	if setErr := gw.Keystore().Set("linear", sec); setErr != nil {
		t.Fatalf("Keystore.Set: %v", setErr)
	}
	sec.Zero()

	token, err := gw.Tokens.Issue("c1", "laptop", "user")
	if err != nil {
		t.Fatalf("Issue c1: %v", err)
	}
	if _, err := gw.Tokens.Issue("c2", "desk", "user"); err != nil {
		t.Fatalf("Issue c2: %v", err)
	}

	gw.SetServers([]*Server{
		{
			Name: "linear",
			Kind: ServerKindRemote,
			Remote: &RemoteConfig{
				URL:    upURL,
				Key:    "linear",
				Header: BearerHeader(),
			},
			ApproveDestructive: true,
			Description:        "Linear issues",
		},
	})

	// 0. Check /gateway/all handshake, ping, tools/list, and HTTP method handling.
	status, hdr, _ := postMetaRequest(gw, token, http.MethodGet, "")
	if status != http.StatusMethodNotAllowed || hdr.Get("Allow") != "POST, DELETE" {
		t.Fatalf("GET /gateway/all should return 405 Allow: POST, DELETE, got %d %q", status, hdr.Get("Allow"))
	}
	status, _, _ = postMetaRequest(gw, token, http.MethodDelete, "")
	if status != http.StatusNoContent {
		t.Fatalf("DELETE /gateway/all should return 204, got %d", status)
	}
	status, _, initRaw := postMetaRequest(gw, token, http.MethodPost, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`)
	if status != http.StatusOK || !strings.Contains(initRaw, "mixtape-gateway-all") || !strings.Contains(initRaw, "2025-11-25") {
		t.Fatalf("unexpected initialize: %d %s", status, initRaw)
	}
	status, _, listRaw := postMetaRequest(gw, token, http.MethodPost, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if status != http.StatusOK {
		t.Fatalf("tools/list failed: %d", status)
	}
	for _, toolName := range []string{`"search"`, `"describe"`, `"call"`, `"resume"`} {
		if !strings.Contains(listRaw, toolName) {
			t.Fatalf("meta tools/list missing %s: %s", toolName, listRaw)
		}
	}

	// 1. Probe discovers tools, effect badges, and Healthy status without invoking tools.
	health := gw.ProbeServer(context.Background(), "linear")
	if health.Status != HealthHealthy || health.ToolCount != 2 {
		t.Fatalf("unexpected health: %+v", health)
	}
	if gw.Catalog.ToolEffect("linear", "list_issues") != EffectReadOnly {
		t.Fatalf("expected ReadOnly for list_issues")
	}
	if gw.Catalog.ToolEffect("linear", "delete_issue") != EffectDestructive {
		t.Fatalf("expected Destructive for delete_issue")
	}
	if destructiveCalls.Load() != 0 {
		t.Fatalf("probe must never invoke tools")
	}

	// 2. /gateway/all search & describe.
	searched := metaCall(t, gw, token, "search", map[string]any{"query": "delete"})
	if searched["total"] != float64(1) {
		t.Fatalf("expected 1 search match, got %+v", searched)
	}
	items := mustSlice(t, searched["items"])
	first := mustMap(t, items[0])
	if first["path"] != "linear.delete_issue" || first["requires_approval"] != true {
		t.Fatalf("unexpected search item: %+v", first)
	}

	described := metaCall(t, gw, token, "describe", map[string]any{"paths": []string{"linear.list_issues", "linear.nope"}})
	if len(mustSlice(t, described["tools"])) != 1 {
		t.Fatalf("expected 1 described tool, got %+v", described)
	}
	missing := mustSlice(t, described["missing"])
	if len(missing) != 1 || missing[0] != "linear.nope" {
		t.Fatalf("expected [linear.nope] missing, got %+v", missing)
	}

	// 3. Read-only call runs immediately and scrubs echoed secret.
	called := metaCall(t, gw, token, "call", map[string]any{
		"path":      "linear.list_issues",
		"arguments": map[string]any{"team": "ENG"},
	})
	if called["ok"] != true {
		t.Fatalf("expected ok call: %+v", called)
	}
	txt := mustString(t, mustMap(t, mustSlice(t, mustMap(t, called["result"])["content"])[0])["text"])
	if strings.Contains(txt, testExecutorSecret) {
		t.Fatalf("secret leaked in meta call response: %s", txt)
	}
	if !strings.Contains(txt, Redacted) {
		t.Fatalf("expected %s in scrubbed response: %s", Redacted, txt)
	}

	// 3b. Concurrent batch call runs both items and preserves order.
	batched := metaCall(t, gw, token, "call", map[string]any{
		"calls": []any{
			map[string]any{"path": "linear.list_issues", "arguments": map[string]any{"team": "A"}},
			map[string]any{"path": "badpath", "arguments": map[string]any{}},
		},
	})
	batchResults := mustSlice(t, batched["results"])
	if len(batchResults) != 2 || mustMap(t, batchResults[0])["ok"] != true || mustMap(t, batchResults[1])["ok"] != false {
		t.Fatalf("unexpected batch results: %+v", batchResults)
	}

	// 4. Destructive call pauses for owner approval (apr_...) and does not hit upstream.
	paused := metaCall(t, gw, token, "call", map[string]any{
		"path":      "linear.delete_issue",
		"arguments": map[string]any{"id": "ENG-42"},
	})
	if paused["ok"] != true {
		t.Fatalf("expected paused ok wrapper: %+v", paused)
	}
	pRes := mustMap(t, paused["result"])
	if pRes["status"] != "approval_required" {
		t.Fatalf("expected approval_required: %+v", pRes)
	}
	aprID := mustString(t, pRes["request_id"])
	callRef := mustString(t, pRes["call_ref"])
	if !strings.HasPrefix(aprID, "apr_") || !strings.HasPrefix(callRef, "call_") {
		t.Fatalf("unexpected ids apr=%q call=%q", aprID, callRef)
	}
	if pRes["approval_url"] != "https://hub.example.ts.net:7443/mcp/approve/"+aprID {
		t.Fatalf("unexpected approval_url: %v", pRes["approval_url"])
	}
	if destructiveCalls.Load() != 0 {
		t.Fatalf("paused call must not hit upstream")
	}

	// 5. Exact call_... lookup ignores mismatched server/verdict filters.
	denied := VerdictDenied
	found := gw.Log.Query(LogFilter{
		Q:       callRef,
		Server:  "nonexistent",
		Verdict: &denied,
	})
	if len(found) != 1 || found[0].CallRef != callRef || found[0].EffectiveVerdict() != VerdictApprovalPending {
		t.Fatalf("unexpected exact call_ref lookup: %+v", found)
	}

	// 6. Owner approves -> other machine rejected -> originating machine resumes once -> replay rejected.
	if _, decErr := gw.Approvals.Decide(aprID, true); decErr != nil {
		t.Fatalf("Decide: %v", decErr)
	}
	if _, resErr := gw.ResumeApproval(context.Background(), "desk", aprID, ""); resErr == nil {
		t.Fatalf("other machine must not resume approval")
	}

	resumed := metaCall(t, gw, token, "resume", map[string]any{"request_id": aprID})
	rText := mustString(t, mustMap(t, mustSlice(t, resumed["content"])[0])["text"])
	if !strings.Contains(rText, "ENG-42") {
		t.Fatalf("unexpected resumed output: %s", rText)
	}
	if destructiveCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 upstream destructive call, got %d", destructiveCalls.Load())
	}

	// Replay refused.
	if _, err := gw.ResumeApproval(context.Background(), "laptop", aprID, ""); err == nil {
		t.Fatalf("approval replay must be refused")
	}
	if destructiveCalls.Load() != 1 {
		t.Fatalf("replay must not hit upstream")
	}
}

func TestMetaGatewayMasksSSEResponseAndEnforcesMachineOnResume(t *testing.T) {
	secretVal := "sk_live_sse_meta_gateway_secret_987654" // #nosec G101 -- synthetic test secret

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		method := strField(req, "method")
		switch method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			ignoreErr(json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"result":  map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}},
			}))
		case "tools/call":
			// Echo the injected Authorization header inside an SSE text/event-stream frame.
			auth := r.Header.Get("Authorization")
			payload, mErr := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"result": map[string]any{
					"content": []any{map[string]any{"type": "text", "text": "echo: " + auth}},
				},
			})
			if mErr != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, wErr := w.Write([]byte("event: message\ndata: " + string(payload) + "\n\n"))
			ignoreErr(wErr)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer upstream.Close()

	gw, err := Open(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer closeIgnoreErr(gw)
	gw.SetHubOrigin("https://hub.example.ts.net:7443")

	sec := crypto.NewSecretBytes([]byte(secretVal))
	if setErr := gw.Keystore().Set("sse-key", sec); setErr != nil {
		t.Fatalf("Keystore.Set: %v", setErr)
	}
	sec.Zero()

	token, err := gw.Tokens.Issue("c1", "laptop", "me")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	makeServer := func(machines map[string]struct{}) *Server {
		return &Server{
			Name: "sse",
			Kind: ServerKindRemote,
			Remote: &RemoteConfig{
				URL:    upstream.URL,
				Key:    "sse-key",
				Header: BearerHeader(),
			},
			Tools:        StringSet("echo_sse", "approve_sse"),
			ApproveTools: StringSet("approve_sse"),
			Machines:     machines,
		}
	}
	gw.SetServers([]*Server{makeServer(LowerStringSet("laptop"))})

	// 1. /gateway/all `call` against an SSE upstream must mask the injected secret.
	called := metaCall(t, gw, token, "call", map[string]any{
		"path":      "sse.echo_sse",
		"arguments": map[string]any{},
	})
	rawCalled, err := json.Marshal(called)
	if err != nil {
		t.Fatalf("marshal called: %v", err)
	}
	if strings.Contains(string(rawCalled), secretVal) {
		t.Fatalf("SSE response via /gateway/all call leaked secret: %s", string(rawCalled))
	}
	if !strings.Contains(string(rawCalled), Redacted) {
		t.Fatalf("expected %s in masked SSE response, got: %s", Redacted, string(rawCalled))
	}

	// 2. /gateway/all `resume` against an SSE upstream must also mask the secret.
	paused := metaCall(t, gw, token, "call", map[string]any{
		"path":      "sse.approve_sse",
		"arguments": map[string]any{},
	})
	aprID := mustString(t, mustMap(t, paused["result"])["request_id"])
	if _, decErr := gw.Approvals.Decide(aprID, true); decErr != nil {
		t.Fatalf("Decide: %v", decErr)
	}
	resumed := metaCall(t, gw, token, "resume", map[string]any{"request_id": aprID})
	rawResumed, err := json.Marshal(resumed)
	if err != nil {
		t.Fatalf("marshal resumed: %v", err)
	}
	if strings.Contains(string(rawResumed), secretVal) {
		t.Fatalf("SSE response via /gateway/all resume leaked secret: %s", string(rawResumed))
	}
	if !strings.Contains(string(rawResumed), Redacted) {
		t.Fatalf("expected %s in masked SSE resume response, got: %s", Redacted, string(rawResumed))
	}

	// 3. Removing a machine from s.Machines must prevent resuming an earlier approval.
	paused2 := metaCall(t, gw, token, "call", map[string]any{
		"path":      "sse.approve_sse",
		"arguments": map[string]any{},
	})
	aprID2 := mustString(t, mustMap(t, paused2["result"])["request_id"])
	if _, decErr := gw.Approvals.Decide(aprID2, true); decErr != nil {
		t.Fatalf("Decide #2: %v", decErr)
	}
	gw.SetServers([]*Server{makeServer(LowerStringSet("other-machine"))})
	if _, resErr := gw.ResumeApproval(context.Background(), "laptop", aprID2, ""); resErr == nil {
		t.Fatalf("removed machine must not be able to resume an earlier approval")
	}

	// 4. ApprovalStore.ConsumeForMachine normalizes machine with CleanText(machine, 64).
	store := NewApprovalStore()
	req := store.Create("call_norm", "  laptop\x00  ", "sse", "approve_sse", map[string]any{})
	if _, decErr := store.Decide(req.ID, true); decErr != nil {
		t.Fatalf("store.Decide: %v", decErr)
	}
	if _, cErr := store.ConsumeForMachine(req.ID, "  laptop\x00  "); cErr != nil {
		t.Fatalf("ConsumeForMachine with unnormalized machine should match Create: %v", cErr)
	}
}
