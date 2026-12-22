//go:build unix

package agents

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/safefs"
)

func requireSQLite3(t *testing.T) string {
	t.Helper()
	bin := FindSQLite3Binary()
	if bin == "" {
		t.Skip("sqlite3 binary not available on this host")
	}
	return bin
}

func execSQLiteSeed(t *testing.T, sqlite3Bin, dbPath, sql string) {
	t.Helper()
	//nolint:gosec // G204: test-only sqlite3 seeding on a temporary path.
	cmd := exec.CommandContext(context.Background(), sqlite3Bin, dbPath)
	cmd.Stdin = strings.NewReader(sql)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("seed sqlite3 %s failed: %v\n%s", dbPath, err, string(out))
	}
}

func seedRealisticOpenBotDB(t *testing.T, sqlite3Bin, dbPath string) {
	t.Helper()
	fakeGHQueryTok := "ghp_" + "1234567890abcdefghijklmnopqrstuvwxyz"
	fakeGHEnvTok := "ghp_" + "NEVERLEAK666666666666666666666666"
	fakeOpenAITok := "sk-proj-" + "fake1234567890abcdefghijklmnop"
	seedSQL := `
CREATE TABLE projection_agents (
  id TEXT PRIMARY KEY,
  slug TEXT,
  name TEXT,
  description TEXT,
  role TEXT,
  system_prompt TEXT,
  model TEXT,
  provider TEXT,
  status TEXT,
  updated_at TEXT,
  deleted_at TEXT
);
CREATE TABLE projection_agent_memories (
  id TEXT PRIMARY KEY,
  agent_id TEXT,
  slug TEXT,
  title TEXT,
  category TEXT,
  content TEXT,
  updated_at TEXT,
  deleted_at TEXT
);
CREATE TABLE projection_channel_memories (
  id TEXT PRIMARY KEY,
  channel_id TEXT,
  channel_name TEXT,
  agent_id TEXT,
  platform TEXT,
  slug TEXT,
  title TEXT,
  content TEXT,
  updated_at TEXT,
  deleted_at TEXT
);
CREATE TABLE projection_mcp_servers (
  id TEXT PRIMARY KEY,
  name TEXT,
  transport TEXT,
  url TEXT,
  command TEXT,
  headers_json TEXT,
  env_json TEXT,
  enabled INTEGER,
  status TEXT,
  updated_at TEXT,
  deleted_at TEXT
);

INSERT INTO projection_agents VALUES (
  'ob-agent-1', 'ops-bot', 'Ops Assistant', 'Handles daily operations', 'operator',
  'Always verify backups before deploying.', 'claude-sonnet-4-6', 'anthropic', 'active',
  '2026-12-20T10:00:00Z', NULL
);
INSERT INTO projection_agents VALUES (
  'ob-agent-deleted', 'old-bot', 'Deleted Bot', 'Should be skipped', 'operator',
  'Deleted prompt', 'gpt-5', 'openai', 'deleted',
  '2026-12-01T10:00:00Z', '2026-12-02T10:00:00Z'
);

INSERT INTO projection_agent_memories VALUES (
  'mem-1', 'ob-agent-1', 'deploy-checklist', 'Deploy Checklist', 'runbook',
  'Run smoke checks after rollout.', '2026-12-20T11:00:00Z', NULL
);
INSERT INTO projection_agent_memories VALUES (
  'mem-2', 'ob-agent-1', 'leaky-note', 'Leaky Note', 'notes',
  'Safe line one.' || char(10) || 'OPENAI_API_KEY=` + fakeOpenAITok + `' || char(10) || 'Safe line two.',
  '2026-12-20T11:30:00Z', NULL
);

INSERT INTO projection_channel_memories VALUES (
  'ch-1', 'C012345', 'ops-alerts', 'ob-agent-1', 'slack', 'ops-alerts',
  'Ops Alerts Channel', 'Escalate P0 alerts immediately.', '2026-12-20T12:00:00Z', NULL
);

INSERT INTO projection_mcp_servers VALUES (
  'mcp-1', 'linear', 'http', 'https://user:superpass@mcp.linear.example/sse?api_key=` + fakeGHQueryTok + `',
  '', '{"Authorization":"Bearer sk-live-NEVERLEAK999999999999999999"}', '{"LINEAR_TOKEN":"lin_api_NEVERLEAK888888888888888888"}',
  1, 'connected', '2026-12-20T12:30:00Z', NULL
);
INSERT INTO projection_mcp_servers VALUES (
  'mcp-2', 'github', 'stdio', '', 'gh-mcp-server',
  '{"X-Secret":"whsec_NEVERLEAK777777777777777777"}', '{"GITHUB_TOKEN":"` + fakeGHEnvTok + `"}',
  0, 'disabled', '2026-12-20T12:40:00Z', NULL
);
`
	execSQLiteSeed(t, sqlite3Bin, dbPath, seedSQL)
}

func TestCollectOpenBotSnapshotFullAndSecretRedaction(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, openbotDBFilename)
	seedRealisticOpenBotDB(t, sqlite3Bin, dbPath)

	wsDir := filepath.Join(dataDir, "workspace")
	for _, dir := range []string{
		filepath.Join(wsDir, ".agents", "skills", "deploy-helper"),
		filepath.Join(wsDir, ".claude", "skills", "triage-bot"),
		filepath.Join(wsDir, ".openbot"),
	} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(filepath.Join(wsDir, "AGENTS.md"), []byte("Keep replies concise and verifiable.\n"), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	// OpenBot management metadata files that must be skipped from skills inventory.
	if err := os.WriteFile(filepath.Join(wsDir, ".agents", "skills", ".openbot-managed.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write .openbot-managed.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, ".openbot", "skills-lock.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write skills-lock.json: %v", err)
	}

	fixedNow := time.Unix(1700001000, 0)
	snap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		SQLite3Bin: sqlite3Bin,
		Now:        func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot: %v", err)
	}
	if snap.Provider != coreagents.ProviderOpenBot {
		t.Fatalf("expected provider openbot, got %q", snap.Provider)
	}
	if !snap.CompleteInventory {
		t.Fatalf("expected CompleteInventory=true for clean read")
	}
	if snap.ExternalID != "ob-agent-1" {
		t.Fatalf("expected detected ExternalID=ob-agent-1, got %q", snap.ExternalID)
	}

	byPath := make(map[string]coreagents.RemoteFile, len(snap.Files))
	for _, f := range snap.Files {
		byPath[f.RelPath] = f
		if line, hasSecret := secret.FirstLine(f.Content); hasSecret {
			t.Fatalf("file %s still contains secret-shaped line %d:\n%s", f.RelPath, line, f.Content)
		}
		for _, forbidden := range []string{
			"NEVERLEAK",
			"sk-proj-fake1234567890",
			"superpass",
			"ghp_1234567890",
			"headers_json\":",
		} {
			if strings.Contains(f.Content, forbidden) {
				t.Fatalf("file %s leaked forbidden string %q:\n%s", f.RelPath, forbidden, f.Content)
			}
		}
	}

	instr, ok := byPath[coreagents.InstructionsFile]
	if !ok {
		t.Fatalf("missing INSTRUCTIONS.md in snapshot: %+v", snap.Files)
	}
	if !strings.Contains(instr.Content, "Ops Assistant") || !strings.Contains(instr.Content, "Keep replies concise") {
		t.Fatalf("unexpected INSTRUCTIONS.md content:\n%s", instr.Content)
	}
	if strings.Contains(instr.Content, "Deleted Bot") {
		t.Fatalf("deleted agent row must be excluded:\n%s", instr.Content)
	}

	if _, hasDeploy := byPath["memory/deploy-checklist.md"]; !hasDeploy {
		t.Fatalf("missing memory/deploy-checklist.md")
	}
	leaky, hasLeaky := byPath["memory/leaky-note.md"]
	if !hasLeaky {
		t.Fatalf("missing memory/leaky-note.md")
	}
	if !strings.Contains(leaky.Content, redactedLineMarker) || !strings.Contains(leaky.Content, "Safe line one.") {
		t.Fatalf("expected secret line redacted while keeping safe lines:\n%s", leaky.Content)
	}

	if _, hasChan := byPath["channels/ops-alerts.md"]; !hasChan {
		t.Fatalf("missing channels/ops-alerts.md")
	}

	mcpDoc, ok := byPath[coreagents.MCPServersFile]
	if !ok {
		t.Fatalf("missing mcp-servers.md")
	}
	if !strings.Contains(mcpDoc.Content, "linear") || !strings.Contains(mcpDoc.Content, "https://mcp.linear.example/sse") {
		t.Fatalf("expected sanitized MCP URL in mcp-servers.md:\n%s", mcpDoc.Content)
	}

	skillsDoc, ok := byPath[coreagents.SkillsDocFile]
	if !ok {
		t.Fatalf("missing skills.md")
	}
	if !strings.Contains(skillsDoc.Content, "deploy-helper") || !strings.Contains(skillsDoc.Content, "triage-bot") {
		t.Fatalf("expected workspace skills in skills.md:\n%s", skillsDoc.Content)
	}
	if strings.Contains(skillsDoc.Content, "openbot-managed") || strings.Contains(skillsDoc.Content, "skills-lock") {
		t.Fatalf("openbot metadata files must not appear in skills.md:\n%s", skillsDoc.Content)
	}

	// Verify OpenBotProvider implements backup-only pull and refuses Push.
	prov := &OpenBotProvider{DataDir: dataDir, SQLite3Bin: sqlite3Bin}
	if !prov.Capabilities().CanPull || prov.Capabilities().CanPush {
		t.Fatalf("unexpected provider capabilities: %+v", prov.Capabilities())
	}
	if pErr := prov.Push(context.Background(), coreagents.WorkspaceConfig{Slug: "ob", Provider: coreagents.ProviderOpenBot, Mode: coreagents.SyncModeBackup}, nil, snap.Files); pErr == nil {
		t.Fatalf("expected Push to fail in Phase 1 backup-only mode")
	}
}

func TestCollectOpenBotSymlinkRefusalAndPartialInventory(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)

	// 1. Symlinked openbot.db MUST be refused with ErrSymlink.
	dir1 := t.TempDir()
	outsideDB := filepath.Join(t.TempDir(), "real.db")
	seedRealisticOpenBotDB(t, sqlite3Bin, outsideDB)
	if err := os.Symlink(outsideDB, filepath.Join(dir1, openbotDBFilename)); err != nil {
		t.Fatalf("symlink db: %v", err)
	}
	if _, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dir1,
		SQLite3Bin: sqlite3Bin,
	}); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("expected ErrSymlink for symlinked openbot.db, got %v", err)
	}

	// 2. Symlinked WAL sidecar MUST be refused with ErrSymlink.
	dir2 := t.TempDir()
	db2 := filepath.Join(dir2, openbotDBFilename)
	seedRealisticOpenBotDB(t, sqlite3Bin, db2)
	walDecoy := filepath.Join(t.TempDir(), "wal")
	if err := os.WriteFile(walDecoy, []byte("x"), 0o600); err != nil {
		t.Fatalf("write wal decoy: %v", err)
	}
	if err := os.Symlink(walDecoy, filepath.Join(dir2, openbotDBFilename+"-wal")); err != nil {
		t.Fatalf("symlink wal: %v", err)
	}
	if _, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dir2,
		SQLite3Bin: sqlite3Bin,
	}); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("expected ErrSymlink for symlinked WAL sidecar, got %v", err)
	}

	// 3. Symlinked workspace/AGENTS.md must NEVER be read and must force CompleteInventory=false.
	dir3 := t.TempDir()
	seedRealisticOpenBotDB(t, sqlite3Bin, filepath.Join(dir3, openbotDBFilename))
	ws3 := filepath.Join(dir3, "workspace")
	if err := os.MkdirAll(ws3, 0o750); err != nil {
		t.Fatalf("mkdir ws3: %v", err)
	}
	secretFile := filepath.Join(t.TempDir(), "host-secret.txt")
	if err := os.WriteFile(secretFile, []byte("TOP_SECRET_HOST_CONTENT_DO_NOT_READ\n"), 0o600); err != nil {
		t.Fatalf("write secretFile: %v", err)
	}
	if err := os.Symlink(secretFile, filepath.Join(ws3, "AGENTS.md")); err != nil {
		t.Fatalf("symlink AGENTS.md: %v", err)
	}
	snap3, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dir3,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot with symlinked AGENTS.md: %v", err)
	}
	if snap3.CompleteInventory {
		t.Fatalf("expected CompleteInventory=false when workspace/AGENTS.md is a symlink")
	}
	for _, f := range snap3.Files {
		if strings.Contains(f.Content, "TOP_SECRET_HOST_CONTENT_DO_NOT_READ") {
			t.Fatalf("symlinked AGENTS.md content leaked into %s", f.RelPath)
		}
	}

	// 4. Missing openbot.db degrades cleanly with CompleteInventory=false.
	dir4 := t.TempDir()
	snap4, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dir4,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot missing DB: %v", err)
	}
	if snap4.CompleteInventory {
		t.Fatalf("expected CompleteInventory=false when openbot.db is absent")
	}

	// 5. Empty/minimal DB (no OpenBot tables yet) degrades cleanly without crashing.
	dir5 := t.TempDir()
	execSQLiteSeed(t, sqlite3Bin, filepath.Join(dir5, openbotDBFilename), "CREATE TABLE unrelated (id INTEGER PRIMARY KEY);")
	snap5, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dir5,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot unrelated schema: %v", err)
	}
	if !snap5.CompleteInventory || len(snap5.Files) != 0 {
		t.Fatalf("expected clean empty snapshot, got complete=%v files=%d", snap5.CompleteInventory, len(snap5.Files))
	}
}
