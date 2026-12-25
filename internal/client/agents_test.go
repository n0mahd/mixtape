package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/agents"
	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/safefs"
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

func writeTestWorkspaceTOML(t *testing.T, paths Paths, slug, body string) {
	t.Helper()
	wsDir := filepath.Join(paths.Sources, "knowledge", "workspaces", slug)
	if err := os.MkdirAll(wsDir, 0o750); err != nil {
		t.Fatalf("mkdir workspace %s: %v", slug, err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "workspace.toml"), []byte(body), 0o600); err != nil {
		t.Fatalf("write workspace.toml %s: %v", slug, err)
	}
}

func seedTestOpenBotDB(t *testing.T, sqlite3Bin, dir, prompt string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir openbot dir %s: %v", dir, err)
	}
	dbPath := filepath.Join(dir, "openbot.db")
	//nolint:gosec // G204: test-only sqlite3 seeding.
	cmd := exec.CommandContext(context.Background(), sqlite3Bin, dbPath)
	cmd.Stdin = strings.NewReader(`
CREATE TABLE projection_agents (id TEXT, name TEXT, system_prompt TEXT, updated_at TEXT);
INSERT INTO projection_agents VALUES ('a1', 'AutoBot', '` + prompt + `', '2026-12-20T00:00:00Z');
`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed %s: %v\n%s", dbPath, err, string(out))
	}
}

func TestDiscoverSyncedAgentEntriesAndPrecedence(t *testing.T) {
	t.Setenv("OPENBOT_DATA_DIR", "")
	t.Setenv("OPENBOT_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")

	home := t.TempDir()
	paths := NewPaths(home)
	cfg := Config{
		Hub:      "https://hub.example.test",
		ClientID: "cid-auto",
		Token:    NewSecretString("tok-auto"),
		Machine:  "Workstation-1",
	}

	// Fast-path: missing workspaces dir returns nil.
	if got := discoverSyncedAgentEntries(paths, cfg); len(got) != 0 {
		t.Fatalf("expected no discovered entries when workspaces dir is missing, got %+v", got)
	}

	// Create standard $HOME/.config/OpenBot/openbot.db.
	homeOpenBot := filepath.Join(home, ".config", "OpenBot")
	if err := os.MkdirAll(homeOpenBot, 0o750); err != nil {
		t.Fatalf("mkdir homeOpenBot: %v", err)
	}
	if err := os.WriteFile(filepath.Join(homeOpenBot, "openbot.db"), []byte("sqlite"), 0o600); err != nil {
		t.Fatalf("write openbot.db: %v", err)
	}

	// Matching workspace (case-insensitive machine) + non-matching workspaces.
	writeTestWorkspaceTOML(t, paths, "zeta-bot", `provider = "openbot"
mode = "backup"
machine = "workstation-1"
external_id = "ext-zeta"
`)
	writeTestWorkspaceTOML(t, paths, "alpha-bot", `provider = "openbot"
mode = "backup"
machine = "WORKSTATION-1"
`)
	writeTestWorkspaceTOML(t, paths, "other-machine", `provider = "openbot"
mode = "backup"
machine = "other-box"
`)
	writeTestWorkspaceTOML(t, paths, "no-machine", `provider = "openbot"
mode = "backup"
`)
	writeTestWorkspaceTOML(t, paths, "grok-bot", `provider = "grokbot"
mode = "backup"
machine = "workstation-1"
`)
	writeTestWorkspaceTOML(t, paths, "twoway-bot", `provider = "openbot"
mode = "two-way"
machine = "workstation-1"
`)
	writeTestWorkspaceTOML(t, paths, "paused-bot", `provider = "openbot"
mode = "backup"
machine = "workstation-1"
paused = true
`)

	discovered := discoverSyncedAgentEntries(paths, cfg)
	if len(discovered) != 3 {
		t.Fatalf("expected 3 discovered entries (alpha-bot, twoway-bot, zeta-bot), got %d: %+v", len(discovered), discovered)
	}
	if discovered[0].Slug != "alpha-bot" || discovered[0].DataDir != homeOpenBot || discovered[0].IntervalSecs != 300 {
		t.Fatalf("unexpected first discovered entry: %+v", discovered[0])
	}
	if discovered[1].Slug != "twoway-bot" || discovered[1].DataDir != homeOpenBot || discovered[1].IntervalSecs != 300 {
		t.Fatalf("unexpected second discovered entry: %+v", discovered[1])
	}
	if discovered[2].Slug != "zeta-bot" || discovered[2].DataDir != homeOpenBot || discovered[2].ExternalID != "ext-zeta" || discovered[2].IntervalSecs != 300 {
		t.Fatalf("unexpected third discovered entry: %+v", discovered[2])
	}

	// Explicit [[agents]] overrides auto-discovery for the same slug and preserves explicit order first.
	cfgWithExplicit := cfg
	cfgWithExplicit.Agents = []AgentSyncEntry{
		{Slug: "zeta-bot", Provider: "openbot", DataDir: "/custom/zeta", IntervalSecs: 60},
		{Slug: "manual-only", Provider: "openbot", DataDir: "/custom/manual", IntervalSecs: 120},
	}
	merged := mergeAgentSyncEntries(cfgWithExplicit.Agents, discoverSyncedAgentEntries(paths, cfgWithExplicit))
	if len(merged) != 4 {
		t.Fatalf("expected 4 merged entries, got %d: %+v", len(merged), merged)
	}
	if merged[0].Slug != "zeta-bot" || merged[0].DataDir != "/custom/zeta" || merged[0].IntervalSecs != 60 {
		t.Fatalf("expected explicit zeta-bot first with custom dir, got %+v", merged[0])
	}
	if merged[1].Slug != "manual-only" {
		t.Fatalf("expected explicit manual-only second, got %+v", merged[1])
	}
	if merged[2].Slug != "alpha-bot" || merged[2].DataDir != homeOpenBot {
		t.Fatalf("expected discovered alpha-bot third, got %+v", merged[2])
	}
	if merged[3].Slug != "twoway-bot" || merged[3].DataDir != homeOpenBot {
		t.Fatalf("expected discovered twoway-bot fourth, got %+v", merged[3])
	}

	// XDG_CONFIG_HOME takes priority over $HOME/.config/OpenBot.
	xdgDir := filepath.Join(t.TempDir(), "xdg")
	xdgOpenBot := filepath.Join(xdgDir, "OpenBot")
	if err := os.MkdirAll(xdgOpenBot, 0o750); err != nil {
		t.Fatalf("mkdir xdgOpenBot: %v", err)
	}
	if err := os.WriteFile(filepath.Join(xdgOpenBot, "openbot.db"), []byte("sqlite"), 0o600); err != nil {
		t.Fatalf("write xdg openbot.db: %v", err)
	}
	t.Setenv("XDG_CONFIG_HOME", xdgDir)
	discoveredXDG := discoverSyncedAgentEntries(paths, cfg)
	if len(discoveredXDG) != 3 || discoveredXDG[0].DataDir != xdgOpenBot {
		t.Fatalf("expected XDG OpenBot dir %q, got %+v", xdgOpenBot, discoveredXDG)
	}
}

func TestDiscoverLocalOpenBotDataDirRefusesSymlinks(t *testing.T) {
	t.Setenv("OPENBOT_DATA_DIR", "")
	t.Setenv("OPENBOT_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")

	// Case 1: symlinked openbot.db must be refused.
	home1 := t.TempDir()
	realTarget := filepath.Join(t.TempDir(), "real.db")
	if err := os.WriteFile(realTarget, []byte("sqlite"), 0o600); err != nil {
		t.Fatalf("write realTarget: %v", err)
	}
	dir1 := filepath.Join(home1, ".config", "OpenBot")
	if err := os.MkdirAll(dir1, 0o750); err != nil {
		t.Fatalf("mkdir dir1: %v", err)
	}
	if err := os.Symlink(realTarget, filepath.Join(dir1, "openbot.db")); err != nil {
		t.Fatalf("symlink openbot.db: %v", err)
	}
	if got := discoverLocalOpenBotDataDir(home1); got != "" {
		t.Fatalf("expected symlinked openbot.db to be refused, got %q", got)
	}

	// Case 2: symlinked OpenBot directory must be refused.
	home2 := t.TempDir()
	realDir := filepath.Join(t.TempDir(), "real-openbot")
	if err := os.MkdirAll(realDir, 0o750); err != nil {
		t.Fatalf("mkdir realDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "openbot.db"), []byte("sqlite"), 0o600); err != nil {
		t.Fatalf("write realDir openbot.db: %v", err)
	}
	cfgParent := filepath.Join(home2, ".config")
	if err := os.MkdirAll(cfgParent, 0o750); err != nil {
		t.Fatalf("mkdir cfgParent: %v", err)
	}
	if err := os.Symlink(realDir, filepath.Join(cfgParent, "OpenBot")); err != nil {
		t.Fatalf("symlink OpenBot dir: %v", err)
	}
	if got := discoverLocalOpenBotDataDir(home2); got != "" {
		t.Fatalf("expected symlinked OpenBot dir to be refused, got %q", got)
	}
}

func TestRunLocalAgentsSyncAutoDiscovered(t *testing.T) {
	sqlite3Bin := agents.FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not available on this host")
	}
	t.Setenv("OPENBOT_DATA_DIR", "")
	t.Setenv("OPENBOT_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")

	home := t.TempDir()
	paths := NewPaths(home)
	seedTestOpenBotDB(t, sqlite3Bin, filepath.Join(home, ".config", "OpenBot"), "Auto-discovered prompt.")
	writeTestWorkspaceTOML(t, paths, "openbot-auto", `provider = "openbot"
mode = "backup"
machine = "sync-box"
`)

	var mu sync.Mutex
	var syncedSlugs []string
	var lastBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/agents/sync" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var payload struct {
			Slug string `json:"slug"`
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(r.Body); err != nil {
			t.Errorf("read body: %v", err)
		}
		if err := json.Unmarshal(buf.Bytes(), &payload); err != nil {
			t.Errorf("unmarshal body: %v", err)
		}
		mu.Lock()
		syncedSlugs = append(syncedSlugs, payload.Slug)
		lastBody = buf.String()
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(AgentSyncResult{
			OK:        true,
			Slug:      payload.Slug,
			Committed: true,
			Written:   1,
		}); err != nil {
			t.Errorf("encode resp: %v", err)
		}
	}))
	defer srv.Close()

	// Zero [[agents]] entries in client.toml.
	cfg := Config{
		Hub:      srv.URL,
		ClientID: "cid-auto-sync",
		Token:    NewSecretString("machine-tok"),
		Machine:  "sync-box",
	}
	if err := cfg.Save(paths.Config); err != nil {
		t.Fatalf("Save client.toml: %v", err)
	}

	hc := NewHubHTTPClientWith(srv.Client())
	var out, errOut bytes.Buffer

	// Sync all auto-discovered workspaces.
	if err := RunLocalAgentsSync(context.Background(), paths, hc, []string{"--sqlite3", sqlite3Bin}, &out, &errOut); err != nil {
		t.Fatalf("RunLocalAgentsSync all: %v", err)
	}
	if !strings.Contains(out.String(), "Synced openbot-auto: written=1") {
		t.Fatalf("unexpected sync all output: %s", out.String())
	}

	// Sync by --slug without --data-dir.
	out.Reset()
	if err := RunLocalAgentsSync(context.Background(), paths, hc, []string{"--slug", "openbot-auto", "--sqlite3", sqlite3Bin}, &out, &errOut); err != nil {
		t.Fatalf("RunLocalAgentsSync --slug: %v", err)
	}
	if !strings.Contains(out.String(), "Synced openbot-auto: written=1") {
		t.Fatalf("unexpected sync --slug output: %s", out.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(syncedSlugs) != 2 || syncedSlugs[0] != "openbot-auto" || syncedSlugs[1] != "openbot-auto" {
		t.Fatalf("unexpected synced slugs: %v", syncedSlugs)
	}
	if !strings.Contains(lastBody, "Auto-discovered prompt.") {
		t.Fatalf("expected prompt in sync payload: %s", lastBody)
	}
}

func TestRunAgentSyncLoopDynamicAutoDiscovery(t *testing.T) {
	sqlite3Bin := agents.FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not available on this host")
	}
	t.Setenv("OPENBOT_DATA_DIR", "")
	t.Setenv("OPENBOT_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")

	home := t.TempDir()
	paths := NewPaths(home)
	seedTestOpenBotDB(t, sqlite3Bin, filepath.Join(home, ".config", "OpenBot"), "Dynamic loop prompt.")

	synced := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/agents/sync" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var payload struct {
			Slug string `json:"slug"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode sync body: %v", err)
		}
		select {
		case synced <- payload.Slug:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(AgentSyncResult{
			OK:        true,
			Slug:      payload.Slug,
			Committed: true,
			Written:   1,
		}); err != nil {
			t.Errorf("encode resp: %v", err)
		}
	}))
	defer srv.Close()

	// Start with zero [[agents]] in client.toml and no workspaces/ directory.
	cfg := Config{
		Hub:      srv.URL,
		ClientID: "cid-dyn",
		Token:    NewSecretString("dyn-tok"),
		Machine:  "dyn-host",
	}
	if err := cfg.Save(paths.Config); err != nil {
		t.Fatalf("Save client.toml: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runAgentSyncLoopWith(ctx, paths, NewHubHTTPClientWith(srv.Client()), 20*time.Millisecond)
	}()

	// Wait one tick to confirm nothing syncs before workspace.toml appears.
	select {
	case slug := <-synced:
		cancel()
		<-done
		t.Fatalf("unexpected sync before workspace was added: %s", slug)
	case <-time.After(60 * time.Millisecond):
	}

	// Dynamically write synced workspace.toml while loop is running (no restart).
	writeTestWorkspaceTOML(t, paths, "openbot-dyn", `provider = "openbot"
mode = "backup"
machine = "dyn-host"
`)

	select {
	case slug := <-synced:
		if slug != "openbot-dyn" {
			cancel()
			<-done
			t.Fatalf("expected openbot-dyn, got %q", slug)
		}
	case <-time.After(3 * time.Second):
		cancel()
		<-done
		t.Fatalf("timed out waiting for dynamic auto-discovery sync")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("runAgentSyncLoopWith did not exit promptly on cancel")
	}
}

func TestBuildDiscoveredAgentsAndMultiProviderSyncDispatch(t *testing.T) {
	t.Setenv("OPENBOT_DATA_DIR", "")
	t.Setenv("OPENBOT_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")

	home := t.TempDir()
	paths := NewPaths(home)

	// Set up Grok Build (~/.grok) and Muse (~/.config/muse + ~/.local/share/muse/skills).
	grokDir := filepath.Join(home, ".grok")
	if err := os.MkdirAll(filepath.Join(grokDir, "memory"), 0o750); err != nil {
		t.Fatalf("mkdir grok: %v", err)
	}
	if err := os.WriteFile(filepath.Join(grokDir, "AGENTS.md"), []byte("# Grok Rules\n"), 0o600); err != nil {
		t.Fatalf("write grok AGENTS.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(grokDir, "memory", "note.md"), []byte("# Note\n"), 0o600); err != nil {
		t.Fatalf("write grok memory: %v", err)
	}

	museDir := filepath.Join(home, ".config", "muse")
	museShareSkills := filepath.Join(home, ".local", "share", "muse", "skills", "triage")
	if err := os.MkdirAll(filepath.Join(museDir, "memory"), 0o750); err != nil {
		t.Fatalf("mkdir muse: %v", err)
	}
	if err := os.MkdirAll(museShareSkills, 0o750); err != nil {
		t.Fatalf("mkdir muse share skills: %v", err)
	}
	if err := os.WriteFile(filepath.Join(museDir, "AGENTS.md"), []byte("# Muse Rules\n"), 0o600); err != nil {
		t.Fatalf("write muse AGENTS.md: %v", err)
	}

	// Optional OpenBot DB when sqlite3 is present on host.
	sqlite3Bin := agents.FindSQLite3Binary()
	if sqlite3Bin != "" {
		seedTestOpenBotDB(t, sqlite3Bin, filepath.Join(home, ".config", "OpenBot"), "OpenBot discovery prompt.")
	}

	cfg := Config{
		Hub:      "https://hub.example.test",
		ClientID: "cid-multi",
		Token:    NewSecretString("tok-multi"),
		Machine:  "multi-box",
	}

	found := BuildDiscoveredAgents(home, cfg)
	seenProv := make(map[string]bool)
	for _, a := range found {
		seenProv[a.Provider.ID()] = true
		if a.Machine != "multi-box" {
			t.Fatalf("expected machine multi-box on %+v", a)
		}
	}
	if !seenProv["grokbot"] || !seenProv["muse"] {
		t.Fatalf("expected grokbot and muse discovered, got %+v", found)
	}
	if sqlite3Bin != "" && !seenProv["openbot"] {
		t.Fatalf("expected openbot discovered when sqlite3 present, got %+v", found)
	}

	// RunPassWarm attaches AgentsDiscovered to catalog.Report without failing when hub has no release.
	passRes := RunPass(context.Background(), paths, cfg, State{}, Fetched{Kind: FetchedNothing}, nil, true, Clock{Now: 1700000000})
	if passRes.Failed {
		t.Fatalf("RunPass failed unexpectedly: %+v", passRes.Problems)
	}
	if len(passRes.Report.AgentsDiscovered) < 2 {
		t.Fatalf("expected AgentsDiscovered populated in RunPass report, got %+v", passRes.Report.AgentsDiscovered)
	}

	// Multi-provider discoverSyncedAgentEntries supports grokbot & muse for both backup and two-way pull.
	writeTestWorkspaceTOML(t, paths, "grok-backup", `provider = "grokbot"
mode = "backup"
machine = "multi-box"
`)
	writeTestWorkspaceTOML(t, paths, "muse-backup", `provider = "muse"
mode = "backup"
machine = "multi-box"
`)
	writeTestWorkspaceTOML(t, paths, "grok-twoway", `provider = "grokbot"
mode = "two-way"
machine = "multi-box"
`)

	entries := discoverSyncedAgentEntries(paths, cfg)
	if len(entries) != 3 {
		t.Fatalf("expected 3 discovered entries (grok-backup, grok-twoway, muse-backup), got %+v", entries)
	}

	// Verify syncOneAgentEntry dispatches grokbot and muse snapshots to the hub.
	var mu sync.Mutex
	syncedProviders := make(map[string]string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Slug     string `json:"slug"`
			Snapshot struct {
				Provider string `json:"provider"`
				Files    []struct {
					RelPath string `json:"rel_path"`
				} `json:"files"`
			} `json:"snapshot"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode body: %v", err)
		}
		mu.Lock()
		syncedProviders[payload.Slug] = payload.Snapshot.Provider
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(AgentSyncResult{
			OK:        true,
			Slug:      payload.Slug,
			Committed: true,
			Written:   len(payload.Snapshot.Files),
		}); err != nil {
			t.Errorf("encode resp: %v", err)
		}
	}))
	defer srv.Close()

	cfg.Hub = srv.URL
	hc := NewHubHTTPClientWith(srv.Client())
	for _, entry := range entries {
		res, err := syncOneAgentEntry(context.Background(), home, cfg, hc, entry, sqlite3Bin)
		if err != nil {
			t.Fatalf("syncOneAgentEntry(%s): %v", entry.Slug, err)
		}
		if res.Written == 0 {
			t.Fatalf("expected non-zero files written for %s", entry.Slug)
		}
	}
	if syncedProviders["grok-backup"] != "grokbot" || syncedProviders["muse-backup"] != "muse" {
		t.Fatalf("unexpected synced providers: %+v", syncedProviders)
	}
}

func TestBuildDiscoveredAgentsHeartbeatDedupAndSnapshotReport(t *testing.T) {
	t.Setenv("OPENBOT_DATA_DIR", "")
	t.Setenv("OPENBOT_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")

	home := t.TempDir()
	paths := NewPaths(home)

	grokDir := filepath.Join(home, ".grok")
	if err := os.MkdirAll(grokDir, 0o750); err != nil {
		t.Fatalf("mkdir grok: %v", err)
	}
	if err := os.WriteFile(filepath.Join(grokDir, "AGENTS.md"), []byte("# Grok\n"), 0o600); err != nil {
		t.Fatalf("write grok AGENTS.md: %v", err)
	}

	museDir := filepath.Join(home, ".config", "muse")
	if err := os.MkdirAll(museDir, 0o750); err != nil {
		t.Fatalf("mkdir muse: %v", err)
	}
	if err := os.WriteFile(filepath.Join(museDir, "AGENTS.md"), []byte("# Muse\n"), 0o600); err != nil {
		t.Fatalf("write muse AGENTS.md: %v", err)
	}

	cfg := Config{
		Hub:      "https://hub.example.test",
		ClientID: "cid-dedup",
		Token:    NewSecretString("tok-dedup"),
		Machine:  "dedup-box",
	}

	first := BuildDiscoveredAgents(home, cfg)
	second := BuildDiscoveredAgents(home, cfg)
	if len(first) < 2 {
		t.Fatalf("expected at least 2 discovered agents, got %+v", first)
	}
	for _, item := range first {
		if item.DetectedAt != 0 {
			t.Fatalf("expected DetectedAt == 0 on heartbeat item for idle dedup, got %+v", item)
		}
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("consecutive BuildDiscoveredAgents calls differed:\nfirst=%+v\nsecond=%+v", first, second)
	}

	snapRep := snapshotReport(paths, cfg, State{}, 1700000123)
	if !reflect.DeepEqual(snapRep.AgentsDiscovered, first) {
		t.Fatalf("snapshotReport.AgentsDiscovered mismatch:\ngot=%+v\nwant=%+v", snapRep.AgentsDiscovered, first)
	}
}

func TestAgentsCLIGracefulHelpWhenUnconfigured(t *testing.T) {
	paths := NewPaths(t.TempDir())
	for _, argv := range [][]string{
		{"agents", "--help"},
		{"agents", "discovered", "--help"},
		{"agents", "import-discovered", "--help"},
		{"agents", "probe", "--help"},
		{"agents", "migrate", "--help"},
		{"agents", "migrate-undo", "--help"},
		{"agents", "export", "--help"},
		{"agents", "push", "--help"},
	} {
		var out, errBuf bytes.Buffer
		code, err := dispatchClient(context.Background(), paths, argv, strings.NewReader(""), &out, &errBuf)
		if code != 0 || err != nil {
			t.Fatalf("Run(%v) unconfigured failed: code=%d err=%v stderr=%s", argv, code, err, errBuf.String())
		}
		if !strings.Contains(out.String(), "usage: mxtp agents") {
			t.Fatalf("Run(%v) missing usage text: %q", argv, out.String())
		}
	}
}

func TestAgentsPhase2CLIParityVerbs(t *testing.T) {
	var sawProbeSecret string
	var sawBatchCount int
	var sawPushPlanHash string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeOK := func(ct string, data []byte) {
			w.Header().Set("Content-Type", ct)
			if _, wErr := w.Write(data); wErr != nil {
				t.Errorf("write %s %s: %v", r.Method, r.URL.Path, wErr)
			}
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/agents/discovered":
			writeOK("application/json", []byte(`{"count":1,"discovered":[{"provider":"grokbot","external_id":"default","display_name":"Grok Local","suggested_slug":"grok-local","machine":"box-1"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/agents/batch-connect":
			var body map[string]any
			if dErr := json.NewDecoder(r.Body).Decode(&body); dErr != nil {
				t.Errorf("decode batch-connect: %v", dErr)
			}
			if arr, ok := body["agents"].([]any); ok {
				sawBatchCount = len(arr)
			}
			writeOK("application/json", []byte(`{"committed":true,"count":1,"message":"Connected 1 agent."}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/agents/probe":
			var body map[string]any
			if dErr := json.NewDecoder(r.Body).Decode(&body); dErr != nil {
				t.Errorf("decode probe: %v", dErr)
			}
			if sv, okSV := body["secret_value"].(string); okSV {
				sawProbeSecret = sv
			}
			writeOK("application/json", []byte(`{"ok":true,"count":1,"discovered":[{"provider":"openbot","suggested_slug":"rem-1","display_name":"Remote 1"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/agents/bot-1/migrate/preview":
			writeOK("application/json", []byte(`{"file_count":2,"exact_count":1,"adapted_count":1,"relink_count":0,"plan_hash":"abc123"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/agents/bot-1/migrate":
			writeOK("application/json", []byte(`{"committed":true,"plan_hash":"abc123","message":"Migrated."}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/agents/bot-1/migrate/undo":
			writeOK("application/json", []byte(`{"committed":true,"message":"Undone."}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/agents/bot-1/bundle.zip":
			writeOK("application/zip", []byte("PK\x03\x04fake-zip-bytes"))
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/agents/bot-1/push/preview":
			writeOK("application/json", []byte(`{"mode":"two-way","transport":"push-queue","can_execute":true,"plan_hash":"pushhash999","items":[{"rel_path":"INSTRUCTIONS.md"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/agents/bot-1/push":
			var body map[string]any
			if dErr := json.NewDecoder(r.Body).Decode(&body); dErr != nil {
				t.Errorf("decode push: %v", dErr)
			}
			if ph, okPH := body["plan_hash"].(string); okPH {
				sawPushPlanHash = ph
			}
			writeOK("application/json", []byte(`{"ok":true,"queued":true,"pushed":1,"message":"Queued push."}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	hc := NewHubHTTPClientWith(srv.Client())
	tok := NewSecretString("cli-tok")

	run := func(stdin string, args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		if err := RunAdminNoun(context.Background(), hc, srv.URL, tok, "agents", args, strings.NewReader(stdin), &out, &errBuf); err != nil {
			t.Fatalf("agents %v failed: %v (stderr=%s)", args, err, errBuf.String())
		}
		return out.String()
	}

	if got := run("", "discovered"); !strings.Contains(got, "grok-local") {
		t.Fatalf("discovered output: %q", got)
	}
	run("", "import-discovered", "--all")
	if sawBatchCount != 1 {
		t.Fatalf("expected batch-connect count=1, got %d", sawBatchCount)
	}
	wantProbeVal := "stdin-probe-val"
	run(wantProbeVal+"\n", "probe", "https://agent.example.test", "--secret-key", "rem-key", "--secret-stdin")
	if sawProbeSecret != wantProbeVal {
		t.Fatalf("expected probe secret from stdin, got %q", sawProbeSecret)
	}
	if got := run("", "migrate", "bot-1", "--target", "muse"); !strings.Contains(got, "abc123") {
		t.Fatalf("migrate preview output: %q", got)
	}
	run("", "migrate", "bot-1", "--target", "muse", "--apply", "--plan-hash", "abc123")
	run("", "migrate-undo", "bot-1")

	outZip := filepath.Join(t.TempDir(), "out.zip")
	run("", "export", "bot-1", "--out", outZip)
	rawZip, err := os.ReadFile(outZip) //nolint:gosec // test reads temp zip file
	if err != nil || !bytes.HasPrefix(rawZip, []byte("PK\x03\x04")) {
		t.Fatalf("export zip mismatch: err=%v bytes=%q", err, string(rawZip))
	}

	if got := run("", "push", "bot-1"); !strings.Contains(got, "pushhash999") {
		t.Fatalf("push preview output: %q", got)
	}
	run("", "push", "bot-1", "--apply")
	if sawPushPlanHash != "pushhash999" {
		t.Fatalf("expected push plan_hash=pushhash999, got %q", sawPushPlanHash)
	}
}

func TestClientConfigAllowPushRoundTrip(t *testing.T) {
	t.Parallel()

	raw := `hub = "https://hub.example.test"
client_id = "cid-1"
token = "tok-1"
machine = "agent-host"

[[agents]]
slug = "grok-work"
provider = "grokbot"
data_dir = "~/.grok"
allow_push = true

[[agents]]
slug = "muse-ro"
provider = "muse"
data_dir = "~/.config/muse"
allow_push = false
`
	cfg, err := ParseConfigTOML(raw)
	if err != nil {
		t.Fatalf("ParseConfigTOML: %v", err)
	}
	if len(cfg.Agents) != 2 {
		t.Fatalf("expected 2 agents, got %d", len(cfg.Agents))
	}
	if !cfg.Agents[0].AllowPush || cfg.Agents[1].AllowPush {
		t.Fatalf("unexpected AllowPush flags: %+v", cfg.Agents)
	}

	cfgPath := filepath.Join(t.TempDir(), "client.toml")
	if saveErr := cfg.Save(cfgPath); saveErr != nil {
		t.Fatalf("Save: %v", saveErr)
	}
	saved, err := os.ReadFile(cfgPath) //nolint:gosec // test reads temp config
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Count(string(saved), "allow_push = true") != 1 {
		t.Fatalf("expected exactly one allow_push = true in saved client.toml:\n%s", string(saved))
	}
	if strings.Contains(string(saved), "allow_push = false") {
		t.Fatalf("expected default allow_push = false to be omitted on save:\n%s", string(saved))
	}

	reloaded, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !reflect.DeepEqual(reloaded.Agents, cfg.Agents) {
		t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", reloaded.Agents, cfg.Agents)
	}

	bad := strings.Replace(raw, "allow_push = true", `allow_push = "yes"`, 1)
	if _, err := ParseConfigTOML(bad); err == nil {
		t.Fatal("expected ParseConfigTOML to reject non-boolean allow_push")
	}
}

func TestOptInPushWorkerDualConsentGuardsAndAckRoundTrip(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	paths := NewPaths(home)

	// Prepare local GrokBot, Muse, and OpenBot directories.
	grokDir := filepath.Join(home, ".grok")
	museDir := filepath.Join(home, ".config", "muse")
	openbotDir := filepath.Join(home, ".openbot")
	for _, d := range []string{grokDir, museDir, openbotDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(grokDir, "AGENTS.md"), []byte("# Old Grok\n"), 0o600); err != nil {
		t.Fatalf("seed grok AGENTS.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(grokDir, "config.toml"), []byte("[mcp_servers.demo]\nurl = \"https://mcp.example.test\"\n"), 0o600); err != nil {
		t.Fatalf("seed grok config.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(grokDir, "mcp_credentials.json"), []byte(`{"token":"keep-untouched"}`), 0o600); err != nil {
		t.Fatalf("seed grok mcp_credentials.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(museDir, "AGENTS.md"), []byte("# Old Muse\n"), 0o600); err != nil {
		t.Fatalf("seed muse AGENTS.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(museDir, "settings.json"), []byte(`{"theme":"studio"}`), 0o600); err != nil {
		t.Fatalf("seed muse settings.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(openbotDir, "openbot.db"), []byte("sqlite-sentinel"), 0o600); err != nil {
		t.Fatalf("seed openbot.db: %v", err)
	}

	// Seed local synced Knowledge mirror workspace.toml files.
	writeWSConfig := func(slug, provider, mode string) {
		t.Helper()
		wsDir := filepath.Join(paths.Sources, "knowledge", "workspaces", slug)
		if err := os.MkdirAll(wsDir, 0o750); err != nil {
			t.Fatalf("mkdir ws %s: %v", slug, err)
		}
		toml := "provider = \"" + provider + "\"\nmode = \"" + mode + "\"\nmachine = \"workstation\"\n"
		if err := os.WriteFile(filepath.Join(wsDir, "workspace.toml"), []byte(toml), 0o600); err != nil {
			t.Fatalf("write workspace.toml %s: %v", slug, err)
		}
	}
	writeWSConfig("grok-ok", "grokbot", "two-way")
	writeWSConfig("grok-backup", "grokbot", "backup")
	writeWSConfig("grok-noallow", "grokbot", "two-way")
	writeWSConfig("muse-ok", "muse", "two-way")
	writeWSConfig("openbot-refuse", "openbot", "two-way")

	// Prepare a symlinked memory target inside muse-sym.
	museSymDir := filepath.Join(home, "muse-sym")
	if err := os.MkdirAll(filepath.Join(museSymDir, "memory"), 0o750); err != nil {
		t.Fatalf("mkdir muse-sym: %v", err)
	}
	outsideFile := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outsideFile, []byte("outside-untouched"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(museSymDir, "memory", "trap.md")); err != nil {
		t.Fatalf("symlink trap.md: %v", err)
	}
	writeWSConfig("muse-sym", "muse", "two-way")

	fakeSecret := "ghp_" + strings.Repeat("Z9y8X7w6V", 4)
	pending := []PendingAgentPushItem{
		{
			PushID:   "00000000000000000000000000000001",
			Slug:     "grok-ok",
			Provider: coreagents.ProviderGrokBot,
			Machine:  "workstation",
			PlanHash: "hash-1",
			Files: []coreagents.RemoteFile{
				{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Updated Grok\n"},
				{RelPath: "memory/rules/style.md", Kind: coreagents.FileKindMemory, Content: "# Style\nBe concise.\n"},
			},
		},
		{
			PushID:   "00000000000000000000000000000002",
			Slug:     "grok-backup",
			Provider: coreagents.ProviderGrokBot,
			Machine:  "workstation",
			PlanHash: "hash-2",
			Files: []coreagents.RemoteFile{
				{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Should Refuse Backup Mode\n"},
			},
		},
		{
			PushID:   "00000000000000000000000000000003",
			Slug:     "grok-noallow",
			Provider: coreagents.ProviderGrokBot,
			Machine:  "workstation",
			PlanHash: "hash-3",
			Files: []coreagents.RemoteFile{
				{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Should Refuse AllowPush False\n"},
			},
		},
		{
			PushID:   "00000000000000000000000000000004",
			Slug:     "openbot-refuse",
			Provider: coreagents.ProviderOpenBot,
			Machine:  "workstation",
			PlanHash: "hash-4",
			Files: []coreagents.RemoteFile{
				{RelPath: "memory/ops.md", Kind: coreagents.FileKindMemory, Content: "# Never Push OpenBot Memory\n"},
			},
		},
		{
			PushID:   "00000000000000000000000000000005",
			Slug:     "muse-ok",
			Provider: coreagents.ProviderMuse,
			Machine:  "workstation",
			PlanHash: "hash-5",
			Files: []coreagents.RemoteFile{
				{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "token = " + fakeSecret + "\n"},
			},
		},
		{
			PushID:   "00000000000000000000000000000006",
			Slug:     "muse-sym",
			Provider: coreagents.ProviderMuse,
			Machine:  "workstation",
			PlanHash: "hash-6",
			Files: []coreagents.RemoteFile{
				{RelPath: "memory/trap.md", Kind: coreagents.FileKindMemory, Content: "# Symlink Attack\n"},
			},
		},
		{
			PushID:   "00000000000000000000000000000007",
			Slug:     "muse-ok",
			Provider: coreagents.ProviderMuse,
			Machine:  "workstation",
			PlanHash: "hash-7",
			Files: []coreagents.RemoteFile{
				{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Updated Muse\n"},
			},
		},
	}

	type ackRecord struct {
		PushID       string              `json:"push_id"`
		OK           bool                `json:"ok"`
		Error        string              `json:"error"`
		AppliedFiles []AgentPushAckEntry `json:"applied_files"`
	}
	var (
		mu        sync.Mutex
		pollCalls int
		acksByID  = make(map[string]ackRecord)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer machine-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/agents/pending-pushes":
			mu.Lock()
			pollCalls++
			mu.Unlock()
			if encErr := json.NewEncoder(w).Encode(map[string]any{"machine": "workstation", "pushes": pending}); encErr != nil {
				t.Errorf("encode pending-pushes: %v", encErr)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/agents/push-ack":
			var rec ackRecord
			if err := json.NewDecoder(r.Body).Decode(&rec); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			acksByID[rec.PushID] = rec
			mu.Unlock()
			if encErr := json.NewEncoder(w).Encode(map[string]any{"ok": true}); encErr != nil {
				t.Errorf("encode push-ack: %v", encErr)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	hc := NewHubHTTPClientWith(srv.Client())

	// 1. When NO explicit entry has AllowPush == true, worker must NOT poll GET /api/agents/pending-pushes at all.
	disabledCfg := Config{
		Hub:      srv.URL,
		ClientID: "cid-1",
		Token:    NewSecretString("machine-tok"),
		Machine:  "workstation",
		Agents: []AgentSyncEntry{
			{Slug: "grok-ok", Provider: "grokbot", DataDir: grokDir, AllowPush: false},
		},
	}
	applied, err := runPendingAgentPushes(context.Background(), paths, disabledCfg, hc, "")
	if err != nil || applied != 0 {
		t.Fatalf("disabled runPendingAgentPushes = (%d, %v), want (0, nil)", applied, err)
	}
	if pollCalls != 0 {
		t.Fatalf("expected 0 pending-pushes polls when allow_push is false, got %d", pollCalls)
	}

	// 2. Enable allow_push on selected entries and run full push worker matrix.
	cfg := Config{
		Hub:      srv.URL,
		ClientID: "cid-1",
		Token:    NewSecretString("machine-tok"),
		Machine:  "workstation",
		Agents: []AgentSyncEntry{
			{Slug: "grok-ok", Provider: "grokbot", DataDir: grokDir, AllowPush: true},
			{Slug: "grok-backup", Provider: "grokbot", DataDir: grokDir, AllowPush: true},
			{Slug: "grok-noallow", Provider: "grokbot", DataDir: grokDir, AllowPush: false},
			{Slug: "openbot-refuse", Provider: "openbot", DataDir: openbotDir, AllowPush: true},
			{Slug: "muse-ok", Provider: "muse", DataDir: museDir, AllowPush: true},
			{Slug: "muse-sym", Provider: "muse", DataDir: museSymDir, AllowPush: true},
		},
	}
	applied, err = runPendingAgentPushes(context.Background(), paths, cfg, hc, "")
	if err != nil {
		t.Fatalf("runPendingAgentPushes: %v", err)
	}
	if applied != 2 {
		t.Fatalf("expected 2 applied pushes (grok-ok + muse-ok), got %d; acks=%+v", applied, acksByID)
	}

	// Verify Push 1 (grok-ok): applied, 0644 mode, 0600 backup under replaced/agents/grok-ok, untouched config.toml & mcp_credentials.json.
	ack1 := acksByID["00000000000000000000000000000001"]
	if !ack1.OK || len(ack1.AppliedFiles) != 2 {
		t.Fatalf("expected push 1 OK with 2 applied files, got %+v", ack1)
	}
	gotGrokAgents, err := os.ReadFile(filepath.Join(grokDir, "AGENTS.md")) //nolint:gosec // test file
	if err != nil || string(gotGrokAgents) != "# Updated Grok\n" {
		t.Fatalf("grok AGENTS.md = %q, err=%v", string(gotGrokAgents), err)
	}
	infoGrok, err := os.Stat(filepath.Join(grokDir, "AGENTS.md"))
	if err != nil || infoGrok.Mode().Perm() != 0o644 {
		t.Fatalf("grok AGENTS.md perm = %o, want 0644", infoGrok.Mode().Perm())
	}
	gotRule, err := os.ReadFile(filepath.Join(grokDir, "rules", "style.md")) //nolint:gosec // test file
	if err != nil || string(gotRule) != "# Style\nBe concise.\n" {
		t.Fatalf("grok rules/style.md = %q, err=%v", string(gotRule), err)
	}
	// Verify 0600 replaced backup was created under ~/.local/state/mixtape-client/replaced/agents/grok-ok/
	backupRoot := filepath.Join(paths.Replaced, "agents", "grok-ok")
	foundBackup := false
	if walkErr := filepath.Walk(backupRoot, func(p string, fi os.FileInfo, wErr error) error {
		if wErr == nil && fi != nil && !fi.IsDir() && strings.HasSuffix(p, "AGENTS.md") {
			rawB, readErr := os.ReadFile(p) //nolint:gosec // test file
			if readErr == nil && string(rawB) == "# Old Grok\n" && fi.Mode().Perm() == 0o600 {
				foundBackup = true
			}
		}
		return nil
	}); walkErr != nil {
		t.Fatalf("walk backup root %s: %v", backupRoot, walkErr)
	}
	if !foundBackup {
		t.Fatalf("expected 0600 backup of old AGENTS.md under %s", backupRoot)
	}
	// Config & credentials untouched.
	gotCreds, credsErr := os.ReadFile(filepath.Join(grokDir, "mcp_credentials.json")) //nolint:gosec // test file
	if credsErr != nil || string(gotCreds) != `{"token":"keep-untouched"}` {
		t.Fatalf("mcp_credentials.json was modified: %q err=%v", string(gotCreds), credsErr)
	}

	// Verify Push 2 (backup mode), Push 3 (allow_push=false), Push 4 (openbot) all refused.
	for _, id := range []string{
		"00000000000000000000000000000002",
		"00000000000000000000000000000003",
		"00000000000000000000000000000004",
	} {
		rec := acksByID[id]
		if rec.OK || rec.Error == "" {
			t.Fatalf("push %s expected refusal ACK, got %+v", id, rec)
		}
	}
	gotOB, obErr := os.ReadFile(filepath.Join(openbotDir, "openbot.db")) //nolint:gosec // test file
	if obErr != nil || string(gotOB) != "sqlite-sentinel" {
		t.Fatalf("openbot.db was touched: %q err=%v", string(gotOB), obErr)
	}

	// Verify Push 5 (secret) refused with ZERO secret leak in ACK.
	ack5 := acksByID["00000000000000000000000000000005"]
	if ack5.OK || !strings.Contains(strings.ToLower(ack5.Error), "secret") || strings.Contains(ack5.Error, fakeSecret) {
		t.Fatalf("push 5 secret refusal invalid: %+v", ack5)
	}

	// Verify Push 6 (symlink) refused with ZERO path leak in ACK and outside file untouched.
	ack6 := acksByID["00000000000000000000000000000006"]
	if ack6.OK || !strings.Contains(strings.ToLower(ack6.Error), "symlink") || strings.Contains(ack6.Error, home) {
		t.Fatalf("push 6 symlink refusal invalid: %+v", ack6)
	}
	gotOutside, outErr := os.ReadFile(outsideFile) //nolint:gosec // test file
	if outErr != nil || string(gotOutside) != "outside-untouched" {
		t.Fatalf("outside symlink target was modified: %q err=%v", string(gotOutside), outErr)
	}

	// Verify Push 7 (muse-ok) applied cleanly and settings.json untouched.
	ack7 := acksByID["00000000000000000000000000000007"]
	if !ack7.OK || len(ack7.AppliedFiles) != 1 {
		t.Fatalf("push 7 muse expected OK, got %+v", ack7)
	}
	gotMuse, museErr := os.ReadFile(filepath.Join(museDir, "AGENTS.md")) //nolint:gosec // test file
	if museErr != nil || string(gotMuse) != "# Updated Muse\n" {
		t.Fatalf("muse AGENTS.md = %q err=%v", string(gotMuse), museErr)
	}
	gotMuseSet, museSetErr := os.ReadFile(filepath.Join(museDir, "settings.json")) //nolint:gosec // test file
	if museSetErr != nil || string(gotMuseSet) != `{"theme":"studio"}` {
		t.Fatalf("muse settings.json was touched: %q err=%v", string(gotMuseSet), museSetErr)
	}
}

func TestOptInPushWorkerInDaemonLoop(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	paths := NewPaths(home)
	grokDir := filepath.Join(home, ".grok")
	if err := os.MkdirAll(grokDir, 0o750); err != nil {
		t.Fatalf("mkdir grok: %v", err)
	}
	if err := os.WriteFile(filepath.Join(grokDir, "AGENTS.md"), []byte("# Initial\n"), 0o600); err != nil {
		t.Fatalf("seed AGENTS.md: %v", err)
	}
	writeTestWorkspaceTOML(t, paths, "grok-loop", "provider = \"grokbot\"\nmode = \"two-way\"\nmachine = \"workstation\"\n")

	var (
		mu      sync.Mutex
		ackDone = make(chan struct{})
		acked   bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/agents/sync":
			if encErr := json.NewEncoder(w).Encode(AgentSyncResult{OK: true, Slug: "grok-loop"}); encErr != nil {
				t.Errorf("encode sync: %v", encErr)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/agents/pending-pushes":
			mu.Lock()
			done := acked
			mu.Unlock()
			if done {
				if encErr := json.NewEncoder(w).Encode(map[string]any{"machine": "workstation", "pushes": []any{}}); encErr != nil {
					t.Errorf("encode empty pushes: %v", encErr)
				}
				return
			}
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"machine": "workstation",
				"pushes": []PendingAgentPushItem{{
					PushID:   "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					Slug:     "grok-loop",
					Provider: coreagents.ProviderGrokBot,
					Machine:  "workstation",
					PlanHash: "loop-hash",
					Files:    []coreagents.RemoteFile{{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Loop Pushed\n"}},
				}},
			}); encErr != nil {
				t.Errorf("encode loop pushes: %v", encErr)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/agents/push-ack":
			mu.Lock()
			if !acked {
				acked = true
				close(ackDone)
			}
			mu.Unlock()
			if encErr := json.NewEncoder(w).Encode(map[string]any{"ok": true}); encErr != nil {
				t.Errorf("encode loop ack: %v", encErr)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := Config{
		Hub:      srv.URL,
		ClientID: "cid-1",
		Token:    NewSecretString("machine-tok"),
		Machine:  "workstation",
		Agents: []AgentSyncEntry{{
			Slug:         "grok-loop",
			Provider:     "grokbot",
			DataDir:      grokDir,
			IntervalSecs: 3600,
			AllowPush:    true,
		}},
	}
	if err := cfg.Save(paths.Config); err != nil {
		t.Fatalf("cfg.Save: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	doneLoop := make(chan struct{})
	go func() {
		defer close(doneLoop)
		runAgentSyncLoopWith(ctx, paths, NewHubHTTPClientWith(srv.Client()), 20*time.Millisecond)
	}()

	select {
	case <-ackDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for daemon loop to apply and ACK queued push")
	}
	cancel()
	<-doneLoop

	got, err := os.ReadFile(filepath.Join(grokDir, "AGENTS.md")) //nolint:gosec // test file
	if err != nil || string(got) != "# Loop Pushed\n" {
		t.Fatalf("grok AGENTS.md after daemon loop = %q, err=%v", string(got), err)
	}
}

func TestOptInPushWorkerFailsClosedWhenWorkspaceTOMLMissingOrDataDirUnavailable(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	paths := NewPaths(home)
	grokDir := filepath.Join(home, ".grok")
	if err := os.MkdirAll(grokDir, 0o750); err != nil {
		t.Fatalf("mkdir grok: %v", err)
	}
	const initialContent = "# Untouched Local Grok\n"
	if err := os.WriteFile(filepath.Join(grokDir, "AGENTS.md"), []byte(initialContent), 0o600); err != nil {
		t.Fatalf("seed AGENTS.md: %v", err)
	}

	// Seed synced workspace.toml ONLY for grok-bad-dir (missing for grok-unsynced).
	writeTestWorkspaceTOML(t, paths, "grok-bad-dir", "provider = \"grokbot\"\nmode = \"two-way\"\nmachine = \"workstation\"\n")

	pending := []PendingAgentPushItem{
		{
			PushID:   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			Slug:     "grok-unsynced",
			Provider: coreagents.ProviderGrokBot,
			Machine:  "workstation",
			PlanHash: "missing-ws-hash",
			Files: []coreagents.RemoteFile{
				{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Must Not Write\n"},
			},
		},
		{
			PushID:   "cccccccccccccccccccccccccccccccc",
			Slug:     "grok-bad-dir",
			Provider: coreagents.ProviderGrokBot,
			Machine:  "workstation",
			PlanHash: "bad-dir-hash",
			Files: []coreagents.RemoteFile{
				{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Must Not Write Relative\n"},
			},
		},
	}

	type ackRec struct {
		PushID string `json:"push_id"`
		OK     bool   `json:"ok"`
		Error  string `json:"error"`
	}
	var (
		mu       sync.Mutex
		acksByID = make(map[string]ackRec)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/agents/pending-pushes":
			if encErr := json.NewEncoder(w).Encode(map[string]any{"machine": "workstation", "pushes": pending}); encErr != nil {
				t.Errorf("encode pending-pushes: %v", encErr)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/agents/push-ack":
			var rec ackRec
			if dErr := json.NewDecoder(r.Body).Decode(&rec); dErr != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			acksByID[rec.PushID] = rec
			mu.Unlock()
			if encErr := json.NewEncoder(w).Encode(map[string]any{"ok": true}); encErr != nil {
				t.Errorf("encode push-ack: %v", encErr)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := Config{
		Hub:      srv.URL,
		ClientID: "cid-missing",
		Token:    NewSecretString("machine-tok"),
		Machine:  "workstation",
		Agents: []AgentSyncEntry{
			{Slug: "grok-unsynced", Provider: "grokbot", DataDir: grokDir, AllowPush: true},
			{Slug: "grok-bad-dir", Provider: "grokbot", DataDir: "relative/not-expanded", AllowPush: true},
		},
	}

	applied, err := runPendingAgentPushes(context.Background(), paths, cfg, NewHubHTTPClientWith(srv.Client()), "")
	if err != nil {
		t.Fatalf("runPendingAgentPushes: %v", err)
	}
	if applied != 0 {
		t.Fatalf("applied = %d, want 0", applied)
	}

	// Missing workspace.toml must fail closed, leave disk untouched, and ACK ok:false.
	ackMissing, ok := acksByID["bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"]
	if !ok {
		t.Fatalf("expected push-ack for grok-unsynced, got acks=%+v", acksByID)
	}
	if ackMissing.OK || ackMissing.Error != "refused push: synced workspace.toml is missing locally; sync first" {
		t.Fatalf("unexpected ack for missing workspace.toml: %+v", ackMissing)
	}
	got, readErr := os.ReadFile(filepath.Join(grokDir, "AGENTS.md")) //nolint:gosec // test file
	if readErr != nil || string(got) != initialContent {
		t.Fatalf("local AGENTS.md was modified despite missing workspace.toml: got=%q err=%v", string(got), readErr)
	}

	// Unexpandable data_dir must return refused push directly without passing raw string.
	ackBadDir, ok := acksByID["cccccccccccccccccccccccccccccccc"]
	if !ok {
		t.Fatalf("expected push-ack for grok-bad-dir, got acks=%+v", acksByID)
	}
	if ackBadDir.OK || ackBadDir.Error != "refused push: local agent directory is unavailable" {
		t.Fatalf("unexpected ack for unavailable data_dir: %+v", ackBadDir)
	}
}

func TestBuildDiscoveredAgentsPureGoOpenBotWithoutPathAndEnvDirs(t *testing.T) {
	sqlite3Bin := agents.FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not available to seed test SQLite fixture")
	}

	seedV094 := func(dir, agentID, displayName string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		dbPath := filepath.Join(dir, "openbot.db")
		//nolint:gosec // G204: test-only sqlite3 seeding.
		cmd := exec.CommandContext(context.Background(), sqlite3Bin, dbPath)
		cmd.Stdin = strings.NewReader(`
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  thread_id TEXT,
  model TEXT,
  updated_at TEXT,
  sort_order INTEGER,
  agent_json TEXT,
  last_event_sequence INTEGER
);
INSERT INTO projection_agents VALUES (
  '` + agentID + `', 'thr-1', 'claude-sonnet-4-6', '2026-12-21T10:00:00Z', 1,
  '{"display_name":"` + displayName + `","role":"Container assistant"}', 1
);
`)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("seed %s: %v\n%s", dbPath, err, string(out))
		}
	}

	home := t.TempDir()
	lowerConfigDir := filepath.Join(home, ".config", "openbot")
	seedV094(lowerConfigDir, "ag-lower", "Lowercase Bot")

	envDataDir := filepath.Join(t.TempDir(), "custom-openbot-data")
	seedV094(envDataDir, "ag-env", "Env Override Bot")

	// Clear PATH so no sqlite3 binary is discoverable via PATH; pure-Go reader must work natively.
	t.Setenv("PATH", "")
	t.Setenv("OPENBOT_DATA_DIR", "")
	t.Setenv("OPENBOT_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")

	cfg := Config{
		Hub:      "https://hub.example.test",
		ClientID: "cid-purego",
		Token:    NewSecretString("tok-purego"),
		Machine:  "minimal-container",
	}

	assertSameDir := func(label, got, want string) {
		t.Helper()
		if got == "" {
			t.Fatalf("%s = %q, want directory matching %q", label, got, want)
		}
		gotInfo, err := os.Stat(got)
		if err != nil {
			t.Fatalf("%s: stat got %q: %v", label, got, err)
		}
		wantInfo, err := os.Stat(want)
		if err != nil {
			t.Fatalf("%s: stat want %q: %v", label, want, err)
		}
		if !os.SameFile(gotInfo, wantInfo) {
			t.Fatalf("%s = %q, want same directory as %q", label, got, want)
		}
	}

	// 1. Discovers lowercase $HOME/.config/openbot with PATH="" (using os.SameFile for case-insensitive APFS).
	assertSameDir("discoverLocalOpenBotDataDir(lowercase)", discoverLocalOpenBotDataDir(home), lowerConfigDir)
	foundLower := BuildDiscoveredAgents(home, cfg)
	if len(foundLower) != 1 || foundLower[0].Provider != coreagents.ProviderOpenBot || foundLower[0].DisplayName != "Lowercase Bot" || foundLower[0].ExternalID != "ag-lower" {
		t.Fatalf("expected OpenBot Lowercase Bot discovered with PATH='', got %+v", foundLower)
	}

	// 2. Relative OPENBOT_DATA_DIR is ignored; absolute OPENBOT_DATA_DIR takes top priority.
	t.Setenv("OPENBOT_DATA_DIR", "relative/openbot")
	assertSameDir("discoverLocalOpenBotDataDir(relative OPENBOT_DATA_DIR ignored)", discoverLocalOpenBotDataDir(home), lowerConfigDir)

	t.Setenv("OPENBOT_DATA_DIR", envDataDir)
	assertSameDir("discoverLocalOpenBotDataDir(OPENBOT_DATA_DIR)", discoverLocalOpenBotDataDir(home), envDataDir)
	foundEnv := BuildDiscoveredAgents(home, cfg)
	if len(foundEnv) != 1 || foundEnv[0].Provider != coreagents.ProviderOpenBot || foundEnv[0].DisplayName != "Env Override Bot" || foundEnv[0].ExternalID != "ag-env" {
		t.Fatalf("expected OpenBot Env Override Bot discovered via OPENBOT_DATA_DIR with PATH='', got %+v", foundEnv)
	}

	// 3. Bare $HOME/openbot.db is NEVER swept; lowercase $HOME/.local/share/openbot and XDG_DATA_HOME/openbot ARE discovered.
	t.Setenv("OPENBOT_DATA_DIR", "")
	homeBare := t.TempDir()
	seedV094(homeBare, "ag-root", "Bare Home Bot")
	if err := os.WriteFile(filepath.Join(homeBare, "AGENTS.md"), []byte("HOME_AGENTS_NEVER_SWEEP\n"), 0o600); err != nil {
		t.Fatalf("write $HOME/AGENTS.md: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(homeBare, ".claude", "skills", "home-skill"), 0o750); err != nil {
		t.Fatalf("mkdir $HOME/.claude/skills: %v", err)
	}
	if gotDir := discoverLocalOpenBotDataDir(homeBare); gotDir != "" {
		t.Fatalf("bare $HOME must never be discovered as OpenBot data dir, got %q", gotDir)
	}
	if foundBare := BuildDiscoveredAgents(homeBare, cfg); len(foundBare) != 0 {
		t.Fatalf("bare $HOME must produce zero discovered OpenBot agents, got %+v", foundBare)
	}

	localShareLower := filepath.Join(homeBare, ".local", "share", "openbot")
	seedV094(localShareLower, "ag-localshare", "Local Share Bot")
	assertSameDir("discoverLocalOpenBotDataDir(.local/share/openbot)", discoverLocalOpenBotDataDir(homeBare), localShareLower)

	xdgData := t.TempDir()
	xdgDataLower := filepath.Join(xdgData, "openbot")
	seedV094(xdgDataLower, "ag-xdgdata", "XDG Data Bot")
	t.Setenv("XDG_DATA_HOME", xdgData)
	assertSameDir("discoverLocalOpenBotDataDir(XDG_DATA_HOME/openbot)", discoverLocalOpenBotDataDir(homeBare), xdgDataLower)
}

func TestBuildDiscoveredAgentsOpenBotStampCache(t *testing.T) {
	sqlite3Bin := agents.FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not available to seed test SQLite fixture")
	}

	t.Setenv("OPENBOT_DATA_DIR", "")
	t.Setenv("OPENBOT_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")

	openBotDiscoveryCacheMu.Lock()
	openBotDiscoveryCache = nil
	openBotDiscoveryCacheMu.Unlock()
	t.Cleanup(func() {
		openBotDiscoveryCacheMu.Lock()
		openBotDiscoveryCache = nil
		openBotDiscoveryCacheMu.Unlock()
	})

	var calls int
	prevDiscover := discoverOpenBotAgentsFn
	discoverOpenBotAgentsFn = func(ctx context.Context, opts agents.OpenBotCollectOptions) ([]coreagents.DiscoveredAgent, error) {
		calls++
		return prevDiscover(ctx, opts)
	}
	t.Cleanup(func() {
		discoverOpenBotAgentsFn = prevDiscover
	})

	home := t.TempDir()
	obDir := filepath.Join(home, ".config", "openbot")
	if err := os.MkdirAll(obDir, 0o750); err != nil {
		t.Fatalf("mkdir obDir: %v", err)
	}
	dbPath := filepath.Join(obDir, "openbot.db")
	runSQL := func(sql string) {
		t.Helper()
		//nolint:gosec // G204: test-only sqlite3 seeding.
		cmd := exec.CommandContext(context.Background(), sqlite3Bin, dbPath)
		cmd.Stdin = strings.NewReader(sql)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sqlite3 seed: %v\n%s", err, string(out))
		}
	}
	runSQL(`
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  agent_json TEXT,
  updated_at TEXT
);
INSERT INTO projection_agents VALUES ('ag-1', '{"display_name":"Cached Bot"}', '2026-12-21T10:00:00Z');
`)

	cfg := Config{
		Hub:      "https://hub.example.test",
		ClientID: "cid-cache",
		Token:    NewSecretString("tok-cache"),
		Machine:  "cache-box",
	}

	// 1. Initial call populates cache.
	got1 := BuildDiscoveredAgents(home, cfg)
	if len(got1) != 1 || got1[0].DisplayName != "Cached Bot" || calls != 1 {
		t.Fatalf("initial BuildDiscoveredAgents: calls=%d got=%+v", calls, got1)
	}

	// 2. Unchanged openbot.db reuses cached result with zero DB re-reads.
	got2 := BuildDiscoveredAgents(home, cfg)
	if !reflect.DeepEqual(got1, got2) || calls != 1 {
		t.Fatalf("expected cache hit on unchanged openbot.db: calls=%d got1=%+v got2=%+v", calls, got1, got2)
	}

	// 3. Mutating openbot.db invalidates cache immediately.
	runSQL(`INSERT INTO projection_agents VALUES ('ag-2', '{"display_name":"Second Bot"}', '2026-12-21T11:00:00Z');`)
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(dbPath, future, future); err != nil {
		t.Fatalf("chtimes openbot.db: %v", err)
	}
	got3 := BuildDiscoveredAgents(home, cfg)
	if len(got3) != 2 || calls != 2 {
		t.Fatalf("expected cache invalidation on openbot.db change: calls=%d got=%+v", calls, got3)
	}

	// 4. Creating/updating openbot.db-wal invalidates cache immediately.
	walPath := dbPath + "-wal"
	if err := os.WriteFile(walPath, []byte{}, 0o600); err != nil {
		t.Fatalf("create empty openbot.db-wal: %v", err)
	}
	gotWalEmpty := BuildDiscoveredAgents(home, cfg)
	if len(gotWalEmpty) != 2 || calls != 3 {
		t.Fatalf("expected cache invalidation when openbot.db-wal appears: calls=%d got=%+v", calls, gotWalEmpty)
	}
	// Modifying openbot.db-wal mtime invalidates cache again.
	walFuture := time.Now().Add(4 * time.Second)
	if err := os.Chtimes(walPath, walFuture, walFuture); err != nil {
		t.Fatalf("chtimes openbot.db-wal: %v", err)
	}
	gotWalTouched := BuildDiscoveredAgents(home, cfg)
	if len(gotWalTouched) != 2 || calls != 4 {
		t.Fatalf("expected cache invalidation when openbot.db-wal changes: calls=%d got=%+v", calls, gotWalTouched)
	}
	if err := os.Remove(walPath); err != nil {
		t.Fatalf("remove openbot.db-wal: %v", err)
	}
	gotAfterWalRemove := BuildDiscoveredAgents(home, cfg)
	if len(gotAfterWalRemove) != 2 || calls != 5 {
		t.Fatalf("expected cache invalidation when openbot.db-wal disappears: calls=%d got=%+v", calls, gotAfterWalRemove)
	}

	// 5. Adding a workspace skill invalidates cache and updates SkillsCount.
	skillsDir := filepath.Join(obDir, "workspace", ".claude", "skills")
	if err := os.MkdirAll(filepath.Join(skillsDir, "daily-brief"), 0o750); err != nil {
		t.Fatalf("mkdir workspace skill: %v", err)
	}
	got5 := BuildDiscoveredAgents(home, cfg)
	if len(got5) != 2 || got5[0].SkillsCount != 1 || calls != 6 {
		t.Fatalf("expected cache invalidation on workspace skills dir change: calls=%d got=%+v", calls, got5)
	}

	// 6. Unchanged again -> cache hit.
	got6 := BuildDiscoveredAgents(home, cfg)
	if !reflect.DeepEqual(got5, got6) || calls != 6 {
		t.Fatalf("expected cache hit after re-caching: calls=%d got5=%+v got6=%+v", calls, got5, got6)
	}
}

func TestClientOpenBotSyncWiresDisplayNameAndSlugForAutoHeal(t *testing.T) {
	sqlite3Bin := agents.FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not available on this host")
	}

	home := t.TempDir()
	obDir := filepath.Join(home, ".config", "OpenBot")
	if err := os.MkdirAll(filepath.Join(obDir, "avatars", "agents"), 0o750); err != nil {
		t.Fatalf("mkdir OpenBot dirs: %v", err)
	}

	const (
		agentAID = "agent-22ad25e0-6b93-4f29-a833-b9f0dcfcb936"
		agentBID = "agent-99bc14f1-7a82-4e18-b722-c8e1edadc825"
	)
	dbPath := filepath.Join(obDir, "openbot.db")
	sql := `
CREATE TABLE projection_agents (agent_id TEXT PRIMARY KEY, agent_json TEXT, updated_at TEXT);
CREATE TABLE projection_agent_memories (memory_id TEXT PRIMARY KEY, agent_id TEXT, title TEXT, text TEXT, updated_at TEXT, archived_at TEXT);
CREATE TABLE projection_agent_routines (routine_id TEXT PRIMARY KEY, agent_id TEXT, name TEXT, instruction TEXT, active INTEGER, updated_at TEXT);
INSERT INTO projection_agents VALUES ('` + agentAID + `', '{"id":"` + agentAID + `","display_name":"Alpha Ops","avatarColor":"#111111"}', '2026-12-22T10:00:00Z');
INSERT INTO projection_agents VALUES ('` + agentBID + `', '{"id":"` + agentBID + `","display_name":"Beta Growth","avatarColor":"#22C55E","avatarSeed":"beta-seed-1"}', '2026-12-22T10:00:00Z');
INSERT INTO projection_agent_memories VALUES ('m-a1', '` + agentAID + `', 'Alpha Note', 'Alpha only.', '2026-12-22T10:01:00Z', NULL);
INSERT INTO projection_agent_memories VALUES ('m-b1', '` + agentBID + `', 'Beta Note', 'Beta only.', '2026-12-22T10:01:00Z', NULL);
INSERT INTO projection_agent_routines VALUES ('r-a1', '` + agentAID + `', 'Alpha Routine', 'Alpha check.', 1, '2026-12-22T10:01:00Z');
INSERT INTO projection_agent_routines VALUES ('r-b1', '` + agentBID + `', 'Beta Routine', 'Beta check.', 1, '2026-12-22T10:01:00Z');
`
	//nolint:gosec // G204: test-only sqlite3 seed.
	cmd := exec.CommandContext(context.Background(), sqlite3Bin, dbPath)
	cmd.Stdin = strings.NewReader(sql)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3 seed: %v\n%s", err, string(out))
	}

	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.SetRGBA(0, 0, color.RGBA{R: 0x22, G: 0xc5, B: 0x5e, A: 0xff})
	if encErr := png.Encode(&pngBuf, img); encErr != nil {
		t.Fatalf("png.Encode: %v", encErr)
	}
	pngBytes := pngBuf.Bytes()
	if err := os.WriteFile(filepath.Join(obDir, "avatars", "agents", agentBID+".png"), pngBytes, 0o600); err != nil {
		t.Fatalf("write avatar png: %v", err)
	}

	// Synced Knowledge workspace intentionally has empty external_id to trigger auto-heal.
	sourcesDir := filepath.Join(home, "sources")
	wsDir := filepath.Join(sourcesDir, "knowledge", "workspaces", "beta-growth")
	if err := os.MkdirAll(wsDir, 0o750); err != nil {
		t.Fatalf("mkdir wsDir: %v", err)
	}
	wsToml := "provider = \"openbot\"\nmode = \"backup\"\ndisplay_name = \"Beta Growth\"\nmachine = \"dev-box\"\n"
	if err := os.WriteFile(filepath.Join(wsDir, "workspace.toml"), []byte(wsToml), 0o600); err != nil {
		t.Fatalf("write workspace.toml: %v", err)
	}

	var (
		mu       sync.Mutex
		captured coreagents.RemoteSnapshot
		gotSlug  string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agents/sync" {
			http.NotFound(w, r)
			return
		}
		var payload struct {
			Slug     string                    `json:"slug"`
			Snapshot coreagents.RemoteSnapshot `json:"snapshot"`
		}
		if decErr := json.NewDecoder(r.Body).Decode(&payload); decErr != nil {
			http.Error(w, decErr.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		gotSlug = payload.Slug
		captured = payload.Snapshot
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if _, wErr := w.Write([]byte(`{"ok":true,"slug":"beta-growth","committed":true,"written":3}`)); wErr != nil {
			t.Errorf("write sync response: %v", wErr)
		}
	}))
	defer srv.Close()

	cfgPath := filepath.Join(home, "client.toml")
	cfg := Config{
		Hub:      srv.URL,
		ClientID: "cid-autoheal",
		Token:    NewSecretString("tok-autoheal"),
		Machine:  "dev-box",
	}
	if err := cfg.Save(cfgPath); err != nil {
		t.Fatalf("Save client.toml: %v", err)
	}

	paths := Paths{
		Home:    home,
		Config:  cfgPath,
		Sources: sourcesDir,
	}
	t.Setenv("OPENBOT_DATA_DIR", obDir)

	var stdout, stderr bytes.Buffer
	if err := RunLocalAgentsSync(context.Background(), paths, NewHubHTTPClientWith(srv.Client()), []string{"--slug", "beta-growth", "--sqlite3", sqlite3Bin}, &stdout, &stderr); err != nil {
		t.Fatalf("RunLocalAgentsSync: %v (stderr=%s)", err, stderr.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if gotSlug != "beta-growth" {
		t.Fatalf("gotSlug = %q, want beta-growth", gotSlug)
	}
	if captured.ExternalID != agentBID || captured.ResolvedExternalID != agentBID {
		t.Fatalf("expected auto-resolved %q, got ExternalID=%q ResolvedExternalID=%q", agentBID, captured.ExternalID, captured.ResolvedExternalID)
	}
	if captured.AvatarColor != "#22c55e" || captured.AvatarVariant == "" || captured.Avatar == nil || captured.Avatar.MIME != coreagents.AvatarMIMEPNG || !captured.AvatarSynced {
		t.Fatalf("unexpected avatar fields on synced snapshot: color=%q variant=%q avatar=%+v synced=%v", captured.AvatarColor, captured.AvatarVariant, captured.Avatar, captured.AvatarSynced)
	}
	for _, f := range captured.Files {
		if strings.Contains(f.Content, "Alpha only.") || strings.Contains(f.Content, "Alpha check.") {
			t.Fatalf("Alpha agent content leaked into Beta Growth snapshot file %s:\n%s", f.RelPath, f.Content)
		}
	}
}

func TestLocalOpenBotTwoWayPushAndNativeSkillsClientSync(t *testing.T) {
	sqlite3Bin := agents.FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not installed")
	}

	home := t.TempDir()
	paths := NewPaths(home)
	obDataDir := filepath.Join(home, "openbot-data")
	claudeWS := filepath.Join(home, "ws-claude")
	codexWS := filepath.Join(home, "ws-codex")
	grokDir := filepath.Join(home, ".grok")
	museDir := filepath.Join(home, ".config", "muse")
	for _, d := range []string{obDataDir, claudeWS, codexWS, grokDir, museDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// Seed real OpenBot SQLite DB with two agents (claude + codex) and snapshot its exact bytes.
	dbPath := filepath.Join(obDataDir, "openbot.db")
	seedSQL := `
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  name TEXT,
  provider TEXT,
  workspace_path TEXT,
  agent_json TEXT
);
INSERT INTO projection_agents (agent_id, name, provider, workspace_path, agent_json) VALUES
  ('ag-claude', 'Claude Helper', 'claude', '` + claudeWS + `', '{}'),
  ('ag-codex', 'Codex Helper', 'codex', '` + codexWS + `', '{}');
`
	cmd := exec.CommandContext(context.Background(), sqlite3Bin, dbPath, seedSQL) //nolint:gosec // test helper
	if out, cErr := cmd.CombinedOutput(); cErr != nil {
		t.Fatalf("seed openbot.db: %v\n%s", cErr, string(out))
	}
	dbBefore, readDBErr := os.ReadFile(dbPath) //nolint:gosec // test file
	if readDBErr != nil {
		t.Fatalf("read openbot.db before: %v", readDBErr)
	}

	// Seed existing CLAUDE.md (no AGENTS.md) in claudeWS, and existing AGENTS.md in codexWS.
	if wErr := os.WriteFile(filepath.Join(claudeWS, "CLAUDE.md"), []byte("# Old Claude\n"), 0o600); wErr != nil {
		t.Fatalf("seed claudeWS CLAUDE.md: %v", wErr)
	}
	if wErr := os.WriteFile(filepath.Join(codexWS, "AGENTS.md"), []byte("# Old Codex\n"), 0o600); wErr != nil {
		t.Fatalf("seed codexWS AGENTS.md: %v", wErr)
	}

	// Seed Mixtape synced skill catalog (knowledge/skills + public-skills).
	seedCatalogSkill := func(base, slug, body string) {
		t.Helper()
		dir := filepath.Join(base, slug)
		if mkErr := os.MkdirAll(dir, 0o750); mkErr != nil {
			t.Fatalf("mkdir catalog skill %s: %v", slug, mkErr)
		}
		if wErr := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); wErr != nil {
			t.Fatalf("write SKILL.md %s: %v", slug, wErr)
		}
	}
	seedCatalogSkill(filepath.Join(paths.Sources, "knowledge", "skills"), "priv-skill", "# Private Skill\n")
	seedCatalogSkill(filepath.Join(paths.Sources, "public-skills"), "pub-skill", "# Public Skill\n")

	// Seed synced workspace.toml files.
	writeTestWorkspaceTOML(t, paths, "ob-claude", `provider = "openbot"
mode = "two-way"
machine = "workstation"
external_id = "ag-claude"
provider_name = "claude"
skills = ["priv-skill", "pub-skill"]
`)
	writeTestWorkspaceTOML(t, paths, "ob-codex", `provider = "openbot"
mode = "two-way"
machine = "workstation"
external_id = "ag-codex"
provider_name = "codex"
skills = ["priv-skill"]
`)
	writeTestWorkspaceTOML(t, paths, "ob-backup", `provider = "openbot"
mode = "backup"
machine = "workstation"
external_id = "ag-codex"
skills = ["pub-skill"]
`)
	writeTestWorkspaceTOML(t, paths, "grok-local", `provider = "grokbot"
mode = "two-way"
machine = "workstation"
skills = ["priv-skill"]
`)
	writeTestWorkspaceTOML(t, paths, "muse-local", `provider = "muse"
mode = "two-way"
machine = "workstation"
skills = ["pub-skill"]
`)

	// Seed pending pushes: valid INSTRUCTIONS.md to ob-claude, plus disallowed routines/daily.md to ob-codex.
	pending := []PendingAgentPushItem{
		{
			PushID:   "10000000000000000000000000000001",
			Slug:     "ob-claude",
			Provider: coreagents.ProviderOpenBot,
			Machine:  "workstation",
			PlanHash: "h1",
			Files: []coreagents.RemoteFile{
				{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "# Pushed To Claude MD\n"},
			},
		},
		{
			PushID:   "10000000000000000000000000000002",
			Slug:     "ob-codex",
			Provider: coreagents.ProviderOpenBot,
			Machine:  "workstation",
			PlanHash: "h2",
			Files: []coreagents.RemoteFile{
				{RelPath: "routines/daily.md", Kind: coreagents.FileKindRoutine, Content: "# Denied Routine\n"},
			},
		},
	}

	type ackRec struct {
		PushID string `json:"push_id"`
		OK     bool   `json:"ok"`
		Error  string `json:"error"`
	}
	var (
		mu   sync.Mutex
		acks = make(map[string]ackRec)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/agents/pending-pushes":
			if encErr := json.NewEncoder(w).Encode(map[string]any{"machine": "workstation", "pushes": pending}); encErr != nil {
				t.Errorf("encode pending-pushes: %v", encErr)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/agents/push-ack":
			var rec ackRec
			if decErr := json.NewDecoder(r.Body).Decode(&rec); decErr != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			acks[rec.PushID] = rec
			mu.Unlock()
			if encErr := json.NewEncoder(w).Encode(map[string]any{"ok": true}); encErr != nil {
				t.Errorf("encode push-ack: %v", encErr)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := Config{
		Hub:      srv.URL,
		ClientID: "cid-1",
		Token:    NewSecretString("tok-1"),
		Machine:  "workstation",
		Agents: []AgentSyncEntry{
			{Slug: "ob-claude", Provider: "openbot", DataDir: obDataDir, ExternalID: "ag-claude", AllowPush: true},
			{Slug: "ob-codex", Provider: "openbot", DataDir: obDataDir, ExternalID: "ag-codex", AllowPush: true},
			{Slug: "ob-backup", Provider: "openbot", DataDir: obDataDir, ExternalID: "ag-codex", AllowPush: true},
			{Slug: "grok-local", Provider: "grokbot", DataDir: grokDir, AllowPush: true},
			{Slug: "muse-local", Provider: "muse", DataDir: museDir, AllowPush: true},
		},
	}

	// 1. Pending pushes: ob-claude INSTRUCTIONS.md succeeds (writes CLAUDE.md + 0600 replaced backup), ob-codex routines/daily.md refused.
	applied, err := runPendingAgentPushes(context.Background(), paths, cfg, NewHubHTTPClientWith(srv.Client()), "")
	if err != nil {
		t.Fatalf("runPendingAgentPushes: %v", err)
	}
	if applied != 1 {
		t.Fatalf("applied = %d, want 1; acks=%+v", applied, acks)
	}
	if !acks["10000000000000000000000000000001"].OK {
		t.Fatalf("expected ob-claude INSTRUCTIONS.md push OK, got %+v", acks["10000000000000000000000000000001"])
	}
	if acks["10000000000000000000000000000002"].OK {
		t.Fatalf("expected ob-codex routines/daily.md push refused, got %+v", acks["10000000000000000000000000000002"])
	}
	if got, rErr := os.ReadFile(filepath.Join(claudeWS, "CLAUDE.md")); rErr != nil || string(got) != "# Pushed To Claude MD\n" { //nolint:gosec // test file
		t.Fatalf("claudeWS CLAUDE.md = %q err=%v", string(got), rErr)
	}
	if _, statErr := os.Lstat(filepath.Join(claudeWS, "AGENTS.md")); !os.IsNotExist(statErr) {
		t.Fatalf("expected claudeWS AGENTS.md not created when CLAUDE.md existed")
	}

	// 2. Native per-agent skills sync across OpenBot (Claude + Codex), GrokBot, and Muse.
	synced, err := syncAgentNativeSkills(context.Background(), paths, cfg, "", sqlite3Bin)
	if err != nil {
		t.Fatalf("syncAgentNativeSkills: %v", err)
	}
	if synced != 5 {
		t.Fatalf("synced = %d, want 5 (2 claude + 1 codex + 1 grok + 1 muse)", synced)
	}
	for _, wantPath := range []string{
		filepath.Join(claudeWS, ".claude", "skills", "priv-skill", "SKILL.md"),
		filepath.Join(claudeWS, ".claude", "skills", "pub-skill", "SKILL.md"),
		filepath.Join(claudeWS, ".claude", "skills", "priv-skill", agents.MixtapeSkillMarkerFile),
		filepath.Join(codexWS, ".agents", "skills", "priv-skill", "SKILL.md"),
		filepath.Join(grokDir, "skills", "priv-skill", "SKILL.md"),
		filepath.Join(museDir, "skills", "pub-skill", "SKILL.md"),
	} {
		if _, statErr := os.Stat(wantPath); statErr != nil {
			t.Fatalf("expected materialized skill file %s: %v", wantPath, statErr)
		}
	}
	// ob-backup is in backup mode, so pub-skill must NOT be materialized into codexWS/.agents/skills.
	if _, statErr := os.Lstat(filepath.Join(codexWS, ".agents", "skills", "pub-skill")); !os.IsNotExist(statErr) {
		t.Fatalf("backup-mode workspace must not materialize skills into native folder")
	}

	// 3. Remove priv-skill from ob-claude workspace.toml -> pruned cleanly on next sync.
	writeTestWorkspaceTOML(t, paths, "ob-claude", `provider = "openbot"
mode = "two-way"
machine = "workstation"
external_id = "ag-claude"
provider_name = "claude"
skills = ["pub-skill"]
`)
	prunedCount, err := syncAgentNativeSkills(context.Background(), paths, cfg, "ob-claude", sqlite3Bin)
	if err != nil {
		t.Fatalf("syncAgentNativeSkills(prune): %v", err)
	}
	if prunedCount != 1 {
		t.Fatalf("prunedCount = %d, want 1", prunedCount)
	}
	if _, statErr := os.Lstat(filepath.Join(claudeWS, ".claude", "skills", "priv-skill")); !os.IsNotExist(statErr) {
		t.Fatalf("expected removed priv-skill pruned from claudeWS/.claude/skills")
	}
	if _, statErr := os.Stat(filepath.Join(claudeWS, ".claude", "skills", "pub-skill", "SKILL.md")); statErr != nil {
		t.Fatalf("expected pub-skill preserved in claudeWS/.claude/skills: %v", statErr)
	}

	// 4. openbot.db MUST remain byte-for-byte identical throughout push + skill materialization.
	dbAfter, err := os.ReadFile(dbPath) //nolint:gosec // test file
	if err != nil {
		t.Fatalf("read openbot.db after: %v", err)
	}
	if !bytes.Equal(dbBefore, dbAfter) {
		t.Fatalf("openbot.db was modified during client OpenBot push / native skills sync!")
	}
}

func TestRunLocalAgentsSyncSurfacesNativeSkillsErrorsAndExternalIDPrecedence(t *testing.T) {
	sqlite3Bin := agents.FindSQLite3Binary()
	if sqlite3Bin == "" {
		t.Skip("sqlite3 binary not installed")
	}

	home := t.TempDir()
	paths := NewPaths(home)
	obDataDir := filepath.Join(home, "openbot-data")
	wsBadLock := filepath.Join(home, "ws-bad-lock")
	wsGood := filepath.Join(home, "ws-good")
	grokSymDir := filepath.Join(home, "grok-sym")
	for _, d := range []string{obDataDir, filepath.Join(wsBadLock, ".openbot"), wsGood, grokSymDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// Seed OpenBot DB with two agents (ag-bad-lock and ag-good).
	dbPath := filepath.Join(obDataDir, "openbot.db")
	seedSQL := `
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  name TEXT,
  provider TEXT,
  workspace_path TEXT,
  agent_json TEXT
);
INSERT INTO projection_agents VALUES
  ('ag-bad-lock', 'Bad Lock', 'codex', '` + wsBadLock + `', '{}'),
  ('ag-good', 'Good Bot', 'codex', '` + wsGood + `', '{}');
`
	cmd := exec.CommandContext(context.Background(), sqlite3Bin, dbPath, seedSQL) //nolint:gosec // test helper
	if out, cErr := cmd.CombinedOutput(); cErr != nil {
		t.Fatalf("seed openbot.db: %v\n%s", cErr, string(out))
	}
	// Write corrupt skills-lock.json in wsBadLock.
	if err := os.WriteFile(filepath.Join(wsBadLock, ".openbot", "skills-lock.json"), []byte(`{"skills": null}`), 0o600); err != nil {
		t.Fatalf("write corrupt skills-lock.json: %v", err)
	}
	// Create symlinked skills dir in grokSymDir.
	if err := os.Symlink(t.TempDir(), filepath.Join(grokSymDir, "skills")); err != nil {
		t.Fatalf("symlink grok skills: %v", err)
	}

	// Seed synced skill catalog.
	skillDir := filepath.Join(paths.Sources, "knowledge", "skills", "demo-skill")
	if err := os.MkdirAll(skillDir, 0o750); err != nil {
		t.Fatalf("mkdir demo-skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# Demo Skill\n"), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	writeTestWorkspaceTOML(t, paths, "ob-bad", `provider = "openbot"
mode = "two-way"
machine = "workstation"
external_id = "ag-bad-lock"
provider_name = "codex"
skills = ["demo-skill"]
`)
	// wsCfg.ExternalID ("ag-good") must take precedence over stale client.toml Entry.ExternalID ("ag-bad-lock").
	writeTestWorkspaceTOML(t, paths, "ob-good", `provider = "openbot"
mode = "two-way"
machine = "workstation"
external_id = "ag-good"
provider_name = "codex"
skills = ["demo-skill"]
`)
	writeTestWorkspaceTOML(t, paths, "grok-sym", `provider = "grokbot"
mode = "two-way"
machine = "workstation"
skills = ["demo-skill"]
`)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/agents/sync":
			if _, wErr := w.Write([]byte(`{"ok":true,"slug":"ob-bad","written":0,"skipped":0,"conflicted":0,"removed":0}`)); wErr != nil {
				t.Errorf("write sync resp: %v", wErr)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/agents/pending-pushes":
			if _, wErr := w.Write([]byte(`{"machine":"workstation","pushes":[]}`)); wErr != nil {
				t.Errorf("write pending-pushes resp: %v", wErr)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := Config{
		Hub:      srv.URL,
		ClientID: "cid-1",
		Token:    NewSecretString("tok-1"),
		Machine:  "workstation",
		Agents: []AgentSyncEntry{
			{Slug: "ob-bad", Provider: "openbot", DataDir: obDataDir, ExternalID: "ag-bad-lock", AllowPush: true},
			{Slug: "ob-good", Provider: "openbot", DataDir: obDataDir, ExternalID: "ag-bad-lock", AllowPush: true},
			{Slug: "grok-sym", Provider: "grokbot", DataDir: grokSymDir, AllowPush: true},
		},
	}
	if err := cfg.Save(paths.Config); err != nil {
		t.Fatalf("save client.toml: %v", err)
	}

	// 1. RunLocalAgentsSync MUST return an error on corrupt skills-lock.json!
	var stdout, stderr bytes.Buffer
	err := RunLocalAgentsSync(context.Background(), paths, NewHubHTTPClientWith(srv.Client()), []string{"--slug", "ob-bad", "--sqlite3", sqlite3Bin}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "skills-lock.json") {
		t.Fatalf("expected RunLocalAgentsSync to fail on corrupt skills-lock.json, got %v", err)
	}

	// 2. RunLocalAgentsSync MUST return an error on symlinked native skills directory!
	stdout.Reset()
	stderr.Reset()
	err = RunLocalAgentsSync(context.Background(), paths, NewHubHTTPClientWith(srv.Client()), []string{"--slug", "grok-sym", "--sqlite3", sqlite3Bin}, &stdout, &stderr)
	if err == nil || !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("expected RunLocalAgentsSync to fail with ErrSymlink, got %v", err)
	}

	// 3. syncAgentNativeSkills across all workspaces continues past failing workspaces,
	//    surfaces joined errors, AND honors wsCfg.ExternalID ("ag-good") over stale entry.ExternalID!
	synced, joinErr := syncAgentNativeSkills(context.Background(), paths, cfg, "", sqlite3Bin)
	if joinErr == nil {
		t.Fatalf("expected joined error from failing workspaces")
	}
	if !strings.Contains(joinErr.Error(), "ob-bad") || !errors.Is(joinErr, safefs.ErrSymlink) {
		t.Fatalf("expected both ob-bad and grok-sym errors in joined error, got %v", joinErr)
	}
	if synced != 1 {
		t.Fatalf("expected healthy workspace ob-good to still sync 1 skill, got synced=%d", synced)
	}
	if _, statErr := os.Stat(filepath.Join(wsGood, ".agents", "skills", "demo-skill", "SKILL.md")); statErr != nil {
		t.Fatalf("expected demo-skill materialized into wsGood (proving wsCfg.ExternalID precedence): %v", statErr)
	}
}

func TestDaemonSkipsDotWorkspaces(t *testing.T) {
	home := t.TempDir()
	paths := Paths{
		Home:    home,
		Config:  filepath.Join(home, ".config", "mixtape", "client.toml"),
		Sources: filepath.Join(home, ".local", "share", "mixtape"),
		State:   filepath.Join(home, ".local", "state", "mixtape-client", "state.json"),
	}
	wsDir := filepath.Join(paths.Sources, "knowledge", "workspaces", "dot-main")
	if err := os.MkdirAll(wsDir, 0o750); err != nil {
		t.Fatalf("mkdir dot workspace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "workspace.toml"), []byte("provider = \"dot\"\nmode = \"backup\"\nmachine = \"workstation\"\n"), 0o600); err != nil {
		t.Fatalf("write dot workspace.toml: %v", err)
	}

	cfg := Config{
		Hub:      "https://hub.example.test",
		ClientID: "cid-dot",
		Token:    NewSecretString("tok-dot"),
		Machine:  "workstation",
		Agents: []AgentSyncEntry{
			{Slug: "dot-main", Provider: "dot", AllowPush: true},
		},
	}

	// 1. Auto-discovery never creates a local pull entry for dot workspaces.
	if disc := discoverSyncedAgentEntries(paths, cfg); len(disc) != 0 {
		t.Fatalf("discoverSyncedAgentEntries returned %+v for dot workspace, want empty", disc)
	}

	// 2. hasOptInPushEntries ignores misconfigured dot entries so daemon never polls pending-pushes.
	if hasOptInPushEntries(cfg.Agents) {
		t.Fatal("hasOptInPushEntries must ignore dot entries")
	}

	// 3. Explicit syncOneAgentEntryWithPaths fails closed with a clear message for dot.
	if _, err := syncOneAgentEntryWithPaths(context.Background(), paths, cfg, NewHubHTTPClient(), cfg.Agents[0], ""); err == nil || !strings.Contains(err.Error(), "backup_agent_workspace") {
		t.Fatalf("syncOneAgentEntryWithPaths(dot) err = %v, want backup_agent_workspace refusal", err)
	}
}
