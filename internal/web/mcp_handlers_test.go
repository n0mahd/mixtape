package web_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/store"
)

func TestMCPNewFormQueryParams(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	resp, body := env.do(http.MethodGet, "/mcp/new?kind=remote&name=search-api&url=https://mcp.example.test/mcp&auth=key&secret_key=search-key&header=X-Api-Key", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /mcp/new: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		`value="remote" checked`,
		`value="search-api"`,
		`value="https://mcp.example.test/mcp"`,
		`value="key" checked`,
		`value="search-key"`,
		`value="custom" checked`,
		`value="X-Api-Key"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET /mcp/new missing %q", want)
		}
	}
}

func TestMCPSaveEditRenameConcurrencyAndPageRows(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	gw, err := gateway.Open(env.stateDir, env.root)
	if err != nil {
		t.Fatalf("gateway.Open: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := gw.Close(); closeErr != nil {
			t.Errorf("gw.Close: %v", closeErr)
		}
	})
	env.state.Gateway = gw

	// Pair a client reporting a skipped local MCP server and an outside remote server.
	cl, err := env.state.Writer.Clients.Pair("laptop", "dev", "")
	if err != nil {
		t.Fatalf("Pair laptop: %v", err)
	}
	rep := &catalog.Report{
		MCPSkipped: []string{"browser"},
		Harnesses: []catalog.HarnessReport{
			{
				Kind:    kernel.HarnessClaudeCode,
				Present: true,
				MCPOutside: []catalog.OutsideMCPReport{
					{
						Name:          "remote-secret-stdio",
						Transport:     catalog.TransportStdio,
						Command:       "npx",
						Args:          []string{"-y", "demo-mcp"},
						Config:        "~/.claude.json",
						HasSecrets:    true,
						SecretEnvKeys: []string{"DEMO_KEY"},
					},
				},
			},
		},
	}
	if _, recErr := env.state.Writer.Clients.Record(cl.ID, rep, hubapi.ClientBuild{}); recErr != nil {
		t.Fatalf("Record report: %v", recErr)
	}

	// 1. Create a local server with agent-<id> checkboxes & machine scoping.
	base, _, err := hubapi.FileSHA256Hash(env.state.Sources.Knowledge, catalog.MCPFile)
	if err != nil {
		t.Fatalf("FileSHA256Hash: %v", err)
	}
	r, body := env.postForm("/mcp/save", url.Values{
		"base":              {base},
		"kind":              {"local"},
		"name":              {"browser"},
		"description":       {"Browser automation"},
		"command":           {"npx"},
		"args":              {"@playwright/mcp\n--headless"},
		"env":               {"BROWSER_MODE=headless"},
		"requires":          {"~/.local/bin/chromium"},
		"mode":              {"only"},
		"agent-claude-code": {"on"},
		"agent-codex":       {"on"},
		"machines_mode":     {"all"},
		"network_present":   {"1"},
	})
	if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /mcp/save local: status=%d body=%s", r.StatusCode, body)
	}

	// 2. GET /mcp/browser/edit must load the existing server into MCPForm.
	resp, editHTML := env.do(http.MethodGet, "/mcp/browser/edit", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /mcp/browser/edit: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		`name="old" value="browser"`,
		`value="Browser automation"`,
		`value="npx"`,
		`@playwright/mcp`,
		`BROWSER_MODE=headless`,
		`~/.local/bin/chromium`,
		`name="mode" value="only" checked`,
		`name="agent-claude-code" checked`,
		`name="agent-codex" checked`,
	} {
		if !strings.Contains(editHTML, want) {
			t.Fatalf("GET /mcp/browser/edit missing %q", want)
		}
	}

	// 3. Stale base must be rejected with 409.
	r, body = env.postForm("/mcp/save", url.Values{
		"base":            {"stale-hash"},
		"old":             {"browser"},
		"kind":            {"local"},
		"name":            {"browser"},
		"command":         {"npx"},
		"mode":            {"all"},
		"machines_mode":   {"all"},
		"network_present": {"1"},
	})
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on stale base, got %d body=%s", r.StatusCode, body)
	}

	// 4. Create an OAuth2 remote server with overrides, approvals, and machine scoping.
	base, _, err = hubapi.FileSHA256Hash(env.state.Sources.Knowledge, catalog.MCPFile)
	if err != nil {
		t.Fatalf("FileSHA256Hash: %v", err)
	}
	r, body = env.postForm("/mcp/save", url.Values{
		"base":                {base},
		"kind":                {"remote"},
		"name":                {"linear"},
		"description":         {"Issue tracker"},
		"url":                 {"https://mcp.linear.example/mcp"},
		"auth_mode":           {"oauth2"},
		"oauth_scopes":        {"read write"},
		"oauth_client_id":     {"mixtape-client-id"},
		"oauth_client_secret": {"linear-client-sec"},
		"oauth_token_key":     {"oauth.linear-custom"},
		"oauth_authorize_url": {"https://auth.linear.example/authorize"},
		"oauth_token_url":     {"https://auth.linear.example/token"},
		"tools":               {"list_issues\ndelete_issue"},
		"approve_tools":       {"delete_issue"},
		"approve_destructive": {"on"},
		"mode":                {"except"},
		"agent-pi":            {"on"},
		"machines_mode":       {"only"},
		"machine":             {"laptop"},
		"machines_extra":      {"workstation"},
		"network_present":     {"1"},
	})
	if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /mcp/save oauth2: status=%d body=%s", r.StatusCode, body)
	}

	// Verify OAuth2 server reloads in edit form with all fields populated.
	resp, oauthEdit := env.do(http.MethodGet, "/mcp/linear/edit", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /mcp/linear/edit: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		`value="remote" checked`,
		`value="oauth2" checked`,
		`value="read write"`,
		`value="mixtape-client-id"`,
		`value="linear-client-sec"`,
		`value="oauth.linear-custom"`,
		`value="https://auth.linear.example/authorize"`,
		`value="https://auth.linear.example/token"`,
		`delete_issue`,
		`name="approve_destructive" value="on" checked`,
		`name="mode" value="except" checked`,
		`name="agent-pi" checked`,
		`name="machines_mode" value="only" checked`,
		`value="laptop" checked`,
		`value="workstation" checked`,
	} {
		if !strings.Contains(oauthEdit, want) {
			t.Fatalf("GET /mcp/linear/edit missing %q", want)
		}
	}

	// 5. Save a hub server with network disabled (network_present=1, no network checkbox).
	base, _, err = hubapi.FileSHA256Hash(env.state.Sources.Knowledge, catalog.MCPFile)
	if err != nil {
		t.Fatalf("FileSHA256Hash: %v", err)
	}
	r, body = env.postForm("/mcp/save", url.Values{
		"base":            {base},
		"kind":            {"hub"},
		"name":            {"offline-runner"},
		"command":         {"/usr/bin/env"},
		"env":             {"MODE=offline\nAPI_REF={secret:runner-key}"},
		"mode":            {"all"},
		"machines_mode":   {"all"},
		"network_present": {"1"},
	})
	if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /mcp/save hub: status=%d body=%s", r.StatusCode, body)
	}

	// 6. Rename offline-runner -> offline-worker via `old`.
	base, _, err = hubapi.FileSHA256Hash(env.state.Sources.Knowledge, catalog.MCPFile)
	if err != nil {
		t.Fatalf("FileSHA256Hash: %v", err)
	}
	r, body = env.postForm("/mcp/save", url.Values{
		"base":            {base},
		"old":             {"offline-runner"},
		"kind":            {"hub"},
		"name":            {"offline-worker"},
		"command":         {"/usr/bin/env"},
		"env":             {"MODE=offline\nAPI_REF={secret:runner-key}"},
		"mode":            {"all"},
		"machines_mode":   {"all"},
		"network_present": {"1"},
	})
	if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /mcp/save rename: status=%d body=%s", r.StatusCode, body)
	}
	rawMCP, err := os.ReadFile(filepath.Join(env.state.Sources.Knowledge, catalog.MCPFile))
	if err != nil {
		t.Fatalf("ReadFile mcp.toml: %v", err)
	}
	if strings.Contains(string(rawMCP), "offline-runner") || !strings.Contains(string(rawMCP), "[servers.offline-worker]") {
		t.Fatalf("rename failed in mcp.toml:\n%s", string(rawMCP))
	}
	if !strings.Contains(string(rawMCP), "network = false") {
		t.Fatalf("expected network = false in mcp.toml:\n%s", string(rawMCP))
	}

	// Record cached catalog health & tools for linear to check GET /mcp gateway row metadata.
	gw.Catalog.RecordFromValue("linear", map[string]any{
		"result": map[string]any{
			"tools": []any{
				map[string]any{"name": "list_issues", "description": "List issues"},
			},
		},
	}, func(string) bool { return true })

	// 7. GET /mcp must show full local, gateway, and remote outside row metadata.
	resp, mcpHTML := env.do(http.MethodGet, "/mcp", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /mcp: status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		"laptop skipped",
		"Limit to specific machines",
		"Connect OAuth",
		"Destructive tools &#43; delete_issue",
		"1 cached",
		"Healthy",
		"MODE = &#34;offline&#34;",
		"runner-key",
		"Import config &amp; add key",
	} {
		if !strings.Contains(mcpHTML, want) {
			t.Fatalf("GET /mcp missing %q", want)
		}
	}
}

func TestMCPOAuthStartAndCallbackAndToolsTryProbe(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	gw, err := gateway.Open(env.stateDir, env.root)
	if err != nil {
		t.Fatalf("gateway.Open: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := gw.Close(); closeErr != nil {
			t.Errorf("gw.Close: %v", closeErr)
		}
	})
	gw.SetHubOrigin("https://hub.example.test")
	env.state.Gateway = gw

	var oauthBase string
	var gotTryArgs map[string]any
	writeJSONResp := func(w http.ResponseWriter, payload any) {
		w.Header().Set("Content-Type", "application/json")
		if encErr := json.NewEncoder(w).Encode(payload); encErr != nil {
			t.Errorf("encode mock response: %v", encErr)
		}
	}
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			writeJSONResp(w, map[string]any{
				"authorization_endpoint": oauthBase + "/authorize",
				"token_endpoint":         oauthBase + "/token",
				"registration_endpoint":  oauthBase + "/register",
			})
		case "/register":
			writeJSONResp(w, map[string]any{
				"client_id": "dyn-client-123",
			})
		case "/token":
			writeJSONResp(w, map[string]any{
				"access_token":  "tok-live-access",
				"refresh_token": "tok-live-refresh",
				"expires_in":    3600,
			})
		case "/mcp":
			var req struct {
				ID     any            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if decErr := json.NewDecoder(r.Body).Decode(&req); decErr != nil {
				t.Errorf("decode mock request: %v", decErr)
				return
			}
			switch req.Method {
			case "initialize":
				writeJSONResp(w, map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"protocolVersion": "2025-03-26"},
				})
			case "tools/list":
				writeJSONResp(w, map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"tools": []any{
							map[string]any{
								"name":        "wipe_item",
								"description": "Deletes an item",
								"annotations": map[string]any{"destructiveHint": true},
								"inputSchema": map[string]any{
									"type": "object",
									"properties": map[string]any{
										"query": map[string]any{"type": "string"},
										"count": map[string]any{"type": "integer"},
									},
									"required": []any{"query"},
								},
							},
						},
					},
				})
			case "tools/call":
				if args, ok := req.Params["arguments"].(map[string]any); ok {
					gotTryArgs = args
				}
				writeJSONResp(w, map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"echo": gotTryArgs},
				})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mockUpstream.Close)
	oauthBase = mockUpstream.URL

	// Load the mock server into the gateway.
	gw.SetServers([]*gateway.Server{
		{
			Name:               "demo",
			Kind:               gateway.ServerKindRemote,
			ApproveDestructive: true,
			Remote: &gateway.RemoteConfig{
				URL: oauthBase + "/mcp",
				OAuth: &gateway.OAuthSpec{
					TokenKey: "oauth.demo", // #nosec G101 -- test keystore key name, not a credential
					Scopes:   []string{"read"},
				},
			},
		},
	})

	// 1. POST /mcp/demo/oauth/start performs discovery, dynamic registration, PKCE, sets state cookie, and never compresses.
	startResp, startBody := env.do(http.MethodPost, "/mcp/demo/oauth/start", strings.NewReader(url.Values{"csrf": {env.csrf}}.Encode()), map[string]string{
		"Content-Type":    "application/x-www-form-urlencoded",
		"Origin":          env.origin,
		"Accept-Encoding": "gzip",
	})
	if startResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /mcp/demo/oauth/start: status=%d body=%s", startResp.StatusCode, startBody)
	}
	if ce := startResp.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("POST /mcp/demo/oauth/start must not compress (MarkNoCompress), got Content-Encoding=%q", ce)
	}
	authLoc := startResp.Header.Get("Location")
	authURL, err := url.Parse(authLoc)
	if err != nil {
		t.Fatalf("parse authorize redirect %q: %v", authLoc, err)
	}
	if authURL.Query().Get("client_id") != "dyn-client-123" || authURL.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("unexpected authorize URL: %s", authLoc)
	}
	stateVal := authURL.Query().Get("state")
	if !strings.HasPrefix(stateVal, "oau_") {
		t.Fatalf("expected oau_ state, got %q", stateVal)
	}
	var oauthStateCookie string
	for _, sc := range startResp.Header.Values("Set-Cookie") {
		if strings.HasPrefix(sc, "mixtape_oauth_state=") {
			oauthStateCookie, _, _ = strings.Cut(sc, ";")
			break
		}
	}
	if oauthStateCookie == "" {
		t.Fatalf("expected mixtape_oauth_state Set-Cookie on oauth/start")
	}

	// 2. Callback without state cookie must be rejected and never compressed.
	badCb, _ := env.do(http.MethodGet, "/mcp/demo/oauth/callback?code=abc&state="+url.QueryEscape(stateVal), nil, map[string]string{
		"Accept-Encoding": "gzip",
	})
	if badCb.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when state cookie missing, got %d", badCb.StatusCode)
	}
	if ce := badCb.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("GET /mcp/demo/oauth/callback must not compress (MarkNoCompress), got Content-Encoding=%q", ce)
	}

	// 3. Callback with matching state cookie exchanges code, saves bundle to keystore, probes, and redirects.
	cbResp, cbBody := env.do(http.MethodGet, "/mcp/demo/oauth/callback?code=good-code&state="+url.QueryEscape(stateVal), nil, map[string]string{
		"Cookie": env.cookie + "; " + oauthStateCookie,
	})
	if cbResp.StatusCode != http.StatusSeeOther || cbResp.Header.Get("Location") != "/mcp/demo/tools" {
		t.Fatalf("GET /mcp/demo/oauth/callback: status=%d loc=%q body=%s", cbResp.StatusCode, cbResp.Header.Get("Location"), cbBody)
	}
	sec, found, err := gw.Keystore().Get("oauth.demo")
	if err != nil || !found || sec == nil {
		t.Fatalf("expected oauth.demo token bundle saved in keystore (found=%v err=%v)", found, err)
	}
	sec.Zero()

	// 4. POST /mcp/demo/probe with back=mcp redirects to /mcp#server-demo.
	probeResp, _ := env.do(http.MethodPost, "/mcp/demo/probe", strings.NewReader(url.Values{"csrf": {env.csrf}, "back": {"mcp"}}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if probeResp.StatusCode != http.StatusSeeOther || probeResp.Header.Get("Location") != "/mcp#server-demo" {
		t.Fatalf("POST /mcp/demo/probe back=mcp: status=%d loc=%q", probeResp.StatusCode, probeResp.Header.Get("Location"))
	}

	// 5. GET /mcp/demo/tools populates Kind, CheckedWhen, IsOAuth, OAuthConnected, RequiresApproval, SchemaPretty, SampleJSON.
	toolsResp, toolsHTML := env.do(http.MethodGet, "/mcp/demo/tools", nil, nil)
	if toolsResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /mcp/demo/tools: status=%d", toolsResp.StatusCode)
	}
	for _, want := range []string{
		"Remote",
		"Connected",
		"Approval required",
		"wipe_item",
		`&#34;query&#34;: &#34;&#34;`,
		`&#34;count&#34;: 0`,
		`&#34;type&#34;: &#34;object&#34;`,
	} {
		if !strings.Contains(toolsHTML, want) {
			t.Fatalf("GET /mcp/demo/tools missing %q", want)
		}
	}

	// 6. POST /mcp/demo/try reads `arguments` (not `input`), invokes tool as hub-owner, and preserves the full tools list.
	tryResp, tryHTML := env.do(http.MethodPost, "/mcp/demo/try", strings.NewReader(url.Values{
		"csrf":      {env.csrf},
		"tool":      {"wipe_item"},
		"arguments": {`{"query":"alpha","count":3}`},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if tryResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /mcp/demo/try: status=%d body=%s", tryResp.StatusCode, tryHTML)
	}
	if gotTryArgs["query"] != "alpha" {
		t.Fatalf("expected arguments passed to tool, got %#v", gotTryArgs)
	}
	for _, want := range []string{
		"Tool result · wipe_item",
		"&#34;alpha&#34;",
		"Discovered tools",
		"wipe_item",
		"Approval required",
	} {
		if !strings.Contains(tryHTML, want) {
			t.Fatalf("POST /mcp/demo/try missing %q", want)
		}
	}

	// Verify store.ParseMCP parses saved OAuth2 config cleanly (regression guard).
	parsed := store.ParseMCP("[servers.demo]\nkind = \"remote\"\nurl = \"https://mcp.example.test/mcp\"\nauth = \"oauth2\"\n")
	if len(parsed.Gateway) != 1 || !parsed.Gateway[0].IsOAuth() {
		t.Fatalf("expected parsed OAuth gateway server, got %#v", parsed)
	}
}

func TestMCPSaveNeverReflectsSecretsAndPreservesNonSecretInvalidErrors(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	base, _, err := hubapi.FileSHA256Hash(env.state.Sources.Knowledge, catalog.MCPFile)
	if err != nil {
		t.Fatalf("FileSHA256Hash: %v", err)
	}

	fakeSecret := "ghp_" + "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789" // pre-commit:allow-secret (synthetic secret rejection test)
	postHTML := func(vals url.Values) (testResp, string) {
		vals.Set("csrf", env.csrf)
		return env.do(http.MethodPost, "/mcp/save", strings.NewReader(vals.Encode()), map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       env.origin,
		})
	}

	// 1. Pasted secret in env must return 409 and NEVER appear in response body.
	resp, body := postHTML(url.Values{
		"base":            {base},
		"kind":            {"local"},
		"name":            {"secret-env"},
		"command":         {"npx"},
		"env":             {"API_TOKEN=" + fakeSecret},
		"mode":            {"all"},
		"machines_mode":   {"all"},
		"network_present": {"1"},
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("secret in env: expected 409, got %d body=%s", resp.StatusCode, body)
	}
	if strings.Contains(body, fakeSecret) {
		t.Fatalf("secret in env was reflected in 409 response body")
	}

	// 2. Pasted secret alongside an earlier validation error (invalid slug + empty command)
	// must be caught BEFORE reflecting form fields into HTML.
	resp, body = postHTML(url.Values{
		"base":            {base},
		"kind":            {"local"},
		"name":            {"BAD SLUG!"},
		"command":         {""},
		"description":     {"uses " + fakeSecret},
		"args":            {"--token\n" + fakeSecret},
		"env":             {"MALFORMED_LINE_" + fakeSecret},
		"mode":            {"all"},
		"machines_mode":   {"all"},
		"network_present": {"1"},
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("secret with validation error: expected 409, got %d body=%s", resp.StatusCode, body)
	}
	if strings.Contains(body, fakeSecret) {
		t.Fatalf("secret alongside validation error was reflected in response body")
	}

	// 3. Pasted secret in machines_extra must return 409 without echoing the secret.
	resp, body = postHTML(url.Values{
		"base":            {base},
		"kind":            {"local"},
		"name":            {"secret-machine"},
		"command":         {"npx"},
		"mode":            {"all"},
		"machines_mode":   {"only"},
		"machines_extra":  {fakeSecret},
		"network_present": {"1"},
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("secret in machines_extra: expected 409, got %d body=%s", resp.StatusCode, body)
	}
	if strings.Contains(body, fakeSecret) {
		t.Fatalf("secret in machines_extra was reflected in response body")
	}

	// 4. Non-secret MCPErrInvalid error whose message mentions "key" or "secret"
	// must return 400 with its real validation message, NOT the 409 secret refusal.
	resp, body = postHTML(url.Values{
		"base":            {base},
		"kind":            {"remote"},
		"name":            {"bad-key-name"},
		"url":             {"https://mcp.example.test/mcp"},
		"auth_mode":       {"key"},
		"key_select":      {"__custom__"},
		"key_custom":      {"BAD KEY!"},
		"header_mode":     {"bearer"},
		"mode":            {"all"},
		"machines_mode":   {"all"},
		"network_present": {"1"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("non-secret invalid key name: expected 400, got %d body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "must be a keystore name") {
		t.Fatalf("non-secret invalid key name: expected real MCPErrInvalid message, got body=%s", body)
	}
	if strings.Contains(body, "This looks like a key or token") {
		t.Fatalf("non-secret invalid key name was misclassified as a secret refusal")
	}
}

func TestMCPTryToolAsOwnerBypassesMachineAllowlistAndLogsVerdictAllowed(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	gw, err := gateway.Open(env.stateDir, env.root)
	if err != nil {
		t.Fatalf("gateway.Open: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := gw.Close(); closeErr != nil {
			t.Errorf("gw.Close: %v", closeErr)
		}
	})
	env.state.Gateway = gw

	var called bool
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if decErr := json.NewDecoder(r.Body).Decode(&req); decErr != nil {
			t.Errorf("decode mock request: %v", decErr)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"protocolVersion": "2025-03-26"},
			}); encErr != nil {
				t.Errorf("encode initialize response: %v", encErr)
			}
		case "tools/call":
			called = true
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"ok": true, "args": req.Params["arguments"]},
			}); encErr != nil {
				t.Errorf("encode tools/call response: %v", encErr)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mockUpstream.Close)

	// Restrict server strictly to machines = ["laptop"] (NOT "hub-owner").
	gw.SetServers([]*gateway.Server{{
		Name:     "laptop-only",
		Kind:     gateway.ServerKindRemote,
		Machines: map[string]struct{}{"laptop": {}},
		Remote:   &gateway.RemoteConfig{URL: mockUpstream.URL},
	}})

	resp, body := env.do(http.MethodPost, "/mcp/laptop-only/try", strings.NewReader(url.Values{
		"csrf":      {env.csrf},
		"tool":      {"ping"},
		"arguments": {`{"hello":"world"}`},
	}.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /mcp/laptop-only/try: status=%d body=%s", resp.StatusCode, body)
	}
	if !called {
		t.Fatalf("expected upstream tools/call to be invoked for owner Try tool")
	}
	if strings.Contains(body, "this machine may not use") {
		t.Fatalf("owner Try tool was denied by machine allowlist: %s", body)
	}
	if !strings.Contains(body, "Tool result · ping") || !strings.Contains(body, "&#34;world&#34;") {
		t.Fatalf("expected tool result in Try tool HTML response, got:\n%s", body)
	}

	recent := gw.Log.Recent(10)
	var ownerEntry *gateway.LogEntry
	for i := range recent {
		if recent[i].Machine == "hub-owner" && recent[i].Server == "laptop-only" && recent[i].Tool == "ping" {
			ownerEntry = &recent[i]
			break
		}
	}
	if ownerEntry == nil {
		t.Fatalf("expected audit log entry for hub-owner Try tool, got %+v", recent)
	}
	if !ownerEntry.Allowed {
		t.Fatalf("expected audit log entry Allowed=true, got %+v", ownerEntry)
	}
	if ownerEntry.Verdict == nil || *ownerEntry.Verdict != gateway.VerdictAllowed {
		t.Fatalf("expected audit log VerdictAllowed, got %+v", ownerEntry.Verdict)
	}
}
