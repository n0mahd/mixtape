package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/harness"
)

func TestMCPHoldsKeyCommandArgsNumericBoolAndRemoteMetadataScope(t *testing.T) {
	fakeGH := strings.Join([]string{"ghp", "000000000000000000000000000000000000"}, "_")
	fakeSK := strings.Join([]string{"sk", "test0000000000000000"}, "-")
	oauthURL := "https://api.linear.app/oauth/token"

	okRemoteAndHub := "version = 1\n" +
		"[servers.search]\nkind = \"remote\"\nurl = \"https://mcp.example.com/mcp\"\nkey = \"search\"\nheader = \"X-Api-Key\"\n\n" +
		"[servers.gh]\nkind = \"hub\"\ncommand = \"gh-mcp\"\nenv = { GITHUB_TOKEN = \"{secret:github}\" }\n"

	okOAuth := "version = 1\n[servers.linear]\nkind = \"remote\"\nurl = \"https://mcp.linear.app/mcp\"\n" +
		"auth = \"oauth2\"\noauth_client_id = \"mixtape-app\"\noauth_client_secret = \"linear-client\"\n" +
		"oauth_authorize_url = \"https://linear.app/oauth/authorize\"\noauth_token_url = \"" + oauthURL + "\"\n"

	cases := []struct {
		name string
		toml string
		want bool
	}{
		// Sibling command passed into secret.InCommand for args.
		{
			name: "mysql_dash_p_password_refused",
			toml: "version = 1\n[servers.db]\ncommand = \"mysql\"\nargs = [\"-p\", \"hunter2\"]\n",
			want: true,
		},
		{
			name: "npx_dash_p_package_allowed",
			toml: "version = 1\n[servers.pkg]\ncommand = \"npx\"\nargs = [\"-p\", \"pkg\", \"bin\"]\n",
			want: false,
		},
		// Numeric and bool args coerced to string for secret.InCommand.
		{
			name: "args_numeric_password_refused",
			toml: "version = 1\n[servers.a]\ncommand = \"x\"\nargs = [\"--password\", 48213977]\n",
			want: true,
		},
		{
			name: "args_bool_token_refused",
			toml: "version = 1\n[servers.a]\ncommand = \"x\"\nargs = [\"--token\", true]\n",
			want: true,
		},
		{
			name: "args_numeric_port_allowed",
			toml: "version = 1\n[servers.a]\ncommand = \"x\"\nargs = [\"--port\", 9222]\n",
			want: false,
		},
		// Int/Float scalar under credential key name uses secret.IsName / secret.InEnv.
		{
			name: "env_int_db_password_refused",
			toml: "version = 1\n[servers.a]\ncommand = \"x\"\nenv = { DB_PASSWORD = 48213977 }\n",
			want: true,
		},
		{
			name: "env_float_pin_refused",
			toml: "version = 1\n[servers.a]\ncommand = \"x\"\nenv = { USER_PIN = 7319.04 }\n",
			want: true,
		},
		{
			name: "env_int_timeout_allowed",
			toml: "version = 1\n[servers.a]\ncommand = \"x\"\nenv = { TIMEOUT = 30 }\n",
			want: false,
		},
		// Safe remote metadata fields allowed ONLY at server level on kind = "remote".
		{name: "remote_and_hub_refs_allowed", toml: okRemoteAndHub, want: false},
		{name: "remote_oauth_https_allowed", toml: okOAuth, want: false},
		{name: "remote_oauth_loopback_v4_allowed", toml: strings.ReplaceAll(okOAuth, oauthURL, "http://127.0.0.1:9000/token"), want: false},
		{name: "remote_oauth_loopback_v6_allowed", toml: strings.ReplaceAll(okOAuth, oauthURL, "http://[::1]/token"), want: false},
		{name: "hub_env_literal_key_refused", toml: strings.ReplaceAll(okRemoteAndHub, "{secret:github}", fakeGH), want: true},
		{name: "partial_secret_ref_refused", toml: strings.ReplaceAll(okRemoteAndHub, "{secret:github}", "Bearer {secret:github}"), want: true},
		{name: "remote_key_literal_secret_refused", toml: strings.ReplaceAll(okRemoteAndHub, `key = "search"`, `key = "`+fakeGH+`"`), want: true},
		{name: "remote_header_literal_secret_refused", toml: strings.ReplaceAll(okRemoteAndHub, "X-Api-Key", fakeGH), want: true},
		{name: "remote_auth_secret_refused", toml: strings.ReplaceAll(okOAuth, `auth = "oauth2"`, `auth = "`+fakeSK+`"`), want: true},
		{name: "remote_oauth_secret_literal_refused", toml: strings.ReplaceAll(okOAuth, `oauth_client_secret = "linear-client"`, `oauth_client_secret = "`+fakeGH+`"`), want: true},
		{name: "remote_oauth_url_query_key_refused", toml: strings.ReplaceAll(okOAuth, oauthURL, oauthURL+"?api_key="+fakeGH), want: true},
		{name: "remote_oauth_url_userinfo_refused", toml: strings.ReplaceAll(okOAuth, oauthURL, "https://user:pass@api.linear.app/oauth/token"), want: true},
		{name: "remote_oauth_url_evil_loopback_refused", toml: strings.ReplaceAll(okOAuth, oauthURL, "http://127.0.0.1.evil.example/oauth/token"), want: true},
		{name: "remote_oauth_url_space_refused", toml: strings.ReplaceAll(okOAuth, oauthURL, oauthURL+" extra"), want: true},
		{name: "nested_env_spoofing_remote_key_refused", toml: "version = 1\n[servers.x]\nkind = \"local\"\ncommand = \"x\"\nenv = { kind = \"remote\", key = \"plainword\" }\n", want: true},
		{name: "nested_env_spoofing_remote_oauth_secret_refused", toml: "version = 1\n[servers.x]\nkind = \"local\"\ncommand = \"x\"\nenv = { kind = \"remote\", oauth_client_secret = \"plainword\" }\n", want: true},
		{name: "local_server_oauth_client_secret_refused", toml: "version = 1\n[servers.x]\nkind = \"local\"\ncommand = \"x\"\noauth_client_secret = \"plainword\"\n", want: true},
		{name: "local_server_key_field_refused", toml: "version = 1\n[servers.x]\nkind = \"local\"\ncommand = \"x\"\nkey = \"plainword\"\n", want: true},
		// Comments and broken TOML.
		{name: "comment_with_token_refused", toml: "version = 1\n[servers.a] # token: abc123\nkind = \"local\"\ncommand = \"x\"\n", want: true},
		{name: "comment_with_args_flag_refused", toml: "version = 1\n# args = [\"--api-key\", \"abc123\"]\n", want: true},
		{name: "broken_toml_with_token_flag_refused", toml: "version = 1\n[servers.a]\nkind = \"local\"\ncommand = \"x\"\nargs = [\"--token\", \"abc123\"\n", want: true},
		{name: "benign_comment_allowed", toml: "version = 1\n# no keys: they stay on their machine\n[servers.a]\nkind = \"local\" # runs here\ncommand = \"x\"\n", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MCPHoldsKey(tc.toml); got != tc.want {
				t.Fatalf("MCPHoldsKey(%s) = %v, want %v\n%s", tc.name, got, tc.want, tc.toml)
			}
		})
	}

	// Verify MCPTableHoldsKey directly on parsed [servers.<name>] tables.
	parsedRoot, err := parseTOML(okOAuth)
	if err != nil {
		t.Fatalf("parseTOML(okOAuth): %v", err)
	}
	sv, _ := parsedRoot.get("servers")
	st, _ := sv.asTable()
	linVal, _ := st.get("linear")
	linTbl, _ := linVal.asTable()
	if MCPTableHoldsKey(linTbl) {
		t.Fatalf("expected MCPTableHoldsKey(remote oauth2 server) = false")
	}

	badRoot, err := parseTOML("version = 1\n[servers.x]\nkind = \"local\"\ncommand = \"x\"\nenv = { kind = \"remote\", key = \"plainword\" }\n")
	if err != nil {
		t.Fatalf("parseTOML(badRoot): %v", err)
	}
	bsv, _ := badRoot.get("servers")
	bst, _ := bsv.asTable()
	xVal, _ := bst.get("x")
	xTbl, _ := xVal.asTable()
	if !MCPTableHoldsKey(xTbl) {
		t.Fatalf("expected MCPTableHoldsKey(nested env spoofing remote key) = true")
	}
}

func TestMCPOAuth2RoundTrip(t *testing.T) {
	clientSecretKeyName := "linear-client"
	in := ServerInput{
		Name:        "linear",
		Kind:        catalog.MCPKindRemote,
		Description: "Linear MCP",
		URL:         "https://mcp.linear.app/mcp",
		Auth: RemoteAuth{ // #nosec G101 -- keystore key name and OAuth2 endpoint URL in test fixture, not a credential
			OAuth:             true,
			OAuthScopes:       []string{"read", "write"},
			OAuthClientID:     "mixtape-app",
			OAuthClientSecret: clientSecretKeyName,
			OAuthAuthorizeURL: "https://linear.app/oauth/authorize",
			OAuthTokenURL:     "https://api.linear.app/oauth/token",
		},
	}
	if err := CheckMCPServer(in); err != nil {
		t.Fatalf("CheckMCPServer(oauth2): %v", err)
	}
	rendered, err := UpsertMCPServer("", in)
	if err != nil {
		t.Fatalf("UpsertMCPServer(oauth2): %v", err)
	}
	if !strings.Contains(rendered, `auth = "oauth2"`) {
		t.Fatalf("expected auth = \"oauth2\" in rendered TOML:\n%s", rendered)
	}
	if strings.Contains(rendered, `auth = "oauth"`) {
		t.Fatalf("rendered TOML must not contain auth = \"oauth\":\n%s", rendered)
	}
	parsed := ParseMCP(rendered)
	if len(parsed.Unparsed) != 0 {
		t.Fatalf("ParseMCP(oauth2) unparsed = %+v", parsed.Unparsed)
	}
	if len(parsed.Gateway) != 1 || !parsed.Gateway[0].IsOAuth() {
		t.Fatalf("ParseMCP(oauth2) gateway = %+v", parsed.Gateway)
	}
}

func TestParseMCPVersionUnknownKeysAndErrorScrubbing(t *testing.T) {
	// Version 1 and omitted version both parse cleanly.
	for _, text := range []string{
		"version = 1\n[servers.a]\ncommand = \"echo\"\n",
		"[servers.a]\ncommand = \"echo\"\n",
	} {
		list := ParseMCP(text)
		if len(list.Unparsed) != 0 || len(list.Servers) != 1 {
			t.Fatalf("ParseMCP(%q) = servers:%d unparsed:%+v", text, len(list.Servers), list.Unparsed)
		}
	}

	// Unsupported version and unknown keys on root, [gateway], and [servers.<name>] are rejected.
	for _, tc := range []struct {
		name string
		toml string
	}{
		{name: "version_2", toml: "version = 2\n[servers.a]\ncommand = \"echo\"\n"},
		{name: "version_string", toml: "version = \"1\"\n[servers.a]\ncommand = \"echo\"\n"},
		{name: "unknown_root_key", toml: "version = 1\nserver = {}\n"},
		{name: "unknown_gateway_key", toml: "version = 1\n[gateway]\nmode = \"unified\"\nextra = true\n"},
		{name: "unknown_local_server_key", toml: "version = 1\n[servers.typo]\nkind = \"local\"\ncommand = \"x\"\nargz = [\"y\"]\n"},
		{name: "unknown_gateway_server_key", toml: "version = 1\n[servers.typo]\nkind = \"remote\"\nurl = \"https://example.invalid/mcp\"\nextra_opt = 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := ParseMCP(tc.toml)
			if len(list.Unparsed) == 0 {
				t.Fatalf("expected unparsed error for %s, got servers=%+v gateway=%+v", tc.name, list.Servers, list.Gateway)
			}
			if len(list.Servers) != 0 || len(list.Gateway) != 0 {
				t.Fatalf("expected zero valid servers for %s, got servers=%d gateway=%d", tc.name, len(list.Servers), len(list.Gateway))
			}
		})
	}

	// Top-level gateway_mode and [gateway].mode both parse.
	if list := ParseMCP("version = 1\ngateway_mode = \"unified\"\n"); list.GatewayMode != catalog.GatewayModeUnified || len(list.Unparsed) != 0 {
		t.Fatalf("top-level gateway_mode failed: %+v", list)
	}
	if list := ParseMCP("version = 1\n[gateway]\nmode = \"unified\"\n"); list.GatewayMode != catalog.GatewayModeUnified || len(list.Unparsed) != 0 {
		t.Fatalf("[gateway].mode failed: %+v", list)
	}

	// Error scrubbing: raw TOML scalar snippets and secret values must never leak.
	fakeVal := strings.Join([]string{"ghp", "000000000000000000000000000000000000"}, "_")
	fakeNum := "48213977"
	broken := "version = 1\nservers = { a = " + fakeVal + " }\n"
	brokenList := ParseMCP(broken)
	if len(brokenList.Unparsed) != 1 {
		t.Fatalf("expected 1 unparsed error for broken TOML, got %+v", brokenList.Unparsed)
	}
	if strings.Contains(brokenList.Unparsed[0].Reason, fakeVal) {
		t.Fatalf("broken TOML error leaked raw value: %s", brokenList.Unparsed[0].Reason)
	}
	if !strings.HasPrefix(brokenList.Unparsed[0].Reason, "not valid TOML at line 2, column") {
		t.Fatalf("expected line/column message, got: %s", brokenList.Unparsed[0].Reason)
	}

	badType := "version = 1\n[servers.a]\ncommand = \"x\"\nargs = \"" + fakeVal + "\"\n" +
		"[servers.b]\ncommand = \"x\"\ntimeout = " + fakeNum + "\n"
	badTypeList := ParseMCP(badType)
	if len(badTypeList.Unparsed) != 2 {
		t.Fatalf("expected 2 unparsed errors, got %+v", badTypeList.Unparsed)
	}
	for _, u := range badTypeList.Unparsed {
		if strings.Contains(u.Reason, fakeVal) || strings.Contains(u.Reason, fakeNum) {
			t.Fatalf("ParseMCP error leaked scalar value: %+v", u)
		}
	}

	// Direct scrubMCPError scrubs raw quoted TOML snippets while preserving line/column/message.
	scrubbed := scrubMCPError(`not valid TOML at line 4, column 9: unexpected "my-raw-secret-snippet"` + "\nextra raw line")
	if strings.Contains(scrubbed, "my-raw-secret-snippet") || strings.Contains(scrubbed, "extra raw line") {
		t.Fatalf("scrubMCPError leaked snippet: %q", scrubbed)
	}
	if !strings.Contains(scrubbed, "line 4, column 9") {
		t.Fatalf("scrubMCPError dropped line/column: %q", scrubbed)
	}
}

func TestMCPEditPreservesVersionCommentsAndUnmanagedTopLevel(t *testing.T) {
	initial := strings.Join([]string{
		"# My servers file",
		"version = 1",
		`custom_note = "keep-me"`,
		"",
		"# Browser MCP server",
		"[servers.browser]",
		`command = "npx"`,
		`args = ["playwright-mcp"]`,
		"",
	}, "\n")

	added, err := UpsertMCPServer(initial, ServerInput{
		Name:    "notes",
		Kind:    catalog.MCPKindLocal,
		Command: "node",
		Args:    []string{"notes.js"},
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer(add): %v", err)
	}
	for _, want := range []string{"# My servers file", "version = 1", `custom_note = "keep-me"`, "# Browser MCP server", "[servers.browser]", "[servers.notes]"} {
		if !strings.Contains(added, want) {
			t.Fatalf("UpsertMCPServer(add) dropped %q:\n%s", want, added)
		}
	}

	// Replacing browser in place keeps header comment, version = 1, and unmanaged top-level field.
	updated, err := UpsertMCPServer(added, ServerInput{
		Name:    "browser",
		Kind:    catalog.MCPKindLocal,
		Command: "npx",
		Args:    []string{"playwright-mcp", "--headless"},
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer(replace): %v", err)
	}
	for _, want := range []string{"# My servers file", "version = 1", `custom_note = "keep-me"`, "# Browser MCP server", "--headless", "[servers.notes]"} {
		if !strings.Contains(updated, want) {
			t.Fatalf("UpsertMCPServer(replace) dropped %q:\n%s", want, updated)
		}
	}

	// SetMCPGatewayMode preserves version = 1, comments, and unmanaged top-level field.
	withMode, err := SetMCPGatewayMode(updated, catalog.GatewayModeUnified)
	if err != nil {
		t.Fatalf("SetMCPGatewayMode: %v", err)
	}
	for _, want := range []string{"# My servers file", "version = 1", `custom_note = "keep-me"`, "# Browser MCP server", `mode = "unified"`, "[servers.notes]"} {
		if !strings.Contains(withMode, want) {
			t.Fatalf("SetMCPGatewayMode dropped %q:\n%s", want, withMode)
		}
	}

	// RemoveMCPServer preserves version = 1, comments, gateway mode, and unmanaged top-level field.
	removed, didRemove, err := RemoveMCPServer(withMode, "notes")
	if err != nil || !didRemove {
		t.Fatalf("RemoveMCPServer = (removed=%v, err=%v)", didRemove, err)
	}
	if strings.Contains(removed, "[servers.notes]") {
		t.Fatalf("RemoveMCPServer did not remove notes:\n%s", removed)
	}
	for _, want := range []string{"# My servers file", "version = 1", `custom_note = "keep-me"`, "# Browser MCP server", `mode = "unified"`, "[servers.browser]"} {
		if !strings.Contains(removed, want) {
			t.Fatalf("RemoveMCPServer dropped %q:\n%s", want, removed)
		}
	}

	// Starting from empty file writes version = 1.
	fresh, err := UpsertMCPServer("", ServerInput{
		Name:    "alpha",
		Kind:    catalog.MCPKindLocal,
		Command: "echo",
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer(empty): %v", err)
	}
	if !strings.HasPrefix(fresh, "version = 1\n") {
		t.Fatalf("expected fresh mcp.toml to start with version = 1:\n%s", fresh)
	}
}

func TestScanOutsideMCPKnownRecordsSSEKeepAndLargeConfig(t *testing.T) {
	if maxMCPConfig != 16*1024*1024 {
		t.Fatalf("maxMCPConfig = %d, want %d", maxMCPConfig, 16*1024*1024)
	}

	home := t.TempDir()

	// 1. Large ~/.claude.json (> 512 KiB) with an SSE server and an HTTP server.
	padding := strings.Repeat("x", 600*1024)
	claudeJSON := `{
  "historyPadding": "` + padding + `",
  "mcpServers": {
    "legacy-sse": {
      "type": "sse",
      "url": "https://sse.example.com/sse"
    },
    "kept-http": {
      "url": "https://http.example.com/mcp"
    }
  }
}`
	mustWriteTestFile(t, filepath.Join(home, ".claude.json"), claudeJSON)

	// 2. T3 Code settings.json with one Mixtape-managed server recorded in t3-mcp.json
	// and one unmanaged outside server.
	managedEntry := harness.MCPEntry{
		Name:    harness.MustSlug("managed-t3"),
		Command: "echo",
		Args:    []string{"managed"},
	}
	managedFP := harness.Fingerprint(managedEntry)
	mustWriteTestFile(t, filepath.Join(home, ".local", "state", "mixtape-client", "t3-mcp.json"),
		`{"managed-t3": [`+harness.JSONStringVal(managedFP).EncodeCompact()+`]}`)
	mustWriteTestFile(t, filepath.Join(home, ".t3", "userdata", "settings.json"), `{
  "mcpServers": {
    "managed-t3": {
      "enabled": true,
      "transport": {
        "type": "stdio",
        "command": "echo",
        "args": ["managed"],
        "env": []
      }
    },
    "outside-t3": {
      "enabled": true,
      "transport": {
        "type": "stdio",
        "command": "node",
        "args": ["server.js"],
        "env": []
      }
    }
  }
}`)

	// 3. Codex config.toml where comments were dropped, tracked via codex-mcp.json.
	codexManaged := harness.MCPEntry{
		Name:    harness.MustSlug("managed-codex"),
		Command: "echo",
		Args:    []string{"codex-ok"},
	}
	codexFP := harness.Fingerprint(codexManaged)
	mustWriteTestFile(t, filepath.Join(home, ".local", "state", "mixtape-client", "codex-mcp.json"),
		`{"managed-codex": [`+harness.JSONStringVal(codexFP).EncodeCompact()+`]}`)
	mustWriteTestFile(t, filepath.Join(home, ".codex", "config.toml"),
		"[mcp_servers.managed-codex]\ncommand = \"echo\"\nargs = [\"codex-ok\"]\n\n[mcp_servers.outside-codex]\ncommand = \"uvx\"\nargs = [\"tool\"]\n")

	// 4. Keep entry using canonical mcp:<kind>:~/<file>#<name>.
	keep := catalog.Keep{
		Items: []string{
			"mcp:claude-code:~/.claude.json#kept-http",
			// Wrong keep kind must NOT mark legacy-sse as kept.
			catalog.KeepKey(catalog.KeepCommand, "https://sse.example.com/sse"),
		},
	}

	found := ScanOutsideMCP(home, Unpinned{}, keep)
	byName := make(map[string]OutsideServer, len(found))
	for _, s := range found {
		byName[s.Name] = s
	}

	// Known Mixtape-managed servers in T3 and Codex must be excluded.
	if _, leaked := byName["managed-t3"]; leaked {
		t.Fatalf("expected managed-t3 to be skipped via t3-mcp.json")
	}
	if _, leaked := byName["managed-codex"]; leaked {
		t.Fatalf("expected managed-codex to be skipped via codex-mcp.json")
	}
	if _, ok := byName["outside-t3"]; !ok {
		t.Fatalf("expected outside-t3 to be discovered, got %+v", found)
	}
	if _, ok := byName["outside-codex"]; !ok {
		t.Fatalf("expected outside-codex to be discovered, got %+v", found)
	}

	// Large ~/.claude.json was scanned and SSE transport was preserved (not downgraded to stdio).
	sseSrv, ok := byName["legacy-sse"]
	if !ok {
		t.Fatalf("expected legacy-sse from >512KiB ~/.claude.json, got %+v", found)
	}
	if sseSrv.Transport != catalog.TransportSSE {
		t.Fatalf("legacy-sse.Transport = %q, want %q", sseSrv.Transport, catalog.TransportSSE)
	}
	if sseSrv.Kept {
		t.Fatalf("legacy-sse must not be marked Kept by KeepCommand")
	}
	if sseSrv.Key != "mcp:claude-code:~/.claude.json#legacy-sse" {
		t.Fatalf("legacy-sse.Key = %q, want canonical mcp key", sseSrv.Key)
	}

	keptSrv, ok := byName["kept-http"]
	if !ok {
		t.Fatalf("expected kept-http from ~/.claude.json")
	}
	if !keptSrv.Kept {
		t.Fatalf("expected kept-http.Kept = true for canonical mcp keep key")
	}
	if keptSrv.Transport != catalog.TransportHTTP {
		t.Fatalf("kept-http.Transport = %q, want %q", keptSrv.Transport, catalog.TransportHTTP)
	}

	// Ensure secret.Refusal is never broken by our MCPHoldsKey changes.
	if !strings.Contains(secret.Refusal, "mcp.toml") {
		t.Fatalf("unexpected secret.Refusal: %q", secret.Refusal)
	}

	// Sanity check Claude Desktop known record too (path is platform-dependent via harness.ClaudeDesktopMCPConfig).
	cdManaged := harness.MCPEntry{
		Name:    harness.MustSlug("managed-cd"),
		Command: "echo",
		Args:    []string{"cd"},
	}
	cdFP := harness.Fingerprint(cdManaged)
	mustWriteTestFile(t, filepath.Join(home, ".local", "state", "mixtape-client", "claude-desktop-mcp.json"),
		`{"managed-cd": [`+harness.JSONStringVal(cdFP).EncodeCompact()+`]}`)
	cdCfgPath := filepath.Join(home, filepath.FromSlash(harness.ClaudeDesktopMCPConfig))
	if err := os.MkdirAll(filepath.Dir(cdCfgPath), 0o750); err != nil {
		t.Fatal(err)
	}
	mustWriteTestFile(t, cdCfgPath, `{"mcpServers": {"managed-cd": {"command": "echo", "args": ["cd"]}, "outside-cd": {"command": "echo", "args": ["hi"]}}}`)
	foundCD := ScanOutsideMCP(home, Unpinned{}, catalog.Keep{})
	cdNames := make(map[string]bool)
	for _, s := range foundCD {
		if s.Kind == kernel.HarnessClaudeDesktop {
			cdNames[s.Name] = true
		}
	}
	if cdNames["managed-cd"] || !cdNames["outside-cd"] {
		t.Fatalf("Claude Desktop known-record filtering mismatch: %+v", cdNames)
	}
}

func TestParseMCPScrubsUnknownServerKindError(t *testing.T) {
	rawKind := "custom-leaked-kind-value-99"
	parsed := ParseMCP("version = 1\n\n[servers.demo]\nkind = \"" + rawKind + "\"\ncommand = \"echo\"\n")
	if len(parsed.Unparsed) != 1 {
		t.Fatalf("expected 1 Unparsed entry, got %+v", parsed.Unparsed)
	}
	reason := parsed.Unparsed[0].Reason
	if strings.Contains(reason, rawKind) {
		t.Fatalf("ParseMCP leaked unknown server kind value %q in error: %q", rawKind, reason)
	}
	if !strings.Contains(reason, "unknown server kind") {
		t.Fatalf("unexpected unknown server kind reason: %q", reason)
	}
}
