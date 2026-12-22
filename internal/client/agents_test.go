package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/agents"
)

func TestClientConfigAgentsRoundTripAndOptInDefault(t *testing.T) {
	// Default config without [[agents]] must emit zero [[agents]] sections.
	baseCfg := Config{
		Hub:      "https://hub.example.test",
		ClientID: "cid-1",
		Token:    NewSecretString("tok-1"),
		Machine:  "workstation",
	}
	cfgPath := filepath.Join(t.TempDir(), "client.toml")
	if err := baseCfg.Save(cfgPath); err != nil {
		t.Fatalf("Save base: %v", err)
	}
	rawBase, err := os.ReadFile(cfgPath) //nolint:gosec // test reads temp config file
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(rawBase), "[[agents]]") {
		t.Fatalf("expected no [[agents]] section when empty:\n%s", string(rawBase))
	}

	// Config with [[agents]] + [t3] parses and round-trips cleanly.
	withAgents := `hub = "https://hub.example.test"
client_id = "cid-1"
token = "tok-1"
machine = "agent-host"

[t3]
overlay = true

[[agents]]
slug = "openbot-ops"
provider = "openbot"
data_dir = "~/openbot-data"
workspace_dir = "~/openbot-data/workspace"
external_id = "ob-1"
interval_secs = 120
`
	parsed, err := ParseConfigTOML(withAgents)
	if err != nil {
		t.Fatalf("ParseConfigTOML: %v", err)
	}
	if len(parsed.Agents) != 1 {
		t.Fatalf("expected 1 agent entry, got %d", len(parsed.Agents))
	}
	ag := parsed.Agents[0]
	if ag.Slug != "openbot-ops" || ag.Provider != "openbot" || ag.DataDir != "~/openbot-data" || ag.IntervalSecs != 120 {
		t.Fatalf("unexpected parsed agent entry: %+v", ag)
	}

	cfgPath2 := filepath.Join(t.TempDir(), "client.toml")
	if wErr := os.WriteFile(cfgPath2, []byte(withAgents), 0o600); wErr != nil {
		t.Fatalf("write initial client.toml: %v", wErr)
	}
	if sErr := parsed.Save(cfgPath2); sErr != nil {
		t.Fatalf("Save with agents: %v", sErr)
	}
	reloaded, err := LoadConfig(cfgPath2)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(reloaded.Agents) != 1 || reloaded.Agents[0] != ag {
		t.Fatalf("round-trip mismatch: got=%+v want=%+v", reloaded.Agents, ag)
	}
	raw2, err := os.ReadFile(cfgPath2) //nolint:gosec // test reads temp config file
	if err != nil {
		t.Fatalf("ReadFile 2: %v", err)
	}
	if !strings.Contains(string(raw2), "[t3]") || strings.Count(string(raw2), "[[agents]]") != 1 {
		t.Fatalf("expected preserved [t3] and single [[agents]] block:\n%s", string(raw2))
	}

	// Trailing inline comment on [[agents]] header must round-trip without duplicating sections.
	withCommentedHeader := `hub = "https://hub.example.test"
client_id = "cid-1"
token = "tok-1"
machine = "agent-host"

[t3] # desktop overlay
overlay = true

[[agents]] # work
slug = "openbot-work"
provider = "openbot"
data_dir = "~/openbot-work"
`
	parsedCommented, err := ParseConfigTOML(withCommentedHeader)
	if err != nil {
		t.Fatalf("ParseConfigTOML commented header: %v", err)
	}
	cfgPath3 := filepath.Join(t.TempDir(), "client.toml")
	if wErr := os.WriteFile(cfgPath3, []byte(withCommentedHeader), 0o600); wErr != nil {
		t.Fatalf("write commented client.toml: %v", wErr)
	}
	if sErr := parsedCommented.Save(cfgPath3); sErr != nil {
		t.Fatalf("Save commented header: %v", sErr)
	}
	raw3, err := os.ReadFile(cfgPath3) //nolint:gosec // test reads temp config file
	if err != nil {
		t.Fatalf("ReadFile 3: %v", err)
	}
	if strings.Count(string(raw3), "[[agents]]") != 1 || !strings.Contains(string(raw3), "[t3]") {
		t.Fatalf("expected single [[agents]] without duplication and preserved [t3]:\n%s", string(raw3))
	}
	if _, err := LoadConfig(cfgPath3); err != nil {
		t.Fatalf("LoadConfig after commented header save: %v", err)
	}

	// Duplicate [[agents]] slugs must be rejected by ParseConfigTOML.
	dupAgents := `hub = "https://hub.example.test"
client_id = "cid-1"
token = "tok-1"
machine = "agent-host"

[[agents]]
slug = "dup-bot"
data_dir = "~/openbot-1"

[[agents]]
slug = "dup-bot"
data_dir = "~/openbot-2"
`
	if _, err := ParseConfigTOML(dupAgents); err == nil {
		t.Fatalf("expected ParseConfigTOML to reject duplicate [[agents]] slug")
	}
}

func TestAdminAgentsCLICommands(t *testing.T) {
	var seen []string
	var lastConnectBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/agents":
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"count": 1,
				"workspaces": []map[string]any{{
					"slug":       "openbot-1",
					"provider":   "openbot",
					"mode":       "backup",
					"file_count": 3,
				}},
			}); encErr != nil {
				t.Errorf("encode list: %v", encErr)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/agents/openbot-1":
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"slug":    "openbot-1",
				"file":    "INSTRUCTIONS.md",
				"content": "# Hello OpenBot\n",
			}); encErr != nil {
				t.Errorf("encode show: %v", encErr)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/agents":
			if decErr := json.NewDecoder(r.Body).Decode(&lastConnectBody); decErr != nil {
				t.Errorf("decode connect: %v", decErr)
			}
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"committed": true,
				"message":   "Connected openbot-1.",
			}); encErr != nil {
				t.Errorf("encode connect: %v", encErr)
			}
		case r.Method == http.MethodDelete && r.URL.Path == "/api/admin/agents/openbot-1":
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"committed": true,
				"message":   "Removed openbot-1.",
			}); encErr != nil {
				t.Errorf("encode delete: %v", encErr)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	hc := NewHubHTTPClientWith(srv.Client())
	tok := NewSecretString("cli-token")

	var out, errOut bytes.Buffer
	if err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "agents", []string{"list"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("agents list: %v", err)
	}
	if !strings.Contains(out.String(), "openbot-1") {
		t.Fatalf("expected openbot-1 in list output: %s", out.String())
	}

	out.Reset()
	if err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "agents", []string{"show", "openbot-1", "--file", "INSTRUCTIONS.md"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("agents show: %v", err)
	}
	if !strings.Contains(out.String(), "# Hello OpenBot") {
		t.Fatalf("expected INSTRUCTIONS.md content in show output: %s", out.String())
	}

	out.Reset()
	if err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "agents", []string{
		"connect", "openbot-1", "--provider", "openbot", "--display-name", "Ops Bot", "--secret-key", "ob-key",
	}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("agents connect: %v", err)
	}
	if lastConnectBody["slug"] != "openbot-1" || lastConnectBody["provider"] != "openbot" || lastConnectBody["secret_key"] != "ob-key" {
		t.Fatalf("unexpected connect payload: %+v", lastConnectBody)
	}

	out.Reset()
	if err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "agents", []string{"remove", "openbot-1"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("agents remove: %v", err)
	}
	if len(seen) != 4 {
		t.Fatalf("expected 4 admin calls, got %d: %v", len(seen), seen)
	}
}

func TestRunLocalAgentsSyncEndToEnd(t *testing.T) {
	sqlite3Bin := agents.FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not available on this host")
	}

	home := t.TempDir()
	paths := NewPaths(home)
	dataDir := filepath.Join(home, "openbot-data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("mkdir dataDir: %v", err)
	}
	dbPath := filepath.Join(dataDir, "openbot.db")
	//nolint:gosec // G204: test-only sqlite3 seeding.
	seedCmd := exec.CommandContext(context.Background(), sqlite3Bin, dbPath)
	fakeGHEnv := "ghp_" + "DONOTLEAK123456789012345678901234"
	seedCmd.Stdin = strings.NewReader(`
CREATE TABLE projection_agents (id TEXT, name TEXT, system_prompt TEXT, updated_at TEXT);
INSERT INTO projection_agents VALUES ('a1', 'TestBot', 'Be helpful.', '2026-12-20T00:00:00Z');
CREATE TABLE projection_mcp_servers (id TEXT, name TEXT, transport TEXT, url TEXT, headers_json TEXT, env_json TEXT, enabled INTEGER, status TEXT);
INSERT INTO projection_mcp_servers VALUES ('m1', 'docs', 'http', 'https://docs.example/mcp', '{"Authorization":"Bearer sk-live-DONOTLEAK1234567890"}', '{"API_KEY":"` + fakeGHEnv + `"}', 1, 'ok');
`)
	if seedOut, err := seedCmd.CombinedOutput(); err != nil {
		t.Fatalf("seed openbot.db: %v\n%s", err, string(seedOut))
	}

	var receivedAuth string
	var receivedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/agents/sync" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		receivedAuth = r.Header.Get("Authorization")
		var buf bytes.Buffer
		if _, rErr := buf.ReadFrom(r.Body); rErr != nil {
			t.Errorf("read body: %v", rErr)
		}
		receivedBody = buf.String()
		w.Header().Set("Content-Type", "application/json")
		if encErr := json.NewEncoder(w).Encode(AgentSyncResult{
			OK:        true,
			Slug:      "openbot-demo",
			Committed: true,
			Written:   2,
		}); encErr != nil {
			t.Errorf("encode sync resp: %v", encErr)
		}
	}))
	defer srv.Close()

	cfg := Config{
		Hub:      srv.URL,
		ClientID: "cid-sync",
		Token:    NewSecretString("machine-secret-tok"),
		Machine:  "sync-box",
	}
	if err := cfg.Save(paths.Config); err != nil {
		t.Fatalf("Save client.toml: %v", err)
	}

	var out, errOut bytes.Buffer
	hc := NewHubHTTPClientWith(srv.Client())
	if err := RunLocalAgentsSync(context.Background(), paths, hc, []string{
		"--slug", "openbot-demo",
		"--data-dir", dataDir,
		"--sqlite3", sqlite3Bin,
	}, &out, &errOut); err != nil {
		t.Fatalf("RunLocalAgentsSync: %v", err)
	}
	if receivedAuth != "Bearer machine-secret-tok" {
		t.Fatalf("expected paired machine bearer token, got %q", receivedAuth)
	}
	if strings.Contains(receivedBody, "DONOTLEAK") {
		t.Fatalf("sync payload leaked MCP secret:\n%s", receivedBody)
	}
	if !strings.Contains(receivedBody, "Be helpful.") || !strings.Contains(out.String(), "Synced openbot-demo: written=2") {
		t.Fatalf("unexpected sync payload/output:\nbody=%s\nout=%s", receivedBody, out.String())
	}
}
