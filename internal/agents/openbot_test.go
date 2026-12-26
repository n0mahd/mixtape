//go:build unix

package agents

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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
	if !strings.Contains(instr.Content, "Keep replies concise") {
		t.Fatalf("unexpected INSTRUCTIONS.md content:\n%s", instr.Content)
	}
	profile, ok := byPath["agent-profile.md"]
	if !ok || !strings.Contains(profile.Content, "Ops Assistant") {
		t.Fatalf("unexpected agent-profile.md content: ok=%v content=%q", ok, profile.Content)
	}
	if strings.Contains(instr.Content, "Deleted Bot") || strings.Contains(profile.Content, "Deleted Bot") {
		t.Fatalf("deleted agent row must be excluded:\ninstr=%s\nprofile=%s", instr.Content, profile.Content)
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
	// When the 4 routine/trigger tables are absent, 0 routines are emitted cleanly with CompleteInventory=true.
	for _, f := range snap.Files {
		if f.Kind == coreagents.FileKindRoutine || strings.HasPrefix(f.RelPath, coreagents.RoutinesDir+"/") {
			t.Fatalf("expected 0 routine files when routine tables are absent, got %+v", f)
		}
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

	// Verify OpenBotProvider supports safe file-only INSTRUCTIONS.md push and refuses non-INSTRUCTIONS files.
	prov := &OpenBotProvider{DataDir: dataDir, SQLite3Bin: sqlite3Bin}
	if !prov.Capabilities().CanPull || !prov.Capabilities().CanPush {
		t.Fatalf("unexpected provider capabilities: %+v", prov.Capabilities())
	}
	if pErr := prov.Push(context.Background(), coreagents.WorkspaceConfig{Slug: "ob", Provider: coreagents.ProviderOpenBot, Mode: coreagents.SyncModeTwoWay}, nil, snap.Files); pErr == nil {
		t.Fatalf("expected Push to refuse snapshot containing non-INSTRUCTIONS files")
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

	// 5. Non-empty DB with zero recognized projection_* tables degrades cleanly with CompleteInventory=false.
	dir5 := t.TempDir()
	execSQLiteSeed(t, sqlite3Bin, filepath.Join(dir5, openbotDBFilename), "CREATE TABLE unrelated (id INTEGER PRIMARY KEY);")
	snap5, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dir5,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot unrelated schema: %v", err)
	}
	if snap5.CompleteInventory || len(snap5.Files) != 0 {
		t.Fatalf("expected incomplete empty snapshot for unrecognized schema, got complete=%v files=%d", snap5.CompleteInventory, len(snap5.Files))
	}
}

func TestCollectOpenBotMultilinePEMAndContinuedSecretRedaction(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, openbotDBFilename)

	pemBegin := "-----BEGIN " + "PRIVATE KEY-----"
	pemEnd := "-----END " + "PRIVATE KEY-----"
	opensshBegin := "-----BEGIN " + "OPENSSH PRIVATE KEY-----"
	pemBody1 := "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj"
	pemBody2 := "MzEfYyjiWA4R4/M2bS1+fWIcPm15j2R9N4n8v7kLpQ2rStUvWxYz0123456789ab"
	pemBody3 := "cdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+/=="
	untermBody1 := "b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtz"
	untermBody2 := "c2gtZWQyNTUxOQAAACB99887766554433221100aabbccddeeff001122334455="
	wsPemBody1 := "MHcCAQEEIPWorkspacePrivateKeyBodyLineOne1234567890ABCDEFGHIJKLMN"
	wsPemBody2 := "oAoGCCqGSM49AwEHoUQDQgAEWorkspacePrivateKeyBodyLineTwo987654321="
	continuedSuffix := "9876543210zyxwvutsrqponmlk"
	backslashSuffix := "backslashVal9876543210ab"
	heredocBody := "HEREDOC_BODY_PAYLOAD_123456"

	seedSQL := `
CREATE TABLE projection_agents (
  id TEXT PRIMARY KEY,
  name TEXT,
  system_prompt TEXT,
  updated_at TEXT
);
CREATE TABLE projection_agent_memories (
  id TEXT PRIMARY KEY,
  agent_id TEXT,
  slug TEXT,
  title TEXT,
  content TEXT,
  updated_at TEXT
);
INSERT INTO projection_agents VALUES ('a1', 'SecBot', 'Stay safe.', '2026-12-20T10:00:00Z');
INSERT INTO projection_agent_memories VALUES (
  'm-pem', 'a1', 'pem-memory', 'PEM Memory',
  'Before PEM.' || char(10) ||
  '` + pemBegin + `' || char(10) ||
  '` + pemBody1 + `' || char(10) ||
  '` + pemBody2 + `' || char(10) ||
  '` + pemBody3 + `' || char(10) ||
  '` + pemEnd + `' || char(10) ||
  'After PEM.',
  '2026-12-20T11:00:00Z'
);
INSERT INTO projection_agent_memories VALUES (
  'm-unterm', 'a1', 'unterminated-pem', 'Unterminated PEM',
  'Header note.' || char(10) ||
  '` + opensshBegin + `' || char(10) ||
  'Proc-Type: 4,ENCRYPTED' || char(10) ||
  'DEK-Info: AES-128-CBC,0123456789ABCDEF' || char(10) ||
  char(10) ||
  '` + untermBody1 + `' || char(10) ||
  '` + untermBody2 + `' || char(10) ||
  'Trailing safe prose after unterminated PEM.',
  '2026-12-20T11:05:00Z'
);
INSERT INTO projection_agent_memories VALUES (
  'm-cont', 'a1', 'continued-secrets', 'Continued Secrets',
  'Keep top.' || char(10) ||
  'token = ("sk-proj-"' || char(10) ||
  '    "` + continuedSuffix + `")' || char(10) ||
  'API_KEY=\' || char(10) ||
  '` + backslashSuffix + `' || char(10) ||
  'SECRET_KEY=$(cat <<EOF' || char(10) ||
  '` + heredocBody + `' || char(10) ||
  'EOF' || char(10) ||
  'Keep bottom.',
  '2026-12-20T11:10:00Z'
);
`
	execSQLiteSeed(t, sqlite3Bin, dbPath, seedSQL)

	wsDir := filepath.Join(dataDir, "workspace")
	if err := os.MkdirAll(wsDir, 0o750); err != nil {
		t.Fatalf("mkdir wsDir: %v", err)
	}
	wsAgentsMD := strings.Join([]string{
		"Workspace safe top line.",
		"-----begin ec private key-----",
		wsPemBody1,
		wsPemBody2,
		"-----end ec private key-----",
		"Workspace safe bottom line.",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(wsDir, "AGENTS.md"), []byte(wsAgentsMD), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}

	snap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot: %v", err)
	}

	byPath := make(map[string]coreagents.RemoteFile, len(snap.Files))
	forbidden := []string{
		pemBody1, pemBody2, pemBody3,
		untermBody1, untermBody2,
		wsPemBody1, wsPemBody2,
		"BEGIN " + "PRIVATE KEY", "END " + "PRIVATE KEY",
		"BEGIN " + "OPENSSH PRIVATE KEY",
		"begin ec private key", "end ec private key",
		continuedSuffix,
		backslashSuffix,
		heredocBody,
		"DEK-Info",
	}
	for _, f := range snap.Files {
		byPath[f.RelPath] = f
		if line, hit := secret.FirstLine(f.Content); hit {
			t.Fatalf("file %s still triggers secret.FirstLine at line %d:\n%s", f.RelPath, line, f.Content)
		}
		for _, bad := range forbidden {
			if strings.Contains(f.Content, bad) {
				t.Fatalf("file %s leaked forbidden secret fragment %q:\n%s", f.RelPath, bad, f.Content)
			}
		}
	}

	// Verify safe surrounding lines survive in PEM memory, unterminated PEM memory, continued memory, and AGENTS.md.
	if pemMem, ok := byPath["memory/pem-memory.md"]; !ok || !strings.Contains(pemMem.Content, "Before PEM.") || !strings.Contains(pemMem.Content, "After PEM.") {
		t.Fatalf("unexpected pem-memory.md: ok=%v content=%q", ok, pemMem.Content)
	}
	if untermMem, ok := byPath["memory/unterminated-pem.md"]; !ok || !strings.Contains(untermMem.Content, "Trailing safe prose after unterminated PEM.") {
		t.Fatalf("unexpected unterminated-pem.md: ok=%v content=%q", ok, untermMem.Content)
	}
	if contMem, ok := byPath["memory/continued-secrets.md"]; !ok || !strings.Contains(contMem.Content, "Keep top.") || !strings.Contains(contMem.Content, "Keep bottom.") {
		t.Fatalf("unexpected continued-secrets.md: ok=%v content=%q", ok, contMem.Content)
	}
	if instr, ok := byPath[coreagents.InstructionsFile]; !ok || !strings.Contains(instr.Content, "Workspace safe top line.") || !strings.Contains(instr.Content, "Workspace safe bottom line.") {
		t.Fatalf("unexpected INSTRUCTIONS.md: ok=%v content=%q", ok, instr.Content)
	}

	// Unterminated heredoc/quoted multiline secret fails closed (file omitted, CompleteInventory=false).
	dirFail := t.TempDir()
	dbFail := filepath.Join(dirFail, openbotDBFilename)
	execSQLiteSeed(t, sqlite3Bin, dbFail, `
CREATE TABLE projection_agent_memories (id TEXT PRIMARY KEY, slug TEXT, title TEXT, content TEXT);
INSERT INTO projection_agent_memories VALUES (
  'm-ambig', 'ambiguous-secret', 'Ambiguous Secret',
  'SECRET_KEY="sk-proj-1234567890abcdef' || char(10) || 'unterminated_second_line_value'
);
`)
	snapFail, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dirFail,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot ambiguous multiline: %v", err)
	}
	if snapFail.CompleteInventory {
		t.Fatalf("expected CompleteInventory=false when ambiguous secret file is omitted")
	}
	for _, f := range snapFail.Files {
		if f.RelPath == "memory/ambiguous-secret.md" || strings.Contains(f.Content, "unterminated_second_line_value") {
			t.Fatalf("ambiguous unterminated multiline secret file should have been omitted: %+v", f)
		}
	}
}

func TestCollectOpenBotJournalSidecarRefusalAndImmutableBlock(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)

	// 1. Symlinked openbot.db-journal MUST be refused with ErrSymlink.
	dirSym := t.TempDir()
	seedRealisticOpenBotDB(t, sqlite3Bin, filepath.Join(dirSym, openbotDBFilename))
	decoy := filepath.Join(t.TempDir(), "journal")
	if err := os.WriteFile(decoy, []byte("j"), 0o600); err != nil {
		t.Fatalf("write decoy: %v", err)
	}
	if err := os.Symlink(decoy, filepath.Join(dirSym, openbotDBFilename+"-journal")); err != nil {
		t.Fatalf("symlink journal: %v", err)
	}
	if _, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dirSym,
		SQLite3Bin: sqlite3Bin,
	}); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("expected ErrSymlink for symlinked openbot.db-journal, got %v", err)
	}

	// 2. FIFO openbot.db-journal MUST be refused with ErrNotRegular.
	dirFIFO := t.TempDir()
	seedRealisticOpenBotDB(t, sqlite3Bin, filepath.Join(dirFIFO, openbotDBFilename))
	if err := syscall.Mkfifo(filepath.Join(dirFIFO, openbotDBFilename+"-journal"), 0o600); err != nil {
		t.Fatalf("mkfifo journal: %v", err)
	}
	if _, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dirFIFO,
		SQLite3Bin: sqlite3Bin,
	}); !errors.Is(err, safefs.ErrNotRegular) {
		t.Fatalf("expected ErrNotRegular for FIFO openbot.db-journal, got %v", err)
	}

	// 3. Regular openbot.db-journal MUST block immutable=1 fallback in queryOpenBotSQLite.
	dirImm := t.TempDir()
	dbImm := filepath.Join(dirImm, openbotDBFilename)
	seedRealisticOpenBotDB(t, sqlite3Bin, dbImm)
	journalPath := filepath.Join(dirImm, openbotDBFilename+"-journal")
	if err := os.WriteFile(journalPath, []byte("hot-journal"), 0o600); err != nil {
		t.Fatalf("write journal: %v", err)
	}

	// Fake sqlite3 script: fails on normal path open (simulating read-only dir / lock),
	// succeeds ONLY if called with an immutable=1 URI.
	fakeBin := filepath.Join(t.TempDir(), "fake-sqlite3.sh")
	script := `#!/bin/sh
for arg in "$@"; do
  case "$arg" in
    *"immutable=1"*)
      printf '[{"ok":"immutable"}]\n'
      exit 0
      ;;
  esac
done
echo "database is locked" >&2
exit 1
`
	//nolint:gosec // G306: test-only executable wrapper script in t.TempDir().
	if err := os.WriteFile(fakeBin, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake sqlite3: %v", err)
	}

	root, err := safefs.OpenRootNoSymlinkAncestors(dirImm)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer closeQuiet(root)

	if openbotSidecarsAbsent(root) {
		t.Fatalf("expected openbotSidecarsAbsent=false while openbot.db-journal exists")
	}
	if _, qErr := queryOpenBotSQLite(context.Background(), fakeBin, root, dbImm, "SELECT 1;", DefaultSQLiteTimeout); qErr == nil {
		t.Fatalf("expected queryOpenBotSQLite to refuse immutable=1 fallback while openbot.db-journal exists")
	}

	// Removing openbot.db-journal restores immutable=1 fallback when all sidecars are absent.
	if rmErr := os.Remove(journalPath); rmErr != nil {
		t.Fatalf("remove journal: %v", rmErr)
	}
	if !openbotSidecarsAbsent(root) {
		t.Fatalf("expected openbotSidecarsAbsent=true once openbot.db-journal is removed")
	}
	rows, qErr := queryOpenBotSQLite(context.Background(), fakeBin, root, dbImm, "SELECT 1;", DefaultSQLiteTimeout)
	if qErr != nil || len(rows) != 1 || mapStr(rows[0], "ok") != "immutable" {
		t.Fatalf("expected immutable=1 fallback after journal removal, got rows=%v err=%v", rows, qErr)
	}
}

func TestCollectOpenBotRoutinesTriggersWebhookExclusionAndRedaction(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, openbotDBFilename)

	fakeRoutineTok := "sk-proj-" + "routineleak1234567890abcdef"
	sentinelCols := []string{
		"SENTINEL_HEADERS_JSON_NEVER_LEAK",
		"SENTINEL_ENV_JSON_NEVER_LEAK",
		"SENTINEL_SECRET_COL_NEVER_LEAK",
		"SENTINEL_TOKEN_COL_NEVER_LEAK",
		"SENTINEL_AUTH_COL_NEVER_LEAK",
		"SENTINEL_WEBHOOK_TOKEN_NEVER_LEAK",
		"SENTINEL_WEBHOOK_SECRET_NEVER_LEAK",
		"SENTINEL_ROUTINE_WEBHOOK_TABLE_NEVER_LEAK",
		"SENTINEL_CHANNEL_WEBHOOK_TABLE_NEVER_LEAK",
		"SENTINEL_GENERIC_WEBHOOK_TABLE_NEVER_LEAK",
	}

	seedSQL := `
CREATE TABLE projection_agents (
  id TEXT PRIMARY KEY,
  slug TEXT,
  name TEXT,
  system_prompt TEXT,
  updated_at TEXT
);
CREATE TABLE projection_agent_routines (
  id TEXT PRIMARY KEY,
  agent_id TEXT,
  slug TEXT,
  name TEXT,
  title TEXT,
  description TEXT,
  prompt TEXT,
  instructions TEXT,
  schedule TEXT,
  cron TEXT,
  timezone TEXT,
  enabled INTEGER,
  status TEXT,
  model TEXT,
  updated_at TEXT,
  deleted_at TEXT,
  headers_json TEXT,
  env_json TEXT,
  secret_value TEXT,
  token_value TEXT,
  auth_header TEXT,
  webhook_token TEXT,
  webhook_secret TEXT
);
CREATE TABLE projection_channel_routines (
  id TEXT PRIMARY KEY,
  agent_id TEXT,
  channel_id TEXT,
  channel_name TEXT,
  slug TEXT,
  name TEXT,
  title TEXT,
  description TEXT,
  prompt TEXT,
  enabled INTEGER,
  status TEXT,
  updated_at TEXT,
  deleted_at TEXT,
  webhook_token TEXT,
  webhook_secret TEXT
);
CREATE TABLE projection_routine_triggers (
  id TEXT PRIMARY KEY,
  routine_id TEXT,
  trigger_type TEXT,
  cron TEXT,
  timezone TEXT,
  interval_ms INTEGER,
  event TEXT,
  enabled INTEGER,
  status TEXT,
  updated_at TEXT,
  deleted_at TEXT,
  prompt TEXT,
  instructions TEXT,
  description TEXT,
  model TEXT,
  secret_key TEXT,
  auth_token TEXT
);
CREATE TABLE projection_channel_routine_triggers (
  id TEXT PRIMARY KEY,
  routine_id TEXT,
  channel_id TEXT,
  kind TEXT,
  schedule TEXT,
  timezone TEXT,
  enabled INTEGER,
  updated_at TEXT,
  deleted_at TEXT,
  prompt TEXT,
  instructions TEXT,
  description TEXT,
  model TEXT,
  webhook_secret TEXT
);
CREATE TABLE projection_routine_webhooks (
  id TEXT PRIMARY KEY,
  routine_id TEXT,
  url TEXT,
  webhook_token TEXT,
  webhook_secret TEXT
);
CREATE TABLE projection_channel_routine_webhooks (
  id TEXT PRIMARY KEY,
  routine_id TEXT,
  url TEXT,
  webhook_token TEXT,
  webhook_secret TEXT
);
CREATE TABLE projection_webhook_endpoints (
  id TEXT PRIMARY KEY,
  url TEXT,
  secret TEXT
);

INSERT INTO projection_agents VALUES ('ob-1', 'ops-bot', 'Ops Bot', 'Stay reliable.', '2026-12-20T09:00:00Z');

INSERT INTO projection_agent_routines VALUES (
  'rt-agent-1', 'ob-1', 'daily-brief', 'daily-brief', 'Daily Ops Brief',
  'Summarizes overnight alerts.',
  'Review overnight incidents.' || char(10) || 'OPENAI_API_KEY=` + fakeRoutineTok + `' || char(10) || 'Post concise summary.',
  'Always cite incident IDs.',
  '', '0 9 * * 1-5', 'America/New_York', 1, 'active', 'claude-sonnet-4-6',
  '2026-12-20T10:00:00Z', NULL,
  'SENTINEL_HEADERS_JSON_NEVER_LEAK',
  'SENTINEL_ENV_JSON_NEVER_LEAK',
  'SENTINEL_SECRET_COL_NEVER_LEAK',
  'SENTINEL_TOKEN_COL_NEVER_LEAK',
  'SENTINEL_AUTH_COL_NEVER_LEAK',
  'SENTINEL_WEBHOOK_TOKEN_NEVER_LEAK',
  'SENTINEL_WEBHOOK_SECRET_NEVER_LEAK'
);
INSERT INTO projection_agent_routines VALUES (
  'rt-agent-deleted', 'ob-1', 'deleted-routine', 'deleted-routine', 'Deleted Routine',
  'Should never appear.', 'Deleted body.', '', '', '', '', 0, 'deleted', '',
  '2026-12-10T10:00:00Z', '2026-12-11T10:00:00Z',
  '', '', '', '', '', '', ''
);

-- Deliberate slug collision with agent routine ('daily-brief') to verify collision-safe slugging.
INSERT INTO projection_channel_routines VALUES (
  'rt-chan-1', 'ob-1', 'C999', 'ops-war-room', 'daily-brief', 'daily-brief', 'War Room Digest',
  'Posts channel status.', 'Collect unresolved Sev-1 items.', 1, 'active',
  '2026-12-20T12:00:00Z', NULL,
  'SENTINEL_WEBHOOK_TOKEN_NEVER_LEAK',
  'SENTINEL_WEBHOOK_SECRET_NEVER_LEAK'
);

INSERT INTO projection_routine_triggers VALUES (
  'trig-2', 'rt-agent-1', 'interval', '', 'UTC', 3600000, '', 1, 'active',
  '2026-12-20T10:15:00Z', NULL, 'unused-prompt', 'unused-instructions', 'unused-description', 'unused-model',
  'SENTINEL_SECRET_COL_NEVER_LEAK', 'SENTINEL_TOKEN_COL_NEVER_LEAK'
);
INSERT INTO projection_routine_triggers VALUES (
  'trig-1', 'rt-agent-1', 'cron', '0 9 * * 1-5', 'America/New_York', NULL, '', 1, 'active',
  '2026-12-20T10:10:00Z', NULL, 'unused-prompt', 'unused-instructions', 'unused-description', 'unused-model',
  'SENTINEL_SECRET_COL_NEVER_LEAK', 'SENTINEL_TOKEN_COL_NEVER_LEAK'
);
INSERT INTO projection_channel_routine_triggers VALUES (
  'ctrig-1', 'rt-chan-1', 'C999', 'cron', '0 17 * * 5', 'America/New_York', 1,
  '2026-12-20T12:05:00Z', NULL, 'unused-prompt', 'unused-instructions', 'unused-description', 'unused-model',
  'SENTINEL_WEBHOOK_SECRET_NEVER_LEAK'
);

INSERT INTO projection_routine_webhooks VALUES ('wh-1', 'rt-agent-1', 'https://hooks.example.test/1', 'SENTINEL_ROUTINE_WEBHOOK_TABLE_NEVER_LEAK', 'SENTINEL_WEBHOOK_SECRET_NEVER_LEAK');
INSERT INTO projection_channel_routine_webhooks VALUES ('cwh-1', 'rt-chan-1', 'https://hooks.example.test/2', 'SENTINEL_CHANNEL_WEBHOOK_TABLE_NEVER_LEAK', 'SENTINEL_WEBHOOK_SECRET_NEVER_LEAK');
INSERT INTO projection_webhook_endpoints VALUES ('gwh-1', 'https://hooks.example.test/3', 'SENTINEL_GENERIC_WEBHOOK_TABLE_NEVER_LEAK');
`
	execSQLiteSeed(t, sqlite3Bin, dbPath, seedSQL)

	// Verify schema discovery & generated SQL never touch webhook tables or secret columns.
	dataRoot, err := safefs.OpenRootNoSymlinkAncestors(dataDir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer closeQuiet(dataRoot)

	schema, err := discoverOpenBotSchema(context.Background(), sqlite3Bin, dataRoot, dbPath, DefaultSQLiteTimeout)
	if err != nil {
		t.Fatalf("discoverOpenBotSchema: %v", err)
	}
	for _, forbiddenTable := range []string{
		"projection_routine_webhooks",
		"projection_channel_routine_webhooks",
		"projection_webhook_endpoints",
	} {
		if schema.tables[forbiddenTable] {
			t.Fatalf("schema discovery must never include webhook table %q", forbiddenTable)
		}
	}
	sqlScript := buildOpenBotSnapshotSQL(schema)
	for _, forbiddenSQL := range []string{
		"projection_routine_webhooks",
		"projection_channel_routine_webhooks",
		"projection_webhook",
		"headers_json",
		"env_json",
		"secret_value",
		"token_value",
		"auth_header",
		"webhook_token",
		"webhook_secret",
		"secret_key",
		"auth_token",
	} {
		if strings.Contains(sqlScript, forbiddenSQL) {
			t.Fatalf("generated SQL must never reference %q:\n%s", forbiddenSQL, sqlScript)
		}
	}
	for stmt := range strings.SplitSeq(sqlScript, "\n") {
		if !strings.Contains(stmt, "FROM projection_routine_triggers") && !strings.Contains(stmt, "FROM projection_channel_routine_triggers") {
			continue
		}
		for _, unusedCol := range []string{"AS prompt", "AS instructions", "AS description", "AS model"} {
			if strings.Contains(stmt, unusedCol) {
				t.Fatalf("trigger SELECT must not select unused column %q:\n%s", unusedCol, stmt)
			}
		}
	}

	snap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot: %v", err)
	}
	if !snap.CompleteInventory {
		t.Fatalf("expected CompleteInventory=true for clean routine collection")
	}

	byPath := make(map[string]coreagents.RemoteFile, len(snap.Files))
	for _, f := range snap.Files {
		byPath[f.RelPath] = f
		if line, hit := secret.FirstLine(f.Content); hit {
			t.Fatalf("file %s still contains secret at line %d:\n%s", f.RelPath, line, f.Content)
		}
		if strings.Contains(f.Content, fakeRoutineTok) {
			t.Fatalf("file %s leaked routine secret token:\n%s", f.RelPath, f.Content)
		}
		for _, sentinel := range sentinelCols {
			if strings.Contains(f.Content, sentinel) {
				t.Fatalf("file %s leaked excluded sentinel %q:\n%s", f.RelPath, sentinel, f.Content)
			}
		}
		if strings.Contains(f.Content, "Deleted Routine") {
			t.Fatalf("soft-deleted routine leaked into %s", f.RelPath)
		}
	}

	agentRoutine, ok := byPath["routines/daily-brief.md"]
	if !ok {
		t.Fatalf("missing routines/daily-brief.md in snapshot: %+v", snap.Files)
	}
	if agentRoutine.Kind != coreagents.FileKindRoutine {
		t.Fatalf("agent routine kind = %q, want %q", agentRoutine.Kind, coreagents.FileKindRoutine)
	}
	for _, want := range []string{
		"# Daily Ops Brief",
		"- **Routine ID:** `rt-agent-1`",
		"- **Scope:** Agent",
		"- **Agent ID:** `ob-1`",
		"- **Enabled:** true",
		"- **Schedule:** `0 9 * * 1-5` (America/New_York)",
		"- **Triggers:**",
		"cron `0 9 * * 1-5` (America/New_York)",
		"interval every `3600000` ms (UTC)",
		"- **Updated:** 2026-12-20T10:15:00Z",
		"Review overnight incidents.",
		redactedLineMarker,
		"Post concise summary.",
		"Always cite incident IDs.",
	} {
		if !strings.Contains(agentRoutine.Content, want) {
			t.Fatalf("routines/daily-brief.md missing %q:\n%s", want, agentRoutine.Content)
		}
	}
	// Deterministic trigger sort: cron appears before interval.
	if strings.Index(agentRoutine.Content, "cron `0 9 * * 1-5`") > strings.Index(agentRoutine.Content, "interval every `3600000` ms") {
		t.Fatalf("routine triggers not sorted deterministically:\n%s", agentRoutine.Content)
	}

	chanRoutine, ok := byPath["routines/daily-brief-2.md"]
	if !ok {
		t.Fatalf("missing collision-safe routines/daily-brief-2.md in snapshot: %+v", snap.Files)
	}
	if chanRoutine.Kind != coreagents.FileKindRoutine {
		t.Fatalf("channel routine kind = %q, want %q", chanRoutine.Kind, coreagents.FileKindRoutine)
	}
	for _, want := range []string{
		"# War Room Digest",
		"- **Routine ID:** `rt-chan-1`",
		"- **Scope:** Channel",
		"- **Channel ID:** `C999`",
		"- **Channel:** ops-war-room",
		"- **Enabled:** true",
		"cron `0 17 * * 5` (America/New_York)",
		"Collect unresolved Sev-1 items.",
	} {
		if !strings.Contains(chanRoutine.Content, want) {
			t.Fatalf("routines/daily-brief-2.md missing %q:\n%s", want, chanRoutine.Content)
		}
	}

	// Deterministic re-run produces identical output.
	snap2, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("second CollectOpenBotSnapshot: %v", err)
	}
	if len(snap2.Files) != len(snap.Files) {
		t.Fatalf("non-deterministic file count: %d vs %d", len(snap2.Files), len(snap.Files))
	}
	for i := range snap.Files {
		if snap.Files[i].RelPath != snap2.Files[i].RelPath || snap.Files[i].SHA256 != snap2.Files[i].SHA256 {
			t.Fatalf("non-deterministic file %d: %+v vs %+v", i, snap.Files[i], snap2.Files[i])
		}
	}
}

func TestCollectOpenBotRoutineFailClosedAndRowCapTruncation(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)

	// 1. Ambiguous unterminated multiline secret inside routine prompt omits file and sets CompleteInventory=false.
	dirFail := t.TempDir()
	execSQLiteSeed(t, sqlite3Bin, filepath.Join(dirFail, openbotDBFilename), `
CREATE TABLE projection_agent_routines (
  id TEXT PRIMARY KEY,
  slug TEXT,
  title TEXT,
  prompt TEXT,
  enabled INTEGER,
  updated_at TEXT
);
INSERT INTO projection_agent_routines VALUES (
  'rt-bad', 'bad-routine', 'Bad Routine',
  'SECRET_KEY="sk-proj-1234567890abcdef' || char(10) || 'unterminated_routine_secret_line',
  1, '2026-12-20T10:00:00Z'
);
INSERT INTO projection_agent_routines VALUES (
  'rt-good', 'good-routine', 'Good Routine',
  'Check service health.', 1, '2026-12-20T10:00:00Z'
);
`)
	snapFail, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dirFail,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot fail-closed routine: %v", err)
	}
	if snapFail.CompleteInventory {
		t.Fatal("expected CompleteInventory=false when ambiguous secret routine is omitted")
	}
	foundGood := false
	for _, f := range snapFail.Files {
		if f.RelPath == "routines/bad-routine.md" || strings.Contains(f.Content, "unterminated_routine_secret_line") {
			t.Fatalf("ambiguous secret routine should have been omitted: %+v", f)
		}
		if f.RelPath == "routines/good-routine.md" {
			foundGood = true
		}
	}
	if !foundGood {
		t.Fatalf("expected clean routines/good-routine.md to survive alongside omitted bad routine")
	}

	// 2. Exceeding openbotRoutinesLimit (LIMIT N+1) truncates and clears CompleteInventory=false.
	dirCap := t.TempDir()
	var seedCap strings.Builder
	seedCap.WriteString("CREATE TABLE projection_agent_routines (id TEXT PRIMARY KEY, slug TEXT, title TEXT, prompt TEXT, updated_at TEXT);\n")
	for i := range openbotRoutinesLimit + 5 {
		fmt.Fprintf(&seedCap, "INSERT INTO projection_agent_routines VALUES ('rt-%03d', 'r-%03d', 'Routine %03d', 'Run check %03d.', '2026-12-20T10:00:00Z');\n", i, i, i, i)
	}
	execSQLiteSeed(t, sqlite3Bin, filepath.Join(dirCap, openbotDBFilename), seedCap.String())

	snapCap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dirCap,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot row cap: %v", err)
	}
	if snapCap.CompleteInventory {
		t.Fatal("expected CompleteInventory=false when routine table exceeds row cap")
	}
	if len(snapCap.Files) != openbotRoutinesLimit {
		t.Fatalf("expected %d capped routine files, got %d", openbotRoutinesLimit, len(snapCap.Files))
	}
}

func TestDiscoverOpenBotAgentsMultiAgentCountsAndAgentJSONAllowlist(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, openbotDBFilename)

	fakeSecret := "ghp_" + "0123456789abcdefghij" + "1234567890"
	promptBodySentinel := "PRIVATE_SYSTEM_PROMPT_BODY_SHOULD_NOT_BE_READ"
	memoryBodySentinel := "PRIVATE_MEMORY_BODY_SHOULD_NOT_BE_READ"
	webhookSentinel := "WEBHOOK_SENTINEL_SHOULD_NEVER_BE_QUERIED"

	execSQLiteSeed(t, sqlite3Bin, dbPath, `
CREATE TABLE projection_agents (
  id TEXT PRIMARY KEY,
  name TEXT,
  system_prompt TEXT,
  agent_json TEXT,
  updated_at TEXT,
  deleted_at TEXT
);
INSERT INTO projection_agents VALUES (
  'ag-alpha', '', '`+promptBodySentinel+`',
  '{"display_name":"Alpha Helper","role":"Triage specialist","model":"claude-sonnet","provider":"anthropic","status":"active","api_key":"`+fakeSecret+`","headers":{"Authorization":"Bearer `+fakeSecret+`"}}',
  '2026-12-20T10:00:00Z', NULL
);
INSERT INTO projection_agents VALUES (
  'ag-beta', 'Beta Ops', '`+promptBodySentinel+`',
  '{"role":"Deploy watcher","token":"`+fakeSecret+`"}',
  '2026-12-20T09:00:00Z', NULL
);
INSERT INTO projection_agents VALUES (
  'ag-deleted', 'Deleted Agent', 'ignored', '{}', '2026-12-20T08:00:00Z', '2026-12-20T09:00:00Z'
);

CREATE TABLE projection_agent_memories (id TEXT, agent_id TEXT, content TEXT, deleted_at TEXT);
INSERT INTO projection_agent_memories VALUES ('m1', 'ag-alpha', '`+memoryBodySentinel+`', NULL);
INSERT INTO projection_agent_memories VALUES ('m2', 'ag-alpha', '`+memoryBodySentinel+`', NULL);
INSERT INTO projection_agent_memories VALUES ('m3', 'ag-alpha', 'deleted', '2026-12-20T09:00:00Z');
INSERT INTO projection_agent_memories VALUES ('m4', 'ag-beta', '`+memoryBodySentinel+`', NULL);

CREATE TABLE projection_agent_routines (id TEXT, agent_id TEXT, title TEXT, prompt TEXT, deleted_at TEXT);
INSERT INTO projection_agent_routines VALUES ('r1', 'ag-alpha', 'Morning Check', 'check', NULL);

CREATE TABLE projection_mcp_servers (id TEXT, agent_id TEXT, name TEXT, headers_json TEXT);
INSERT INTO projection_mcp_servers VALUES ('s1', '', 'shared-docs', '{"Authorization":"Bearer `+fakeSecret+`"}');
INSERT INTO projection_mcp_servers VALUES ('s2', 'ag-beta', 'beta-only', '{}');

CREATE TABLE projection_routine_webhooks (id TEXT, webhook_secret TEXT);
INSERT INTO projection_routine_webhooks VALUES ('wh1', '`+webhookSentinel+`');
`)

	// Create one workspace skill dir.
	if err := os.MkdirAll(filepath.Join(dataDir, "workspace", ".agents", "skills", "triage-skill"), 0o750); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}

	discovered, err := DiscoverOpenBotAgents(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		SQLite3Bin: sqlite3Bin,
		Now:        func() time.Time { return time.Unix(1700000000, 0) },
	})
	if err != nil {
		t.Fatalf("DiscoverOpenBotAgents: %v", err)
	}
	if len(discovered) != 2 {
		t.Fatalf("expected 2 discovered agents, got %d: %+v", len(discovered), discovered)
	}

	byExt := make(map[string]coreagents.DiscoveredAgent, len(discovered))
	for _, d := range discovered {
		byExt[d.ExternalID] = d
		combined := d.DisplayName + d.Role + d.ExternalID + string(d.SuggestedSlug)
		for _, forbidden := range []string{fakeSecret, promptBodySentinel, memoryBodySentinel, webhookSentinel} {
			if strings.Contains(combined, forbidden) {
				t.Fatalf("discovered agent %+v leaked forbidden string %q", d, forbidden)
			}
		}
	}

	alpha := byExt["ag-alpha"]
	if alpha.DisplayName != "Alpha Helper" || alpha.Role != "Triage specialist" || alpha.NotesCount != 2 || alpha.RoutinesCount != 1 || alpha.MCPCount != 1 || alpha.SkillsCount != 1 || !alpha.CanPush {
		t.Fatalf("unexpected alpha discovery: %+v", alpha)
	}
	beta := byExt["ag-beta"]
	if beta.DisplayName != "Beta Ops" || beta.Role != "Deploy watcher" || beta.NotesCount != 1 || beta.RoutinesCount != 0 || beta.MCPCount != 2 || beta.SkillsCount != 1 {
		t.Fatalf("unexpected beta discovery: %+v", beta)
	}

	// CollectOpenBotSnapshot also uses agent_json fallback without leaking api_key/headers.
	snap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		ExternalID: "ag-alpha",
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot with agent_json fallback: %v", err)
	}
	var instrContent string
	for _, f := range snap.Files {
		if strings.Contains(f.Content, fakeSecret) || strings.Contains(f.Content, webhookSentinel) {
			t.Fatalf("snapshot file %s leaked secret:\n%s", f.RelPath, f.Content)
		}
		if f.RelPath == coreagents.InstructionsFile {
			instrContent = f.Content
		}
	}
	for _, want := range []string{"Alpha Helper", "Triage specialist", "anthropic / claude-sonnet"} {
		if !strings.Contains(instrContent, want) {
			t.Fatalf("INSTRUCTIONS.md missing agent_json fallback %q:\n%s", want, instrContent)
		}
	}

	// Symlinked -wal sidecar must be refused by DiscoverOpenBotAgents.
	outside := filepath.Join(t.TempDir(), "outside.wal")
	if err := os.WriteFile(outside, []byte("wal"), 0o600); err != nil {
		t.Fatalf("write outside wal: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dataDir, openbotDBFilename+"-wal")); err != nil {
		t.Fatalf("symlink wal: %v", err)
	}
	if _, err := DiscoverOpenBotAgents(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		SQLite3Bin: sqlite3Bin,
	}); err == nil {
		t.Fatal("DiscoverOpenBotAgents succeeded with symlinked -wal sidecar, want error")
	}
}

func TestParseOpenBotAgentJSONAllowlistMixedTypes(t *testing.T) {
	fakeSecret := "ghp_" + "0123456789abcdefghij" + "1234567890"
	raw := `{
		"id": "ag-mixed",
		"display_name": "Mixed Bot",
		"role": "Ops triage",
		"model": {"name": "claude-sonnet", "temp": 0.2},
		"provider": ["anthropic"],
		"status": 1,
		"description": "` + fakeSecret + `",
		"api_key": "` + fakeSecret + `"
	}`
	got := parseOpenBotAgentJSONAllowlist(raw)
	if got.ID != "ag-mixed" || got.DisplayName != "Mixed Bot" || got.Role != "Ops triage" {
		t.Fatalf("non-string allowlisted values dropped valid string fallback fields: %+v", got)
	}
	if got.Model != "" || got.Provider != "" || got.Status != "" || got.Description != "" {
		t.Fatalf("expected non-string and secret-shaped fields to be cleared, got: %+v", got)
	}
}

func forcePureGoSQLiteForTest(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", "")
	prev := findSQLite3BinaryFn
	findSQLite3BinaryFn = func() string {
		return ""
	}
	t.Cleanup(func() {
		findSQLite3BinaryFn = prev
	})
}

func seedOpenBotV094DB(t *testing.T, sqlite3Bin, dbPath string) (sentinels []string) {
	t.Helper()
	fakeCheckVal := "sk-proj-" + "checkscriptsecret1234567890ab"
	fakeHeaderVal := "sk-live-" + "NEVERLEAKHEADERS123456789012"
	fakeEnvVal := "ghp_" + "NEVERLEAKENVJSON12345678901234567"
	argsSentinel := "SENTINEL_ARGS_JSON_NEVER_LEAK"
	envForwardSentinel := "SENTINEL_ENV_PASSTHROUGH_NEVER_LEAK"
	schedSentinel := "SENTINEL_SCHED_SECRET_NEVER_LEAK"
	webhookSentinel := "SENTINEL_V094_WEBHOOK_NEVER_LEAK"

	seedSQL := `
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  thread_id TEXT,
  model TEXT,
  updated_at TEXT,
  sort_order INTEGER,
  agent_json TEXT,
  last_event_sequence INTEGER
);
CREATE TABLE projection_agent_memories (
  memory_id TEXT PRIMARY KEY,
  agent_id TEXT,
  text TEXT,
  normalized_text TEXT,
  origin TEXT,
  source_turn_id TEXT,
  created_at TEXT,
  updated_at TEXT,
  last_event_sequence INTEGER,
  site TEXT,
  archived_at TEXT,
  last_used_at TEXT
);
CREATE TABLE projection_channel_memories (
  memory_id TEXT PRIMARY KEY,
  channel_id TEXT,
  text TEXT,
  normalized_text TEXT,
  origin TEXT,
  source_turn_id TEXT,
  created_at TEXT,
  updated_at TEXT,
  last_event_sequence INTEGER
);
CREATE TABLE projection_agent_routines (
  routine_id TEXT PRIMARY KEY,
  agent_id TEXT,
  name TEXT,
  instruction TEXT,
  active INTEGER,
  timezone TEXT,
  created_at TEXT,
  updated_at TEXT,
  last_event_sequence INTEGER,
  limit_policy TEXT,
  missed_policy TEXT,
  run_in TEXT,
  check_script TEXT,
  ends_at TEXT,
  ended_at TEXT,
  end_reason TEXT
);
CREATE TABLE projection_channel_routines (
  routine_id TEXT PRIMARY KEY,
  channel_id TEXT,
  name TEXT,
  instruction TEXT,
  active INTEGER,
  timezone TEXT,
  created_at TEXT,
  updated_at TEXT,
  last_event_sequence INTEGER,
  limit_policy TEXT,
  missed_policy TEXT
);
CREATE TABLE projection_routine_triggers (
  trigger_id TEXT PRIMARY KEY,
  routine_id TEXT,
  schedule_json TEXT,
  next_run_at TEXT,
  created_at TEXT,
  updated_at TEXT,
  last_event_sequence INTEGER
);
CREATE TABLE projection_channel_routine_triggers (
  trigger_id TEXT PRIMARY KEY,
  routine_id TEXT,
  schedule_json TEXT,
  next_run_at TEXT,
  created_at TEXT,
  updated_at TEXT,
  last_event_sequence INTEGER
);
CREATE TABLE projection_mcp_servers (
  mcp_server_id TEXT PRIMARY KEY,
  name TEXT,
  transport TEXT,
  enabled INTEGER,
  command TEXT,
  args_json TEXT,
  env_json TEXT,
  env_passthrough_json TEXT,
  working_directory TEXT,
  url TEXT,
  headers_json TEXT,
  position INTEGER,
  created_at TEXT,
  updated_at TEXT
);
CREATE TABLE projection_routine_webhooks (
  webhook_id TEXT PRIMARY KEY,
  routine_id TEXT,
  url TEXT,
  secret TEXT
);

INSERT INTO projection_agents VALUES (
  'ag-v94-1', 'thr-1', 'claude-sonnet-4-6', '2026-12-21T10:00:00Z', 1,
  '{"displayName":"Research Scout","role":"Market researcher","provider":"anthropic","status":"active","api_key":"` + fakeHeaderVal + `"}',
  101
);
INSERT INTO projection_agents VALUES (
  'ag-v94-2', 'thr-2', 'gpt-5', '2026-12-21T09:00:00Z', 2,
  '{"name":"Ops Concierge","role":"Incident coordinator","provider":"openai","status":"active"}',
  102
);

INSERT INTO projection_agent_memories VALUES (
  'mem-v94-1', 'ag-v94-1', 'Track quarterly release milestones.', 'track quarterly release milestones',
  'user', 'turn-1', '2026-12-21T08:00:00Z', '2026-12-21T10:05:00Z', 103, 'default', NULL, '2026-12-21T10:05:00Z'
);
INSERT INTO projection_agent_memories VALUES (
  'mem-v94-2', 'ag-v94-1', 'Prefer primary source links.', 'prefer primary source links',
  'user', 'turn-2', '2026-12-21T08:05:00Z', '2026-12-21T10:06:00Z', 104, 'default', '', '2026-12-21T10:06:00Z'
);
INSERT INTO projection_agent_memories VALUES (
  'mem-v94-archived', 'ag-v94-1', 'ARCHIVED_MEMORY_MUST_NOT_APPEAR', 'archived',
  'user', 'turn-3', '2026-12-20T08:00:00Z', '2026-12-20T09:00:00Z', 105, 'default', '2026-12-21T00:00:00Z', NULL
);
INSERT INTO projection_agent_memories VALUES (
  'mem-v94-3', 'ag-v94-2', 'Check status dashboard first.', 'check status dashboard first',
  'user', 'turn-4', '2026-12-21T08:10:00Z', '2026-12-21T10:07:00Z', 106, 'default', NULL, NULL
);

INSERT INTO projection_channel_memories VALUES (
  'cmem-v94-1', 'chan-ops', 'Escalate latency spikes above 500ms.', 'escalate latency spikes',
  'channel', 'turn-5', '2026-12-21T08:20:00Z', '2026-12-21T10:08:00Z', 107
);

INSERT INTO projection_agent_routines VALUES (
  'rt-v94-1', 'ag-v94-1', 'Morning Digest',
  'Summarize overnight updates for the research team.', 1, 'America/New_York',
  '2026-12-21T07:00:00Z', '2026-12-21T10:10:00Z', 108, 'skip', 'run_once', 'sandbox',
  '#!/bin/sh' || char(10) || 'OPENAI_API_KEY=` + fakeCheckVal + `' || char(10) || 'echo ok',
  NULL, NULL, NULL
);
INSERT INTO projection_channel_routines VALUES (
  'crt-v94-1', 'chan-ops', 'Friday Wrap',
  'Compile weekly incident review notes.', 0, 'UTC',
  '2026-12-21T07:30:00Z', '2026-12-21T10:12:00Z', 109, 'skip', 'skip'
);

INSERT INTO projection_routine_triggers VALUES (
  'trig-v94-1', 'rt-v94-1',
  '{"kind":"cron","cron":"0 8 * * 1-5","timezone":"America/New_York","webhook_secret":"` + schedSentinel + `"}',
  '2026-12-22T13:00:00Z', '2026-12-21T07:00:00Z', '2026-12-21T10:11:00Z', 110
);
INSERT INTO projection_channel_routine_triggers VALUES (
  'ctrig-v94-1', 'crt-v94-1',
  '{"type":"interval","intervalMs":3600000,"tz":"UTC","token":"` + schedSentinel + `"}',
  '2026-12-22T14:00:00Z', '2026-12-21T07:30:00Z', '2026-12-21T10:13:00Z', 111
);

INSERT INTO projection_mcp_servers VALUES (
  'mcpsrv-1', 'docs-hub', 'http', 1, '',
  '["--token","` + argsSentinel + `"]',
  '{"GH_TOKEN":"` + fakeEnvVal + `"}',
  '["` + envForwardSentinel + `"]',
  '/srv/docs',
  'https://user:pass@docs.example.test/mcp?key=` + fakeEnvVal + `',
  '{"Authorization":"Bearer ` + fakeHeaderVal + `"}',
  1, '2026-12-21T06:00:00Z', '2026-12-21T10:15:00Z'
);

INSERT INTO projection_routine_webhooks VALUES (
  'wh-v94-1', 'rt-v94-1', 'https://hooks.example.test/v94', '` + webhookSentinel + `'
);
`
	execSQLiteSeed(t, sqlite3Bin, dbPath, seedSQL)
	return []string{
		fakeCheckVal,
		fakeHeaderVal,
		fakeEnvVal,
		argsSentinel,
		envForwardSentinel,
		schedSentinel,
		webhookSentinel,
		"ARCHIVED_MEMORY_MUST_NOT_APPEAR",
	}
}

func TestOpenBotV094PureGoDiscoveryAndSnapshotWithoutSQLite3(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, openbotDBFilename)
	sentinels := seedOpenBotV094DB(t, sqlite3Bin, dbPath)

	// Force pure-Go fallback path by simulating a host without sqlite3 installed.
	forcePureGoSQLiteForTest(t)

	fixedNow := time.Unix(1700005000, 0)
	discovered, err := DiscoverOpenBotAgents(context.Background(), OpenBotCollectOptions{
		DataDir: dataDir,
		Now:     func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("DiscoverOpenBotAgents pure-Go: %v", err)
	}
	if len(discovered) != 2 {
		t.Fatalf("expected 2 discovered v0.94 agents, got %d: %+v", len(discovered), discovered)
	}

	byExt := make(map[string]coreagents.DiscoveredAgent, len(discovered))
	for _, d := range discovered {
		byExt[d.ExternalID] = d
		combined := d.DisplayName + d.Role + d.ExternalID + string(d.SuggestedSlug)
		for _, s := range sentinels {
			if strings.Contains(combined, s) {
				t.Fatalf("discovered agent %+v leaked sentinel %q", d, s)
			}
		}
	}

	ag1 := byExt["ag-v94-1"]
	if ag1.DisplayName != "Research Scout" || ag1.Role != "Market researcher" || ag1.SuggestedSlug != "research-scout" {
		t.Fatalf("unexpected ag-v94-1 metadata: %+v", ag1)
	}
	// 2 active memories (archived memory excluded!), 1 agent routine, 1 shared MCP server.
	if ag1.NotesCount != 2 || ag1.RoutinesCount != 1 || ag1.MCPCount != 1 {
		t.Fatalf("unexpected ag-v94-1 counts (want notes=2 routines=1 mcp=1): %+v", ag1)
	}

	ag2 := byExt["ag-v94-2"]
	if ag2.DisplayName != "Ops Concierge" || ag2.Role != "Incident coordinator" || ag2.SuggestedSlug != "ops-concierge" {
		t.Fatalf("unexpected ag-v94-2 metadata: %+v", ag2)
	}
	if ag2.NotesCount != 1 || ag2.RoutinesCount != 0 || ag2.MCPCount != 1 {
		t.Fatalf("unexpected ag-v94-2 counts (want notes=1 routines=0 mcp=1): %+v", ag2)
	}

	// Full snapshot via pure-Go (zero sqlite3 binary).
	snap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir: dataDir,
		Now:     func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot pure-Go: %v", err)
	}
	if !snap.CompleteInventory {
		t.Fatalf("expected CompleteInventory=true for clean v0.94 pure-Go snapshot")
	}

	byPath := make(map[string]coreagents.RemoteFile, len(snap.Files))
	for _, f := range snap.Files {
		byPath[f.RelPath] = f
		if line, hasSecret := secret.FirstLine(f.Content); hasSecret {
			t.Fatalf("file %s contains secret-shaped line %d:\n%s", f.RelPath, line, f.Content)
		}
		for _, bad := range sentinels {
			if strings.Contains(f.Content, bad) {
				t.Fatalf("file %s leaked forbidden string %q:\n%s", f.RelPath, bad, f.Content)
			}
		}
	}

	// Verify active memories use `text` column and archived memory is omitted.
	mem1, ok := byPath["memory/mem-v94-1.md"]
	if !ok || !strings.Contains(mem1.Content, "Track quarterly release milestones.") {
		t.Fatalf("expected memory/mem-v94-1.md with text body, got ok=%v files=%+v", ok, snap.Files)
	}
	if _, hasArchived := byPath["memory/mem-v94-archived.md"]; hasArchived {
		t.Fatalf("archived memory must not be backed up")
	}

	// Verify channel memory uses `text` column.
	chanMem, ok := byPath["channels/chan-ops.md"]
	if !ok || !strings.Contains(chanMem.Content, "Escalate latency spikes above 500ms.") {
		t.Fatalf("expected channels/chan-ops.md with text body, got ok=%v content=%q", ok, chanMem.Content)
	}

	// Verify agent routine uses `instruction`, `active`, `schedule_json`, and redacted `check_script`.
	rt1, ok := byPath["routines/morning-digest.md"]
	if !ok {
		t.Fatalf("missing routines/morning-digest.md: %+v", snap.Files)
	}
	for _, want := range []string{
		"- **Routine ID:** `rt-v94-1`",
		"- **Enabled:** true",
		"Summarize overnight updates for the research team.",
		"cron `0 8 * * 1-5` (America/New_York)",
		"## Check Script",
		redactedLineMarker,
		"echo ok",
	} {
		if !strings.Contains(rt1.Content, want) {
			t.Fatalf("routines/morning-digest.md missing %q:\n%s", want, rt1.Content)
		}
	}

	// Verify channel routine uses `instruction`, `active=0` -> false, and `schedule_json` intervalMs.
	crt1, ok := byPath["routines/friday-wrap.md"]
	if !ok {
		t.Fatalf("missing routines/friday-wrap.md: %+v", snap.Files)
	}
	for _, want := range []string{
		"- **Routine ID:** `crt-v94-1`",
		"- **Enabled:** false",
		"Compile weekly incident review notes.",
		"interval every `3600000` ms (UTC)",
	} {
		if !strings.Contains(crt1.Content, want) {
			t.Fatalf("routines/friday-wrap.md missing %q:\n%s", want, crt1.Content)
		}
	}

	// Verify MCP server metadata without any secrets.
	mcpDoc, ok := byPath[coreagents.MCPServersFile]
	if !ok || !strings.Contains(mcpDoc.Content, "docs-hub") || !strings.Contains(mcpDoc.Content, "https://docs.example.test/mcp") {
		t.Fatalf("unexpected mcp-servers.md: ok=%v content=%q", ok, mcpDoc.Content)
	}

	// Verify deterministic parity between pure-Go and explicit sqlite3 CLI override.
	cliSnap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		SQLite3Bin: sqlite3Bin,
		Now:        func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot CLI parity check: %v", err)
	}
	if len(cliSnap.Files) != len(snap.Files) || cliSnap.CompleteInventory != snap.CompleteInventory {
		t.Fatalf("pure-Go vs CLI snapshot count mismatch: pureGo=%d cli=%d", len(snap.Files), len(cliSnap.Files))
	}
	for i := range snap.Files {
		if snap.Files[i].RelPath != cliSnap.Files[i].RelPath || snap.Files[i].SHA256 != cliSnap.Files[i].SHA256 {
			t.Fatalf("pure-Go vs CLI mismatch on file %d (%s):\npureGo:\n%s\ncli:\n%s",
				i, snap.Files[i].RelPath, snap.Files[i].Content, cliSnap.Files[i].Content)
		}
	}

	cliDiscovered, err := DiscoverOpenBotAgents(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		SQLite3Bin: sqlite3Bin,
		Now:        func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("DiscoverOpenBotAgents CLI parity check: %v", err)
	}
	if len(cliDiscovered) != len(discovered) {
		t.Fatalf("pure-Go vs CLI discovery count mismatch: %+v vs %+v", discovered, cliDiscovered)
	}
	for i := range discovered {
		if discovered[i] != cliDiscovered[i] {
			t.Fatalf("pure-Go vs CLI discovery mismatch at %d:\npureGo=%+v\ncli=%+v", i, discovered[i], cliDiscovered[i])
		}
	}
}

func TestOpenBotPureGoWALModeSymlinkRefusalAndTruncation(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)

	// 1. WAL-mode DB with committed but uncheckpointed WAL frames must be read natively in pure-Go.
	liveDir := t.TempDir()
	liveDB := filepath.Join(liveDir, openbotDBFilename)
	snapDir := t.TempDir()
	snapDB := filepath.Join(snapDir, openbotDBFilename)

	walSeed := fmt.Sprintf(`
PRAGMA journal_mode=WAL;
PRAGMA wal_autocheckpoint=0;
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  thread_id TEXT,
  model TEXT,
  updated_at TEXT,
  sort_order INTEGER,
  agent_json TEXT,
  last_event_sequence INTEGER
);
CREATE TABLE projection_agent_memories (
  memory_id TEXT PRIMARY KEY,
  agent_id TEXT,
  text TEXT,
  updated_at TEXT,
  archived_at TEXT
);
INSERT INTO projection_agents VALUES (
  'ag-base', 'thr-base', 'claude-sonnet-4-6', '2026-12-20T10:00:00Z', 1,
  '{"display_name":"Base Agent","role":"Checkpointed role"}', 1
);
INSERT INTO projection_agent_memories VALUES (
  'mem-base', 'ag-base', 'Base checkpointed memory.', '2026-12-20T10:00:00Z', NULL
);
PRAGMA wal_checkpoint(TRUNCATE);
INSERT INTO projection_agents VALUES (
  'ag-wal', 'thr-wal', 'gpt-5', '2026-12-21T12:00:00Z', 2,
  '{"display_name":"WAL Agent","role":"Fresh WAL role"}', 2
);
INSERT INTO projection_agent_memories VALUES (
  'mem-wal', 'ag-wal', 'Fresh uncheckpointed WAL memory.', '2026-12-21T12:00:00Z', NULL
);
.system cp %q %q && cp %q %q
`, liveDB, snapDB, liveDB+"-wal", snapDB+"-wal")
	execSQLiteSeed(t, sqlite3Bin, liveDB, walSeed)

	walInfo, statErr := os.Stat(snapDB + "-wal")
	if statErr != nil || walInfo.Size() == 0 {
		t.Fatalf("expected non-empty WAL sidecar at %s-wal: err=%v info=%v", snapDB, statErr, walInfo)
	}

	// Build a second DB exceeding openbotRoutinesLimit to test pure-Go limit+1 truncation.
	capDir := t.TempDir()
	var capSQL strings.Builder
	capSQL.WriteString("CREATE TABLE projection_agent_routines (routine_id TEXT PRIMARY KEY, agent_id TEXT, name TEXT, instruction TEXT, active INTEGER, updated_at TEXT);\n")
	for i := range openbotRoutinesLimit + 3 {
		fmt.Fprintf(&capSQL, "INSERT INTO projection_agent_routines VALUES ('rt-%03d', 'ag-1', 'Routine %03d', 'Run check %03d.', 1, '2026-12-21T10:00:00Z');\n", i, i, i)
	}
	execSQLiteSeed(t, sqlite3Bin, filepath.Join(capDir, openbotDBFilename), capSQL.String())

	// Force pure-Go fallback path for all assertions below.
	forcePureGoSQLiteForTest(t)

	discovered, err := DiscoverOpenBotAgents(context.Background(), OpenBotCollectOptions{
		DataDir: snapDir,
	})
	if err != nil {
		t.Fatalf("DiscoverOpenBotAgents WAL pure-Go: %v", err)
	}
	if len(discovered) != 2 {
		t.Fatalf("expected 2 agents (base + WAL), got %d: %+v", len(discovered), discovered)
	}
	foundWALAgent := false
	for _, d := range discovered {
		if d.ExternalID == "ag-wal" && d.DisplayName == "WAL Agent" && d.NotesCount == 1 {
			foundWALAgent = true
		}
	}
	if !foundWALAgent {
		t.Fatalf("expected WAL-only agent ag-wal in discovered list: %+v", discovered)
	}

	snap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir: snapDir,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot WAL pure-Go: %v", err)
	}
	if !snap.CompleteInventory {
		t.Fatalf("expected CompleteInventory=true for WAL snapshot")
	}
	foundWALMem := false
	for _, f := range snap.Files {
		if strings.Contains(f.Content, "Fresh uncheckpointed WAL memory.") {
			foundWALMem = true
		}
	}
	if !foundWALMem {
		t.Fatalf("expected WAL-only memory in snapshot files: %+v", snap.Files)
	}

	// 2. Pure-Go limit+1 truncation sets CompleteInventory = false.
	snapCap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir: capDir,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot pure-Go cap: %v", err)
	}
	if snapCap.CompleteInventory {
		t.Fatal("expected CompleteInventory=false when pure-Go read exceeds openbotRoutinesLimit")
	}
	if len(snapCap.Files) != openbotRoutinesLimit {
		t.Fatalf("expected %d capped routine files, got %d", openbotRoutinesLimit, len(snapCap.Files))
	}

	// 3. Symlinked openbot.db refused under pure-Go mode.
	symDir := t.TempDir()
	if err := os.Symlink(snapDB, filepath.Join(symDir, openbotDBFilename)); err != nil {
		t.Fatalf("symlink db: %v", err)
	}
	if _, err := DiscoverOpenBotAgents(context.Background(), OpenBotCollectOptions{
		DataDir: symDir,
	}); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("expected ErrSymlink for symlinked openbot.db in pure-Go discovery, got %v", err)
	}
	if _, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir: symDir,
	}); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("expected ErrSymlink for symlinked openbot.db in pure-Go snapshot, got %v", err)
	}
}

func TestOpenBotCLIPreferredOverPureGoAndFallbackWhenAbsent(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, openbotDBFilename)

	execSQLiteSeed(t, sqlite3Bin, dbPath, `
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  agent_json TEXT,
  updated_at TEXT
) WITHOUT ROWID;
INSERT INTO projection_agents VALUES ('ag-wr', '{"display_name":"WithoutRowid Bot","role":"Edge case"}', '2026-12-21T10:00:00Z');
`)

	// When sqlite3 is installed on disk and opts.SQLite3Bin == "", CLI is preferred
	// (keeping daemon heap usage bounded and supporting WITHOUT ROWID directly).
	discovered, err := DiscoverOpenBotAgents(context.Background(), OpenBotCollectOptions{
		DataDir: dataDir,
	})
	if err != nil {
		t.Fatalf("DiscoverOpenBotAgents CLI-preferred: %v", err)
	}
	if len(discovered) != 1 || discovered[0].DisplayName != "WithoutRowid Bot" {
		t.Fatalf("unexpected CLI-preferred discovery: %+v", discovered)
	}

	snap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir: dataDir,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot CLI-preferred: %v", err)
	}
	if len(snap.Files) == 0 || !strings.Contains(snap.Files[0].Content, "WithoutRowid Bot") {
		t.Fatalf("unexpected CLI-preferred snapshot: %+v", snap.Files)
	}

	// When sqlite3 is unavailable, OpenBot falls back to pure-Go; WITHOUT ROWID
	// returns a clean error without crashing.
	forcePureGoSQLiteForTest(t)

	if _, err := DiscoverOpenBotAgents(context.Background(), OpenBotCollectOptions{
		DataDir: dataDir,
	}); err == nil {
		t.Fatal("expected error for WITHOUT ROWID table when sqlite3 binary is absent")
	}
}

func TestParseOpenBotCreateTableColumnsCommentsAndBalancedParens(t *testing.T) {
	// 1. Direct parser unit tests covering -- and /* */ comments with commas,
	// apostrophes, ), leading comments before archived_at/deleted_at, quoted literals
	// containing comment-like sequences and doubled quotes, and trailing WITHOUT ROWID.
	ddl := `
CREATE TABLE /* table comment (with parens, commas, 'quotes') */ "projection_agent_memories" (
  memory_id TEXT PRIMARY KEY, -- id, with comma, ) and 'apostrophe'
  agent_id TEXT DEFAULT 'it''s -- not a comment, /* or block */, or )',
  /* block comment with ), comma, and 'unmatched apostrophe */
  text TEXT CHECK (length(text) >= 0),
  -- leading line comment before archived_at, with comma and )
  archived_at TEXT,
  /* leading block comment before deleted_at, with ) */ deleted_at TEXT,
  "quoted""col" TEXT
) /* trailing comment with ) */
`
	cols, rowidCol, ok := parseOpenBotCreateTableColumns(ddl)
	if !ok {
		t.Fatalf("parseOpenBotCreateTableColumns returned ok=false")
	}
	if rowidCol != -1 {
		t.Fatalf("rowidCol = %d, want -1", rowidCol)
	}
	wantCols := []string{"memory_id", "agent_id", "text", "archived_at", "deleted_at", `quoted"col`}
	if !slices.Equal(cols, wantCols) {
		t.Fatalf("cols = %q, want %q", cols, wantCols)
	}

	// Trailing WITHOUT ROWID after a comment containing ')' must still be detected.
	withoutRowidDDL := `CREATE TABLE t (id TEXT PRIMARY KEY, name TEXT) /* ) */ WITHOUT ROWID`
	if _, _, wrOK := parseOpenBotCreateTableColumns(withoutRowidDDL); wrOK {
		t.Fatal("expected ok=false for WITHOUT ROWID table with trailing comment")
	}

	// Comments adjacent to secret columns must not shift column indices.
	mcpDDL := `
CREATE TABLE projection_mcp_servers (
  mcp_server_id TEXT PRIMARY KEY, -- primary, id )
  /* comment, before, headers_json ) */ headers_json TEXT,
  -- comment with , and ' before env_json
  env_json TEXT,
  /* comment with ) and , */ args_json TEXT,
  name TEXT,
  transport TEXT,
  url TEXT
)`
	mcpCols, _, ok := parseOpenBotCreateTableColumns(mcpDDL)
	if !ok {
		t.Fatal("parseOpenBotCreateTableColumns(mcpDDL) returned ok=false")
	}
	wantMCPCols := []string{"mcp_server_id", "headers_json", "env_json", "args_json", "name", "transport", "url"}
	if !slices.Equal(mcpCols, wantMCPCols) {
		t.Fatalf("mcpCols = %q, want %q", mcpCols, wantMCPCols)
	}

	// 2. End-to-end pure-Go read against a real SQLite DB whose sqlite_schema DDL
	// contains all these comments, proving zero column-index shifts and zero secret leakage.
	sqlite3Bin := requireSQLite3(t)
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, openbotDBFilename)

	headerSentinel := "SENTINEL_COMMENT_HEADERS_NEVER_LEAK"
	envSentinel := "SENTINEL_COMMENT_ENV_NEVER_LEAK"
	argsSentinel := "SENTINEL_COMMENT_ARGS_NEVER_LEAK"
	archivedSentinel := "SENTINEL_ARCHIVED_COMMENT_NEVER_LEAK"
	deletedSentinel := "SENTINEL_DELETED_COMMENT_NEVER_LEAK"

	execSQLiteSeed(t, sqlite3Bin, dbPath, `
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY, -- id, ) '
  /* comment, with ) */ agent_json TEXT,
  updated_at TEXT
);
CREATE TABLE projection_agent_memories (
  memory_id TEXT PRIMARY KEY, -- id, with comma, ) and 'apostrophe'
  agent_id TEXT,
  /* block comment with ), comma, and 'quote' */
  text TEXT DEFAULT 'hello /* not comment */ -- also not )',
  -- leading comment before archived_at, with comma and )
  archived_at TEXT,
  /* leading comment before deleted_at, with ) */ deleted_at TEXT,
  updated_at TEXT
) /* trailing comment with ) */;
CREATE TABLE projection_mcp_servers (
  mcp_server_id TEXT PRIMARY KEY, -- id, ) '
  /* secret col comment, with ) */ headers_json TEXT,
  -- secret col comment, with ' and )
  env_json TEXT,
  /* another comment, ) */ args_json TEXT,
  name TEXT,
  transport TEXT,
  url TEXT,
  updated_at TEXT
);

INSERT INTO projection_agents VALUES ('ag-c1', '{"display_name":"Comment Safe Bot"}', '2026-12-21T10:00:00Z');
INSERT INTO projection_agent_memories VALUES ('mem-active', 'ag-c1', 'Visible memory body.', NULL, NULL, '2026-12-21T10:01:00Z');
INSERT INTO projection_agent_memories VALUES ('mem-arch', 'ag-c1', '`+archivedSentinel+`', '2026-12-21T09:00:00Z', NULL, '2026-12-21T10:02:00Z');
INSERT INTO projection_agent_memories VALUES ('mem-del', 'ag-c1', '`+deletedSentinel+`', NULL, '2026-12-21T09:00:00Z', '2026-12-21T10:03:00Z');
INSERT INTO projection_mcp_servers VALUES (
  'mcp-c1',
  '{"Authorization":"Bearer `+headerSentinel+`"}',
  '{"API_KEY":"`+envSentinel+`"}',
  '["--secret","`+argsSentinel+`"]',
  'safe-docs',
  'http',
  'https://safe.example.test/mcp',
  '2026-12-21T10:04:00Z'
);
`)

	forcePureGoSQLiteForTest(t)

	discovered, err := DiscoverOpenBotAgents(context.Background(), OpenBotCollectOptions{DataDir: dataDir})
	if err != nil {
		t.Fatalf("DiscoverOpenBotAgents commented DDL pure-Go: %v", err)
	}
	if len(discovered) != 1 || discovered[0].DisplayName != "Comment Safe Bot" || discovered[0].NotesCount != 1 || discovered[0].MCPCount != 1 {
		t.Fatalf("unexpected discovery for commented DDL (want 1 active note, 1 mcp): %+v", discovered)
	}

	snap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{DataDir: dataDir})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot commented DDL pure-Go: %v", err)
	}
	var foundMemory, foundMCP bool
	for _, f := range snap.Files {
		for _, bad := range []string{headerSentinel, envSentinel, argsSentinel, archivedSentinel, deletedSentinel} {
			if strings.Contains(f.Content, bad) {
				t.Fatalf("file %s leaked forbidden string %q:\n%s", f.RelPath, bad, f.Content)
			}
		}
		if f.RelPath == "memory/mem-active.md" && strings.Contains(f.Content, "Visible memory body.") {
			foundMemory = true
		}
		if f.RelPath == coreagents.MCPServersFile && strings.Contains(f.Content, "safe-docs") && strings.Contains(f.Content, "https://safe.example.test/mcp") {
			foundMCP = true
		}
	}
	if !foundMemory || !foundMCP {
		t.Fatalf("expected active memory and safe MCP server without column shift (mem=%v mcp=%v): %+v", foundMemory, foundMCP, snap.Files)
	}
}

func TestOpenBotNeverSweepsHomeDirWorkspace(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	seedDB := func(dir string) {
		t.Helper()
		execSQLiteSeed(t, sqlite3Bin, filepath.Join(dir, openbotDBFilename), `
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  agent_json TEXT,
  updated_at TEXT
);
INSERT INTO projection_agents VALUES ('ag-home', '{"display_name":"Home Guard Bot"}', '2026-12-21T10:00:00Z');
`)
	}

	homeSentinel := "PRIVATE_HOME_AGENTS_MD_MUST_NEVER_SWEEP"

	// Case 1: DataDir matches os.UserHomeDir() ($HOME).
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	seedDB(fakeHome)
	if err := os.WriteFile(filepath.Join(fakeHome, "AGENTS.md"), []byte(homeSentinel+"\n"), 0o600); err != nil {
		t.Fatalf("write $HOME/AGENTS.md: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(fakeHome, ".claude", "skills", "private-home-skill"), 0o750); err != nil {
		t.Fatalf("mkdir $HOME/.claude/skills: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(fakeHome, ".agents", "skills", "private-agents-skill"), 0o750); err != nil {
		t.Fatalf("mkdir $HOME/.agents/skills: %v", err)
	}

	if wsDir, _ := resolveOpenBotWorkspaceDir(fakeHome, ""); wsDir != "" {
		t.Fatalf("resolveOpenBotWorkspaceDir($HOME) = %q, want empty", wsDir)
	}

	discovered, err := DiscoverOpenBotAgents(context.Background(), OpenBotCollectOptions{DataDir: fakeHome})
	if err != nil {
		t.Fatalf("DiscoverOpenBotAgents($HOME): %v", err)
	}
	if len(discovered) != 1 || discovered[0].SkillsCount != 0 {
		t.Fatalf("expected SkillsCount == 0 when DataDir is $HOME, got %+v", discovered)
	}

	snap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{DataDir: fakeHome})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot($HOME): %v", err)
	}
	for _, f := range snap.Files {
		if f.RelPath == coreagents.SkillsDocFile {
			t.Fatalf("unexpected skills.md swept from $HOME: %s", f.Content)
		}
		if strings.Contains(f.Content, homeSentinel) || strings.Contains(f.Content, "private-home-skill") || strings.Contains(f.Content, "private-agents-skill") {
			t.Fatalf("file %s swept private $HOME content:\n%s", f.RelPath, f.Content)
		}
	}

	// Case 2: Non-$HOME directory that looks like a home directory (.config + .claude).
	otherHome := t.TempDir()
	seedDB(otherHome)
	if mkErr := os.MkdirAll(filepath.Join(otherHome, ".config"), 0o750); mkErr != nil {
		t.Fatalf("mkdir otherHome/.config: %v", mkErr)
	}
	if mkErr := os.MkdirAll(filepath.Join(otherHome, ".claude", "skills", "other-home-skill"), 0o750); mkErr != nil {
		t.Fatalf("mkdir otherHome/.claude/skills: %v", mkErr)
	}
	if wErr := os.WriteFile(filepath.Join(otherHome, "AGENTS.md"), []byte(homeSentinel+"\n"), 0o600); wErr != nil {
		t.Fatalf("write otherHome/AGENTS.md: %v", wErr)
	}
	if wsDir, _ := resolveOpenBotWorkspaceDir(otherHome, ""); wsDir != "" {
		t.Fatalf("resolveOpenBotWorkspaceDir(home-shaped dir) = %q, want empty", wsDir)
	}
	snapOther, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{DataDir: otherHome})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot(otherHome): %v", err)
	}
	for _, f := range snapOther.Files {
		if f.RelPath == coreagents.SkillsDocFile || strings.Contains(f.Content, homeSentinel) || strings.Contains(f.Content, "other-home-skill") {
			t.Fatalf("file %s swept home-shaped directory content:\n%s", f.RelPath, f.Content)
		}
	}

	// Case 3: An explicit <DataDir>/workspace subdirectory IS still used without touching $HOME files.
	wsSubdir := filepath.Join(fakeHome, "workspace")
	if mkErr := os.MkdirAll(filepath.Join(wsSubdir, ".claude", "skills", "openbot-ws-skill"), 0o750); mkErr != nil {
		t.Fatalf("mkdir workspace skill: %v", mkErr)
	}
	if wErr := os.WriteFile(filepath.Join(wsSubdir, "AGENTS.md"), []byte("Workspace instructions only.\n"), 0o600); wErr != nil {
		t.Fatalf("write workspace AGENTS.md: %v", wErr)
	}
	discWS, err := DiscoverOpenBotAgents(context.Background(), OpenBotCollectOptions{DataDir: fakeHome})
	if err != nil {
		t.Fatalf("DiscoverOpenBotAgents($HOME with workspace/): %v", err)
	}
	if len(discWS) != 1 || discWS[0].SkillsCount != 1 {
		t.Fatalf("expected SkillsCount == 1 from workspace/, got %+v", discWS)
	}
	snapWS, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{DataDir: fakeHome})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot($HOME with workspace/): %v", err)
	}
	foundWSInstr := false
	foundWSSkill := false
	for _, f := range snapWS.Files {
		if strings.Contains(f.Content, homeSentinel) || strings.Contains(f.Content, "private-home-skill") {
			t.Fatalf("file %s leaked $HOME content despite workspace/ subdir:\n%s", f.RelPath, f.Content)
		}
		if f.RelPath == coreagents.InstructionsFile && strings.Contains(f.Content, "Workspace instructions only.") {
			foundWSInstr = true
		}
		if f.RelPath == coreagents.SkillsDocFile && strings.Contains(f.Content, "openbot-ws-skill") {
			foundWSSkill = true
		}
	}
	if !foundWSInstr || !foundWSSkill {
		t.Fatalf("expected workspace/ AGENTS.md and skill collected (instr=%v skill=%v): %+v", foundWSInstr, foundWSSkill, snapWS.Files)
	}
}

func TestRenderRoutineMDDynamicBacktickFence(t *testing.T) {
	cases := []struct {
		name      string
		script    string
		wantFence string
	}{
		{name: "no_backticks", script: "echo ok", wantFence: "```"},
		{name: "single_backtick", script: "echo `date`", wantFence: "```"},
		{name: "triple_backticks", script: "cat <<'EOF'\n```\nhello\n```\nEOF", wantFence: "````"},
		{name: "quadruple_backticks", script: "echo ````nested````", wantFence: "`````"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			md := renderRoutineMD(openbotRoutineRow{
				scope:       "agent",
				id:          "rt-fence",
				title:       "Fence Test",
				checkScript: tc.script,
			})
			wantOpen := "## Check Script\n\n" + tc.wantFence + "sh\n"
			wantClose := "\n" + tc.wantFence + "\n"
			if !strings.Contains(md, wantOpen) || !strings.HasSuffix(md, wantClose) {
				t.Fatalf("expected fence %q in rendered markdown:\n%s", tc.wantFence, md)
			}
		})
	}
}

func TestOpenBotMultiAgentIsolationAndAutoResolve(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, openbotDBFilename)

	const (
		agentAID = "agent-22ad25e0-6b93-4f29-a833-b9f0dcfcb936"
		agentBID = "agent-99bc14f1-7a82-4e18-b722-c8e1edadc825"
	)

	var seed strings.Builder
	seed.WriteString(`
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  model TEXT,
  updated_at TEXT,
  agent_json TEXT
);
CREATE TABLE projection_agent_memories (
  memory_id TEXT PRIMARY KEY,
  agent_id TEXT,
  title TEXT,
  text TEXT,
  updated_at TEXT,
  archived_at TEXT
);
CREATE TABLE projection_agent_routines (
  routine_id TEXT PRIMARY KEY,
  agent_id TEXT,
  name TEXT,
  instruction TEXT,
  active INTEGER,
  updated_at TEXT
);
`)
	fmt.Fprintf(&seed, `INSERT INTO projection_agents VALUES ('%s', 'claude-sonnet-4-6', '2026-12-22T10:00:00Z', '{"id":"%s","display_name":"Alpha Ops","role":"Ops"}');`+"\n", agentAID, agentAID)
	fmt.Fprintf(&seed, `INSERT INTO projection_agents VALUES ('%s', 'gpt-5', '2026-12-22T10:00:00Z', '{"id":"%s","display_name":"Beta Growth","role":"Growth"}');`+"\n", agentBID, agentBID)

	// Agent A: 6 memories, 1 routine.
	for i := range 6 {
		fmt.Fprintf(&seed, "INSERT INTO projection_agent_memories VALUES ('mem-a-%02d', '%s', 'Alpha Note %02d', 'Alpha-only memory body %02d.', '2026-12-22T10:%02d:00Z', NULL);\n", i+1, agentAID, i+1, i+1, i+1)
	}
	fmt.Fprintf(&seed, "INSERT INTO projection_agent_routines VALUES ('rt-a-01', '%s', 'Alpha Routine 01', 'Alpha-only routine prompt.', 1, '2026-12-22T10:01:00Z');\n", agentAID)

	// Agent B: 12 memories, 17 routines.
	for i := range 12 {
		fmt.Fprintf(&seed, "INSERT INTO projection_agent_memories VALUES ('mem-b-%02d', '%s', 'Beta Note %02d', 'Beta-only memory body %02d.', '2026-12-22T11:%02d:00Z', NULL);\n", i+1, agentBID, i+1, i+1, i+1)
	}
	for i := range 17 {
		fmt.Fprintf(&seed, "INSERT INTO projection_agent_routines VALUES ('rt-b-%02d', '%s', 'Beta Routine %02d', 'Beta-only routine prompt %02d.', 1, '2026-12-22T11:%02d:00Z');\n", i+1, agentBID, i+1, i+1, i+1)
	}
	execSQLiteSeed(t, sqlite3Bin, dbPath, seed.String())

	countKinds := func(files []coreagents.RemoteFile) (mems, routines int) {
		for _, f := range files {
			switch f.Kind {
			case coreagents.FileKindMemory:
				mems++
			case coreagents.FileKindRoutine:
				routines++
			case coreagents.FileKindInstruction, coreagents.FileKindChannel, coreagents.FileKindMCP, coreagents.FileKindSkills, coreagents.FileKindMeta:
			}
		}
		return mems, routines
	}
	assertNoBleed := func(t *testing.T, snap coreagents.RemoteSnapshot, forbidden string) {
		t.Helper()
		for _, f := range snap.Files {
			if strings.Contains(f.Content, forbidden) || strings.Contains(f.RelPath, strings.ToLower(forbidden)) {
				t.Fatalf("cross-agent bleed (%q) in %s:\n%s", forbidden, f.RelPath, f.Content)
			}
		}
	}

	runAssertions := func(t *testing.T, label string, optsBase OpenBotCollectOptions) {
		t.Helper()

		// 1. Discovery preserves both agent-<uuid> IDs and exact counts.
		discovered, err := DiscoverOpenBotAgents(context.Background(), optsBase)
		if err != nil {
			t.Fatalf("%s DiscoverOpenBotAgents: %v", label, err)
		}
		if len(discovered) != 2 {
			t.Fatalf("%s expected 2 discovered agents, got %d: %+v", label, len(discovered), discovered)
		}
		byExt := make(map[string]coreagents.DiscoveredAgent, 2)
		for _, d := range discovered {
			byExt[d.ExternalID] = d
		}
		if a := byExt[agentAID]; a.NotesCount != 6 || a.RoutinesCount != 1 {
			t.Fatalf("%s Agent A counts = (notes=%d routines=%d), want (6, 1): %+v", label, a.NotesCount, a.RoutinesCount, a)
		}
		if b := byExt[agentBID]; b.NotesCount != 12 || b.RoutinesCount != 17 {
			t.Fatalf("%s Agent B counts = (notes=%d routines=%d), want (12, 17): %+v", label, b.NotesCount, b.RoutinesCount, b)
		}

		// 2. Explicit ExternalID isolation for both agents.
		optsA := optsBase
		optsA.ExternalID = agentAID
		snapA, err := CollectOpenBotSnapshot(context.Background(), optsA)
		if err != nil {
			t.Fatalf("%s Collect(A explicit): %v", label, err)
		}
		if m, r := countKinds(snapA.Files); m != 6 || r != 1 || snapA.ExternalID != agentAID {
			t.Fatalf("%s Agent A explicit = (ext=%q mem=%d rt=%d), want (%q, 6, 1)", label, snapA.ExternalID, m, r, agentAID)
		}
		assertNoBleed(t, snapA, "Beta-only")

		optsB := optsBase
		optsB.ExternalID = agentBID
		snapB, err := CollectOpenBotSnapshot(context.Background(), optsB)
		if err != nil {
			t.Fatalf("%s Collect(B explicit): %v", label, err)
		}
		if m, r := countKinds(snapB.Files); m != 12 || r != 17 || snapB.ExternalID != agentBID {
			t.Fatalf("%s Agent B explicit = (ext=%q mem=%d rt=%d), want (%q, 12, 17)", label, snapB.ExternalID, m, r, agentBID)
		}
		assertNoBleed(t, snapB, "Alpha-only")

		// 3. Auto-resolve from DisplayName (case-insensitive) when ExternalID is empty.
		optsAutoA := optsBase
		optsAutoA.DisplayName = "  alpha   ops "
		snapAutoA, err := CollectOpenBotSnapshot(context.Background(), optsAutoA)
		if err != nil {
			t.Fatalf("%s Collect(A auto DisplayName): %v", label, err)
		}
		if m, r := countKinds(snapAutoA.Files); m != 6 || r != 1 || snapAutoA.ResolvedExternalID != agentAID || snapAutoA.ExternalID != agentAID {
			t.Fatalf("%s Agent A auto = (ext=%q resolved=%q mem=%d rt=%d), want (%q, 6, 1)",
				label, snapAutoA.ExternalID, snapAutoA.ResolvedExternalID, m, r, agentAID)
		}
		assertNoBleed(t, snapAutoA, "Beta-only")

		// 4. Auto-resolve from Slug (case-insensitive) when ExternalID is empty.
		optsAutoB := optsBase
		optsAutoB.Slug = "BETA-GROWTH"
		snapAutoB, err := CollectOpenBotSnapshot(context.Background(), optsAutoB)
		if err != nil {
			t.Fatalf("%s Collect(B auto Slug): %v", label, err)
		}
		if m, r := countKinds(snapAutoB.Files); m != 12 || r != 17 || snapAutoB.ResolvedExternalID != agentBID || snapAutoB.ExternalID != agentBID {
			t.Fatalf("%s Agent B auto = (ext=%q resolved=%q mem=%d rt=%d), want (%q, 12, 17)",
				label, snapAutoB.ExternalID, snapAutoB.ResolvedExternalID, m, r, agentBID)
		}
		assertNoBleed(t, snapAutoB, "Alpha-only")

		// 5. Unmatched DisplayName/Slug falls back cleanly with empty ResolvedExternalID.
		optsMiss := optsBase
		optsMiss.DisplayName = "Nonexistent Agent"
		snapMiss, err := CollectOpenBotSnapshot(context.Background(), optsMiss)
		if err != nil {
			t.Fatalf("%s Collect(unmatched): %v", label, err)
		}
		if snapMiss.ResolvedExternalID != "" {
			t.Fatalf("%s unmatched should not set ResolvedExternalID, got %q", label, snapMiss.ResolvedExternalID)
		}
	}

	t.Run("sqlite3_cli", func(t *testing.T) {
		runAssertions(t, "cli", OpenBotCollectOptions{DataDir: dataDir, SQLite3Bin: sqlite3Bin})
	})
	t.Run("pure_go_sqlite", func(t *testing.T) {
		forcePureGoSQLiteForTest(t)
		runAssertions(t, "pure-go", OpenBotCollectOptions{DataDir: dataDir})
	})

	// Ambiguous duplicate display names must NOT guess an agent_id.
	ambigDir := t.TempDir()
	execSQLiteSeed(t, sqlite3Bin, filepath.Join(ambigDir, openbotDBFilename), `
CREATE TABLE projection_agents (agent_id TEXT PRIMARY KEY, agent_json TEXT, updated_at TEXT);
INSERT INTO projection_agents VALUES ('agent-11111111-1111-1111-1111-111111111111', '{"display_name":"Twin Bot"}', '2026-12-22T10:00:00Z');
INSERT INTO projection_agents VALUES ('agent-22222222-2222-2222-2222-222222222222', '{"display_name":"Twin Bot"}', '2026-12-22T10:00:00Z');
`)
	ambigSnap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:     ambigDir,
		DisplayName: "Twin Bot",
		SQLite3Bin:  sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot(ambiguous): %v", err)
	}
	if ambigSnap.ResolvedExternalID != "" {
		t.Fatalf("ambiguous DisplayName must not resolve, got %q", ambigSnap.ResolvedExternalID)
	}
	if ambigSnap.AvatarSynced {
		t.Fatalf("ambiguous multi-agent snapshot must not set AvatarSynced=true")
	}
}

func TestOpenBotAvatarMetadataAndRasterCollection(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, openbotDBFilename)

	const (
		agentID = "agent-22ad25e0-6b93-4f29-a833-b9f0dcfcb936"
		rawSeed = "TOP_SECRET_AVATAR_SEED_9f8e7d6c5b4a"
	)

	execSQLiteSeed(t, sqlite3Bin, dbPath, fmt.Sprintf(`
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  agent_json TEXT,
  updated_at TEXT
);
INSERT INTO projection_agents VALUES (
  '%s',
  '{"id":"%s","display_name":"Avatar Bot","avatarColor":"#3B82F6","avatarHue":210,"avatarSeed":"%s","avatarUrl":"openbot-avatar://agent/%s"}',
  '2026-12-22T10:00:00Z'
);
`, agentID, agentID, rawSeed, agentID))

	wantColor, wantVariant := coreagents.DeriveOpenBotBloubProfile(rawSeed, "210", "#3B82F6")

	// 1. Discovery extracts normalized color and deterministic safe Bloub variant (never raw seed).
	discovered, err := DiscoverOpenBotAgents(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("DiscoverOpenBotAgents: %v", err)
	}
	if len(discovered) != 1 || discovered[0].AvatarColor != wantColor || discovered[0].AvatarVariant != wantVariant {
		t.Fatalf("unexpected discovered avatar metadata: %+v (want color=%q variant=%q)", discovered, wantColor, wantVariant)
	}
	if !strings.HasPrefix(discovered[0].AvatarVariant, "bloub-") {
		t.Fatalf("expected OpenBot Bloub variant, got %q", discovered[0].AvatarVariant)
	}
	if strings.Contains(discovered[0].AvatarVariant, "SECRET") || strings.Contains(discovered[0].AvatarVariant, "9f8e") {
		t.Fatalf("raw avatarSeed leaked into AvatarVariant: %q", discovered[0].AvatarVariant)
	}

	// 2. Valid PNG in <dataDir>/avatars/agents/<agentID>.png is collected into snap.Avatar (not Files).
	avatarsDir := filepath.Join(dataDir, "avatars", "agents")
	if mkErr := os.MkdirAll(avatarsDir, 0o750); mkErr != nil {
		t.Fatalf("mkdir avatarsDir: %v", mkErr)
	}
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.SetRGBA(0, 0, color.RGBA{R: 0x3b, G: 0x82, B: 0xf6, A: 0xff})
	if encErr := png.Encode(&pngBuf, img); encErr != nil {
		t.Fatalf("png.Encode: %v", encErr)
	}
	pngBytes := pngBuf.Bytes()
	pngPath := filepath.Join(avatarsDir, agentID+".png")
	if wErr := os.WriteFile(pngPath, pngBytes, 0o600); wErr != nil {
		t.Fatalf("write png: %v", wErr)
	}

	snap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		ExternalID: agentID,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot(png): %v", err)
	}
	if !snap.AvatarSynced {
		t.Fatalf("expected resolved single-agent OpenBot snapshot to set AvatarSynced=true")
	}
	if snap.AvatarColor != wantColor || snap.AvatarVariant != wantVariant {
		t.Fatalf("snapshot avatar metadata = (%q, %q), want (%q, %q)", snap.AvatarColor, snap.AvatarVariant, wantColor, wantVariant)
	}
	if snap.Avatar == nil || snap.Avatar.MIME != coreagents.AvatarMIMEPNG {
		t.Fatalf("expected PNG Avatar payload, got %+v", snap.Avatar)
	}
	gotBytes, err := base64.StdEncoding.DecodeString(snap.Avatar.Data)
	if err != nil || !bytes.Equal(gotBytes, pngBytes) {
		t.Fatalf("decoded avatar bytes mismatch: err=%v len=%d", err, len(gotBytes))
	}
	for _, f := range snap.Files {
		if strings.Contains(f.RelPath, "avatar") || strings.Contains(f.Content, rawSeed) {
			t.Fatalf("avatar binary or rawSeed leaked into UTF-8 Files: %+v", f)
		}
	}

	// 3. Adversarial: SVG disguised as .png AND PNG-magic-prefixed SVG are strictly refused.
	for _, badContent := range [][]byte{
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		[]byte("\x89PNG\r\n\x1a\n<svg onload=alert(1)>"),
	} {
		if wErr := os.WriteFile(pngPath, badContent, 0o600); wErr != nil {
			t.Fatalf("write bad png: %v", wErr)
		}
		snapSVG, sErr := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
			DataDir:    dataDir,
			ExternalID: agentID,
			SQLite3Bin: sqlite3Bin,
		})
		if sErr != nil {
			t.Fatalf("CollectOpenBotSnapshot(bad png): %v", sErr)
		}
		if snapSVG.Avatar != nil {
			t.Fatalf("expected adversarial PNG payload to be refused, got %+v", snapSVG.Avatar)
		}
	}

	// 4. Adversarial: Oversized (> 128 KiB) PNG is strictly refused.
	oversized := append(append([]byte(nil), pngBytes...), make([]byte, coreagents.MaxAvatarBytes)...)
	if wErr := os.WriteFile(pngPath, oversized, 0o600); wErr != nil {
		t.Fatalf("write oversized png: %v", wErr)
	}
	snapBig, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		ExternalID: agentID,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot(oversized): %v", err)
	}
	if snapBig.Avatar != nil {
		t.Fatalf("expected oversized PNG to be refused, got %+v", snapBig.Avatar)
	}

	// 5. Adversarial: Symlinked avatar file pointing outside dataDir is strictly refused.
	if rmErr := os.Remove(pngPath); rmErr != nil {
		t.Fatalf("remove pngPath: %v", rmErr)
	}
	outsidePNG := filepath.Join(t.TempDir(), "outside.png")
	if wErr := os.WriteFile(outsidePNG, pngBytes, 0o600); wErr != nil {
		t.Fatalf("write outside png: %v", wErr)
	}
	if symErr := os.Symlink(outsidePNG, pngPath); symErr != nil {
		t.Fatalf("symlink png: %v", symErr)
	}
	snapSym, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		ExternalID: agentID,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot(symlink): %v", err)
	}
	if snapSym.Avatar != nil {
		t.Fatalf("expected symlinked avatar file to be refused, got %+v", snapSym.Avatar)
	}

	// 6. Valid WebP is collected cleanly once symlink is removed.
	if rmErr := os.Remove(pngPath); rmErr != nil {
		t.Fatalf("remove symlink: %v", rmErr)
	}
	webpBytes := []byte{
		'R', 'I', 'F', 'F', 0x1a, 0x00, 0x00, 0x00, 'W', 'E', 'B', 'P',
		'V', 'P', '8', 'L', 0x0e, 0x00, 0x00, 0x00,
		0x2f, 0x00, 0x00, 0x00, 0x10, 0x07, 0x10, 0x11, 0x11, 0x88, 0x88, 0xfe, 0x07, 0x00,
	}
	if wErr := os.WriteFile(filepath.Join(avatarsDir, agentID+".webp"), webpBytes, 0o600); wErr != nil {
		t.Fatalf("write webp: %v", wErr)
	}
	snapWebP, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		ExternalID: agentID,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot(webp): %v", err)
	}
	if snapWebP.Avatar == nil || snapWebP.Avatar.MIME != coreagents.AvatarMIMEWebP || !snapWebP.AvatarSynced {
		t.Fatalf("expected WebP Avatar payload with AvatarSynced=true, got avatar=%+v synced=%v", snapWebP.Avatar, snapWebP.AvatarSynced)
	}
}

func TestOpenBotBloubProfileDiscoveryAndSnapshot(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, openbotDBFilename)

	execSQLiteSeed(t, sqlite3Bin, dbPath, `
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  agent_json TEXT,
  updated_at TEXT
);
INSERT INTO projection_agents VALUES (
  'agent-11111111-2222-3333-4444-555555555555',
  '{"id":"agent-11111111-2222-3333-4444-555555555555","display_name":"Alfred","avatarColor":"#a3a3a3","avatarSeed":"mobile:2a8a95fb50fc466d9cf7c59d7c3bf8bd:face:555"}',
  '2026-12-22T10:00:00Z'
);
INSERT INTO projection_agents VALUES (
  'agent-66666666-7777-8888-9999-aaaaaaaaaaaa',
  '{"id":"agent-66666666-7777-8888-9999-aaaaaaaaaaaa","display_name":"Durin","avatarColor":"#8b5e3c","avatarHue":30,"avatarSeed":"first-bot:face:75"}',
  '2026-12-22T10:00:00Z'
);
INSERT INTO projection_agents VALUES (
  'agent-bbbbbbbb-cccc-dddd-eeee-ffffffffffff',
  '{"id":"agent-bbbbbbbb-cccc-dddd-eeee-ffffffffffff","display_name":"Hue Bot","avatarHue":30,"avatarSeed":"first-bot:face:75"}',
  '2026-12-22T10:00:00Z'
);
`)

	discovered, err := DiscoverOpenBotAgents(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("DiscoverOpenBotAgents: %v", err)
	}
	byName := make(map[string]coreagents.DiscoveredAgent, len(discovered))
	for _, d := range discovered {
		byName[d.DisplayName] = d
		if strings.Contains(d.AvatarVariant, "2a8a95fb") || strings.Contains(d.AvatarVariant, "first-bot") {
			t.Fatalf("raw avatarSeed leaked into AvatarVariant: %q", d.AvatarVariant)
		}
	}
	if a := byName["Alfred"]; a.AvatarColor != "#a3a3a3" || a.AvatarVariant != "bloub-squircle-heureux-plush" {
		t.Fatalf("Alfred discovery avatar = (%q, %q), want (#a3a3a3, bloub-squircle-heureux-plush)", a.AvatarColor, a.AvatarVariant)
	}
	if d := byName["Durin"]; d.AvatarColor != "#8b5e3c" || d.AvatarVariant != "bloub-hexagone-surpris-plush" {
		t.Fatalf("Durin discovery avatar = (%q, %q), want (#8b5e3c, bloub-hexagone-surpris-plush)", d.AvatarColor, d.AvatarVariant)
	}
	if h := byName["Hue Bot"]; h.AvatarColor != "#f08a24" || h.AvatarVariant != "bloub-hexagone-surpris-plush" {
		t.Fatalf("Hue Bot discovery avatar = (%q, %q), want (#f08a24, bloub-hexagone-surpris-plush)", h.AvatarColor, h.AvatarVariant)
	}

	alfredSnap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		ExternalID: "agent-11111111-2222-3333-4444-555555555555",
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot(Alfred): %v", err)
	}
	if alfredSnap.AvatarColor != "#a3a3a3" || alfredSnap.AvatarVariant != "bloub-squircle-heureux-plush" {
		t.Fatalf("Alfred snapshot avatar = (%q, %q)", alfredSnap.AvatarColor, alfredSnap.AvatarVariant)
	}

	durinSnap, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		ExternalID: "agent-66666666-7777-8888-9999-aaaaaaaaaaaa",
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot(Durin): %v", err)
	}
	if durinSnap.AvatarColor != "#8b5e3c" || durinSnap.AvatarVariant != "bloub-hexagone-surpris-plush" {
		t.Fatalf("Durin snapshot avatar = (%q, %q)", durinSnap.AvatarColor, durinSnap.AvatarVariant)
	}
}

func TestOpenBotProviderPushInstructionsAndAllowlist(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	rootDir := t.TempDir()
	dataDir := filepath.Join(rootDir, "openbot-data")
	wsA := filepath.Join(rootDir, "ws-agent-a")
	wsB := filepath.Join(rootDir, "ws-agent-b")
	backupDir := filepath.Join(rootDir, "replaced", "agents", "alpha")
	for _, d := range []string{dataDir, wsA, wsB} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	dbPath := filepath.Join(dataDir, openbotDBFilename)
	seedSQL := fmt.Sprintf(`
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  name TEXT,
  provider TEXT,
  workspace_path TEXT,
  agent_json TEXT
);
INSERT INTO projection_agents (agent_id, name, provider, workspace_path, agent_json) VALUES
  ('ag-a', 'Alpha', 'codex', '%s', '{}'),
  ('ag-b', 'Beta', 'claude', '%s', '{}');
`, wsA, wsB)
	cmd := exec.CommandContext(context.Background(), sqlite3Bin, dbPath, seedSQL) //nolint:gosec // test helper
	if out, cErr := cmd.CombinedOutput(); cErr != nil {
		t.Fatalf("seed openbot.db: %v\n%s", cErr, string(out))
	}
	dbBefore, readDBErr := os.ReadFile(dbPath) //nolint:gosec // test file
	if readDBErr != nil {
		t.Fatalf("read openbot.db before: %v", readDBErr)
	}

	fixedTime := func() time.Time { return time.Unix(1700001234, 0) }
	prov := &OpenBotProvider{
		DataDir:    dataDir,
		BackupDir:  backupDir,
		SQLite3Bin: sqlite3Bin,
		Now:        fixedTime,
	}
	cfgA := coreagents.WorkspaceConfig{
		Slug:       "alpha",
		Provider:   coreagents.ProviderOpenBot,
		Mode:       coreagents.SyncModeTwoWay,
		ExternalID: "ag-a",
	}
	cfgB := coreagents.WorkspaceConfig{
		Slug:       "beta",
		Provider:   coreagents.ProviderOpenBot,
		Mode:       coreagents.SyncModeTwoWay,
		ExternalID: "ag-b",
	}

	// 1. Empty workspacePath -> creates AGENTS.md (0644).
	if pErr := prov.Push(context.Background(), cfgA, nil, []coreagents.RemoteFile{
		{RelPath: coreagents.InstructionsFile, Kind: coreagents.FileKindInstruction, Content: "# Alpha Instructions v1\n"},
	}); pErr != nil {
		t.Fatalf("Push(empty wsA): %v", pErr)
	}
	gotA, rErr := os.ReadFile(filepath.Join(wsA, "AGENTS.md")) //nolint:gosec // test file
	if rErr != nil || string(gotA) != "# Alpha Instructions v1\n" {
		t.Fatalf("wsA AGENTS.md = %q, err=%v", string(gotA), rErr)
	}
	infoA, sErr := os.Stat(filepath.Join(wsA, "AGENTS.md"))
	if sErr != nil || infoA.Mode().Perm() != 0o644 {
		t.Fatalf("wsA AGENTS.md perm = %o, want 0644", infoA.Mode().Perm())
	}

	// 2. Existing AGENTS.md -> updates AGENTS.md and writes 0600 backup under BackupDir.
	if pErr := prov.Push(context.Background(), cfgA, nil, []coreagents.RemoteFile{
		{RelPath: coreagents.InstructionsFile, Kind: coreagents.FileKindInstruction, Content: "# Alpha Instructions v2\n"},
	}); pErr != nil {
		t.Fatalf("Push(update wsA): %v", pErr)
	}
	gotA2, rErr := os.ReadFile(filepath.Join(wsA, "AGENTS.md")) //nolint:gosec // test file
	if rErr != nil || string(gotA2) != "# Alpha Instructions v2\n" {
		t.Fatalf("wsA AGENTS.md v2 = %q, err=%v", string(gotA2), rErr)
	}
	backupPath := filepath.Join(backupDir, "openbot", "1700001234", "AGENTS.md")
	gotBackup, rErr := os.ReadFile(backupPath) //nolint:gosec // test file
	if rErr != nil || string(gotBackup) != "# Alpha Instructions v1\n" {
		t.Fatalf("backup AGENTS.md = %q, err=%v", string(gotBackup), rErr)
	}
	bInfo, sErr := os.Stat(backupPath)
	if sErr != nil || bInfo.Mode().Perm() != 0o600 {
		t.Fatalf("backup perm = %o, want 0600", bInfo.Mode().Perm())
	}

	// 3. Existing CLAUDE.md and NO AGENTS.md -> writes CLAUDE.md, does NOT create AGENTS.md, backs up prior CLAUDE.md.
	if wErr := os.WriteFile(filepath.Join(wsB, "CLAUDE.md"), []byte("# Old Claude MD\n"), 0o600); wErr != nil {
		t.Fatalf("seed wsB CLAUDE.md: %v", wErr)
	}
	if pErr := prov.Push(context.Background(), cfgB, nil, []coreagents.RemoteFile{
		{RelPath: coreagents.InstructionsFile, Kind: coreagents.FileKindInstruction, Content: "# New Claude MD\n"},
	}); pErr != nil {
		t.Fatalf("Push(wsB CLAUDE.md): %v", pErr)
	}
	gotBClaude, rErr := os.ReadFile(filepath.Join(wsB, "CLAUDE.md")) //nolint:gosec // test file
	if rErr != nil || string(gotBClaude) != "# New Claude MD\n" {
		t.Fatalf("wsB CLAUDE.md = %q, err=%v", string(gotBClaude), rErr)
	}
	if _, lErr := os.Lstat(filepath.Join(wsB, "AGENTS.md")); !os.IsNotExist(lErr) {
		t.Fatalf("expected wsB AGENTS.md not to be created when CLAUDE.md exists, err=%v", lErr)
	}
	claudeBackup := filepath.Join(backupDir, "openbot", "1700001234", "CLAUDE.md")
	gotCB, rErr := os.ReadFile(claudeBackup) //nolint:gosec // test file
	if rErr != nil || string(gotCB) != "# Old Claude MD\n" {
		t.Fatalf("backup CLAUDE.md = %q, err=%v", string(gotCB), rErr)
	}

	// 4. Both AGENTS.md AND CLAUDE.md exist -> writes AGENTS.md, leaves CLAUDE.md untouched.
	if wErr := os.WriteFile(filepath.Join(wsB, "AGENTS.md"), []byte("# Explicit Agents\n"), 0o600); wErr != nil {
		t.Fatalf("seed wsB AGENTS.md: %v", wErr)
	}
	if pErr := prov.Push(context.Background(), cfgB, nil, []coreagents.RemoteFile{
		{RelPath: coreagents.InstructionsFile, Kind: coreagents.FileKindInstruction, Content: "# Updated Agents Wins\n"},
	}); pErr != nil {
		t.Fatalf("Push(wsB both): %v", pErr)
	}
	if got, readErr := os.ReadFile(filepath.Join(wsB, "AGENTS.md")); readErr != nil || string(got) != "# Updated Agents Wins\n" { //nolint:gosec // test file
		t.Fatalf("expected AGENTS.md updated when both exist, got %q err=%v", string(got), readErr)
	}
	if got, readErr := os.ReadFile(filepath.Join(wsB, "CLAUDE.md")); readErr != nil || string(got) != "# New Claude MD\n" { //nolint:gosec // test file
		t.Fatalf("expected CLAUDE.md untouched when AGENTS.md also exists, got %q err=%v", string(got), readErr)
	}

	// 5. Secret-shaped line refused before touching disk.
	fakeSecret := "ghp_" + strings.Repeat("A1b2C3d4E", 4)
	if pErr := prov.Push(context.Background(), cfgA, nil, []coreagents.RemoteFile{
		{RelPath: coreagents.InstructionsFile, Kind: coreagents.FileKindInstruction, Content: "token = " + fakeSecret + "\n"},
	}); pErr == nil {
		t.Fatalf("expected secret-bearing INSTRUCTIONS.md to be refused")
	}

	// 6. Strict file allowlist: memory/*, routines/*, channels/*, mcp-servers.md, skills.md MUST all be refused!
	for _, disallowed := range []coreagents.RemoteFile{
		{RelPath: "memory/ops.md", Kind: coreagents.FileKindMemory, Content: "# Ops\n"},
		{RelPath: "routines/daily.md", Kind: coreagents.FileKindRoutine, Content: "# Daily\n"},
		{RelPath: "channels/general.md", Kind: coreagents.FileKindChannel, Content: "# General\n"},
		{RelPath: "mcp-servers.md", Kind: coreagents.FileKindMCP, Content: "# MCP\n"},
		{RelPath: "skills.md", Kind: coreagents.FileKindSkills, Content: "# Skills\n"},
	} {
		if pErr := prov.Push(context.Background(), cfgA, nil, []coreagents.RemoteFile{disallowed}); pErr == nil {
			t.Fatalf("expected Push to refuse %s on local OpenBot", disallowed.RelPath)
		}
		// Mixed batch with valid INSTRUCTIONS.md + disallowed file must fail atomically before writing.
		if pErr := prov.Push(context.Background(), cfgA, nil, []coreagents.RemoteFile{
			{RelPath: coreagents.InstructionsFile, Kind: coreagents.FileKindInstruction, Content: "# Should Not Write\n"},
			disallowed,
		}); pErr == nil {
			t.Fatalf("expected mixed batch containing %s to be refused", disallowed.RelPath)
		}
	}
	if got, readErr := os.ReadFile(filepath.Join(wsA, "AGENTS.md")); readErr != nil || string(got) != "# Alpha Instructions v2\n" { //nolint:gosec // test file
		t.Fatalf("wsA AGENTS.md mutated during refused push: %q err=%v", string(got), readErr)
	}

	// 7. Symlinked workspacePath and symlinked AGENTS.md / CLAUDE.md MUST be refused.
	outsideTarget := filepath.Join(t.TempDir(), "outside.md")
	if wErr := os.WriteFile(outsideTarget, []byte("untouched"), 0o600); wErr != nil {
		t.Fatalf("write outside: %v", wErr)
	}
	symWS := filepath.Join(rootDir, "ws-sym-target")
	if mkErr := os.MkdirAll(symWS, 0o750); mkErr != nil {
		t.Fatalf("mkdir symWS: %v", mkErr)
	}
	if slErr := os.Symlink(outsideTarget, filepath.Join(symWS, "CLAUDE.md")); slErr != nil {
		t.Fatalf("symlink CLAUDE.md: %v", slErr)
	}
	symProv := &OpenBotProvider{DataDir: dataDir, WorkspaceDir: symWS, SQLite3Bin: sqlite3Bin}
	if pErr := symProv.Push(context.Background(), cfgA, nil, []coreagents.RemoteFile{
		{RelPath: coreagents.InstructionsFile, Kind: coreagents.FileKindInstruction, Content: "# Escape\n"},
	}); !errors.Is(pErr, safefs.ErrSymlink) {
		t.Fatalf("expected ErrSymlink for symlinked CLAUDE.md, got %v", pErr)
	}
	symDirLink := filepath.Join(rootDir, "ws-symlink-dir")
	if slErr := os.Symlink(wsA, symDirLink); slErr != nil {
		t.Fatalf("symlink dir: %v", slErr)
	}
	symDirProv := &OpenBotProvider{DataDir: dataDir, WorkspaceDir: symDirLink, SQLite3Bin: sqlite3Bin}
	if pErr := symDirProv.Push(context.Background(), cfgA, nil, []coreagents.RemoteFile{
		{RelPath: coreagents.InstructionsFile, Kind: coreagents.FileKindInstruction, Content: "# Escape Dir\n"},
	}); !errors.Is(pErr, safefs.ErrSymlink) {
		t.Fatalf("expected ErrSymlink for symlinked workspace dir, got %v", pErr)
	}
	if got, readErr := os.ReadFile(outsideTarget); readErr != nil || string(got) != "untouched" { //nolint:gosec // test file
		t.Fatalf("outside symlink target was modified: %q err=%v", string(got), readErr)
	}

	// 8. openbot.db MUST remain 100% byte-for-byte identical.
	dbAfter, readAfterErr := os.ReadFile(dbPath) //nolint:gosec // test file
	if readAfterErr != nil {
		t.Fatalf("read openbot.db after: %v", readAfterErr)
	}
	if !bytes.Equal(dbBefore, dbAfter) {
		t.Fatalf("openbot.db was modified during OpenBotProvider.Push!")
	}
}

func TestResolveOpenBotAgentWorkspaceHardening(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	rootDir := t.TempDir()
	fakeHome := filepath.Join(rootDir, "fake-home")
	dataDir := filepath.Join(rootDir, "openbot-data")
	goodWS := filepath.Join(rootDir, "ws-good")
	symWS := filepath.Join(rootDir, "ws-symlink")
	fileWS := filepath.Join(rootDir, "ws-regular-file")
	for _, d := range []string{fakeHome, dataDir, goodWS, filepath.Join(dataDir, "workspace")} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	t.Setenv("HOME", fakeHome)
	if err := os.Symlink(goodWS, symWS); err != nil {
		t.Fatalf("symlink ws: %v", err)
	}
	if err := os.WriteFile(fileWS, []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("write regular file: %v", err)
	}

	dbPath := filepath.Join(dataDir, openbotDBFilename)
	seedSQL := fmt.Sprintf(`
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  name TEXT,
  provider TEXT,
  workspace_path TEXT,
  agent_json TEXT
);
INSERT INTO projection_agents (agent_id, name, provider, workspace_path, agent_json) VALUES
  ('ag-good', 'Good', 'codex', '%s', '{}'),
  ('ag-dotdot-abs', 'DotDotAbs', 'codex', '%s/../ws-good', '{}'),
  ('ag-dotdot-rel', 'DotDotRel', 'codex', '../ws-good', '{}'),
  ('ag-root', 'Root', 'codex', '/', '{}'),
  ('ag-home', 'Home', 'codex', '%s', '{}'),
  ('ag-sym', 'Sym', 'codex', '%s', '{}'),
  ('ag-file', 'File', 'codex', '%s', '{}');
`, goodWS, goodWS, fakeHome, symWS, fileWS)
	execSQLiteSeed(t, sqlite3Bin, dbPath, seedSQL)

	// 1. Valid ExternalID resolves cleanly.
	gotWS, gotProv, err := ResolveOpenBotAgentWorkspace(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		ExternalID: "ag-good",
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil || gotWS != goodWS || gotProv != "codex" {
		t.Fatalf("ResolveOpenBotAgentWorkspace(ag-good) = (%q, %q, %v), want (%q, codex, nil)", gotWS, gotProv, err, goodWS)
	}

	// 2. Reject ".." in absolute and relative opts.WorkspaceDir BEFORE filepath.Clean.
	for _, badWS := range []string{
		goodWS + "/../ws-good",
		"../ws-good",
		"sub/../ws-good",
		"/",
		"///",
		fakeHome,
		symWS,
		fileWS,
	} {
		if ws, _, rErr := ResolveOpenBotAgentWorkspace(context.Background(), OpenBotCollectOptions{
			DataDir:      dataDir,
			WorkspaceDir: badWS,
			SQLite3Bin:   sqlite3Bin,
		}); rErr == nil {
			t.Fatalf("expected ResolveOpenBotAgentWorkspace(WorkspaceDir=%q) to fail, got %q", badWS, ws)
		}
	}

	// 3. Reject ".." (abs & rel), "/", $HOME, symlinked dir, and regular file in SQLite workspace_path.
	for _, badID := range []string{"ag-dotdot-abs", "ag-dotdot-rel", "ag-root", "ag-home", "ag-sym", "ag-file"} {
		if ws, _, rErr := ResolveOpenBotAgentWorkspace(context.Background(), OpenBotCollectOptions{
			DataDir:    dataDir,
			ExternalID: badID,
			SQLite3Bin: sqlite3Bin,
		}); rErr == nil {
			t.Fatalf("expected ResolveOpenBotAgentWorkspace(ExternalID=%q) to fail, got %q", badID, ws)
		}
	}

	// 4. Unmatched ExternalID MUST fail closed — never fall back to another agent or <DataDir>/workspace!
	if ws, _, rErr := ResolveOpenBotAgentWorkspace(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		ExternalID: "ag-does-not-exist",
		SQLite3Bin: sqlite3Bin,
	}); rErr == nil {
		t.Fatalf("expected unmatched ExternalID to fail closed, got %q", ws)
	}

	// Single-agent DB with unmatched ExternalID must ALSO fail closed (not fall back to the single agent or <DataDir>/workspace).
	singleDataDir := filepath.Join(rootDir, "single-openbot-data")
	if mkErr := os.MkdirAll(filepath.Join(singleDataDir, "workspace"), 0o750); mkErr != nil {
		t.Fatalf("mkdir single workspace: %v", mkErr)
	}
	execSQLiteSeed(t, sqlite3Bin, filepath.Join(singleDataDir, openbotDBFilename), fmt.Sprintf(`
CREATE TABLE projection_agents (agent_id TEXT PRIMARY KEY, name TEXT, provider TEXT, workspace_path TEXT, agent_json TEXT);
INSERT INTO projection_agents VALUES ('ag-only', 'Only', 'claude', '%s', '{}');
`, goodWS))
	if ws, _, rErr := ResolveOpenBotAgentWorkspace(context.Background(), OpenBotCollectOptions{
		DataDir:    singleDataDir,
		ExternalID: "ag-wrong-id",
		SQLite3Bin: sqlite3Bin,
	}); rErr == nil {
		t.Fatalf("expected single-agent DB unmatched ExternalID to fail closed, got %q", ws)
	}

	// 5. Fallback <DataDir>/workspace being a symlink MUST be refused.
	symFallbackData := filepath.Join(rootDir, "sym-fallback-data")
	if mkErr := os.MkdirAll(symFallbackData, 0o750); mkErr != nil {
		t.Fatalf("mkdir symFallbackData: %v", mkErr)
	}
	if slErr := os.Symlink(goodWS, filepath.Join(symFallbackData, "workspace")); slErr != nil {
		t.Fatalf("symlink fallback workspace: %v", slErr)
	}
	if ws, _, rErr := ResolveOpenBotAgentWorkspace(context.Background(), OpenBotCollectOptions{
		DataDir:    symFallbackData,
		SQLite3Bin: sqlite3Bin,
	}); !errors.Is(rErr, safefs.ErrSymlink) {
		t.Fatalf("expected ErrSymlink for symlinked <DataDir>/workspace fallback, got ws=%q err=%v", ws, rErr)
	}
}

func TestOpenBotInstructionsPushFetchRoundTrip(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	rootDir := t.TempDir()
	dataDir := filepath.Join(rootDir, "openbot-data")
	wsA := filepath.Join(rootDir, "ws-a")
	wsB := filepath.Join(rootDir, "ws-b")
	for _, d := range []string{dataDir, wsA, wsB} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	dbPath := filepath.Join(dataDir, openbotDBFilename)
	seedSQL := fmt.Sprintf(`
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  name TEXT,
  provider TEXT,
  model TEXT,
  role TEXT,
  system_prompt TEXT,
  workspace_path TEXT,
  agent_json TEXT
);
INSERT INTO projection_agents VALUES
  ('ag-a', 'Alpha', 'codex', 'gpt-5', 'Engineer', 'DB system prompt for Alpha.', '%s', '{}'),
  ('ag-b', 'Beta', 'claude', 'claude-sonnet', 'Reviewer', 'DB system prompt for Beta.', '%s', '{}');
`, wsA, wsB)
	execSQLiteSeed(t, sqlite3Bin, dbPath, seedSQL)

	prov := &OpenBotProvider{
		DataDir:    dataDir,
		BackupDir:  filepath.Join(rootDir, "replaced"),
		SQLite3Bin: sqlite3Bin,
		Now:        func() time.Time { return time.Unix(1700002000, 0) },
	}
	cfgA := coreagents.WorkspaceConfig{
		Slug:       "alpha",
		Provider:   coreagents.ProviderOpenBot,
		Mode:       coreagents.SyncModeTwoWay,
		ExternalID: "ag-a",
	}
	cfgB := coreagents.WorkspaceConfig{
		Slug:       "beta",
		Provider:   coreagents.ProviderOpenBot,
		Mode:       coreagents.SyncModeTwoWay,
		ExternalID: "ag-b",
	}

	findFile := func(t *testing.T, snap coreagents.RemoteSnapshot, rel string) coreagents.RemoteFile {
		t.Helper()
		for _, f := range snap.Files {
			if f.RelPath == rel {
				return f
			}
		}
		t.Fatalf("snapshot missing %s: %+v", rel, snap.Files)
		return coreagents.RemoteFile{}
	}

	// 1. Push raw INSTRUCTIONS.md -> Fetch -> exact byte-for-byte & SHA256 match (zero wrapper, zero drift).
	pushedV1 := "# Alpha Workspace Rules\n\n- Always verify before shipping.\n- Keep diffs focused.\n"
	if err := prov.Push(context.Background(), cfgA, nil, []coreagents.RemoteFile{
		{RelPath: coreagents.InstructionsFile, Kind: coreagents.FileKindInstruction, Content: pushedV1},
	}); err != nil {
		t.Fatalf("Push(ag-a v1): %v", err)
	}
	snapA1, err := prov.Fetch(context.Background(), cfgA, nil)
	if err != nil {
		t.Fatalf("Fetch(ag-a v1): %v", err)
	}
	gotInstr1 := findFile(t, snapA1, coreagents.InstructionsFile)
	if gotInstr1.Content != pushedV1 {
		t.Fatalf("Push->Fetch content drift:\ngot:  %q\nwant: %q", gotInstr1.Content, pushedV1)
	}
	if gotInstr1.SHA256 != coreagents.ContentSHA256(pushedV1) {
		t.Fatalf("Push->Fetch SHA256 drift: got %q, want %q", gotInstr1.SHA256, coreagents.ContentSHA256(pushedV1))
	}
	// DB profile metadata is still preserved cleanly in read-only agent-profile.md.
	gotProfile := findFile(t, snapA1, "agent-profile.md")
	if !strings.Contains(gotProfile.Content, "Alpha") || !strings.Contains(gotProfile.Content, "DB system prompt for Alpha.") {
		t.Fatalf("expected agent-profile.md to preserve DB metadata, got:\n%s", gotProfile.Content)
	}

	// Second Push->Fetch cycle with the fetched content stays byte-for-byte identical (zero double-wrapping).
	if pErr := prov.Push(context.Background(), cfgA, nil, []coreagents.RemoteFile{gotInstr1}); pErr != nil {
		t.Fatalf("Push(ag-a repeat): %v", pErr)
	}
	snapA2, err := prov.Fetch(context.Background(), cfgA, nil)
	if err != nil {
		t.Fatalf("Fetch(ag-a repeat): %v", err)
	}
	gotInstr2 := findFile(t, snapA2, coreagents.InstructionsFile)
	if gotInstr2.Content != pushedV1 || gotInstr2.SHA256 != gotInstr1.SHA256 {
		t.Fatalf("repeat Push->Fetch drifted:\ngot:  %q (%s)\nwant: %q (%s)", gotInstr2.Content, gotInstr2.SHA256, pushedV1, gotInstr1.SHA256)
	}

	// 2. Existing CLAUDE.md (no AGENTS.md): Push -> Fetch round-trip uses CLAUDE.md with zero drift.
	if wErr := os.WriteFile(filepath.Join(wsB, "CLAUDE.md"), []byte("# Initial Claude\n"), 0o600); wErr != nil {
		t.Fatalf("seed wsB CLAUDE.md: %v", wErr)
	}
	pushedClaude := "# Updated Claude Rules\n\nFocus on security reviews.\n"
	if pErr := prov.Push(context.Background(), cfgB, nil, []coreagents.RemoteFile{
		{RelPath: coreagents.InstructionsFile, Kind: coreagents.FileKindInstruction, Content: pushedClaude},
	}); pErr != nil {
		t.Fatalf("Push(ag-b CLAUDE.md): %v", pErr)
	}
	if _, lErr := os.Lstat(filepath.Join(wsB, "AGENTS.md")); !os.IsNotExist(lErr) {
		t.Fatalf("AGENTS.md must not be created when CLAUDE.md exists")
	}
	snapB, err := prov.Fetch(context.Background(), cfgB, nil)
	if err != nil {
		t.Fatalf("Fetch(ag-b): %v", err)
	}
	gotClaude := findFile(t, snapB, coreagents.InstructionsFile)
	if gotClaude.Content != pushedClaude || gotClaude.SHA256 != coreagents.ContentSHA256(pushedClaude) {
		t.Fatalf("CLAUDE.md Push->Fetch drift:\ngot:  %q (%s)\nwant: %q (%s)", gotClaude.Content, gotClaude.SHA256, pushedClaude, coreagents.ContentSHA256(pushedClaude))
	}

	// 3. Initial Fetch when no AGENTS.md exists yet -> Edit -> Push -> Fetch: ZERO double-wrapping!
	wsC := filepath.Join(rootDir, "ws-c")
	if mkErr := os.MkdirAll(wsC, 0o750); mkErr != nil {
		t.Fatalf("mkdir wsC: %v", mkErr)
	}
	execSQLiteSeed(t, sqlite3Bin, dbPath, fmt.Sprintf(`
INSERT INTO projection_agents VALUES
  ('ag-c', 'Gamma', 'codex', 'gpt-5', 'Analyst', 'Initial DB prompt.', '%s', '{}');
`, wsC))
	cfgC := coreagents.WorkspaceConfig{Slug: "gamma", Provider: coreagents.ProviderOpenBot, Mode: coreagents.SyncModeTwoWay, ExternalID: "ag-c"}
	snapC0, err := prov.Fetch(context.Background(), cfgC, nil)
	if err != nil {
		t.Fatalf("Fetch(ag-c initial): %v", err)
	}
	editedC := findFile(t, snapC0, coreagents.InstructionsFile).Content + "\nExtra user instruction.\n"
	if pErr := prov.Push(context.Background(), cfgC, nil, []coreagents.RemoteFile{
		{RelPath: coreagents.InstructionsFile, Kind: coreagents.FileKindInstruction, Content: editedC},
	}); pErr != nil {
		t.Fatalf("Push(ag-c edited): %v", pErr)
	}
	snapC1, err := prov.Fetch(context.Background(), cfgC, nil)
	if err != nil {
		t.Fatalf("Fetch(ag-c post-push): %v", err)
	}
	gotC1 := findFile(t, snapC1, coreagents.InstructionsFile)
	if gotC1.Content != editedC || gotC1.SHA256 != coreagents.ContentSHA256(editedC) {
		t.Fatalf("initial-DB Push->Fetch drifted or double-wrapped:\ngot:  %q\nwant: %q", gotC1.Content, editedC)
	}
	if strings.Count(gotC1.Content, "# OpenBot Instructions") != 1 {
		t.Fatalf("expected zero double-wrapping of # OpenBot Instructions, got:\n%s", gotC1.Content)
	}
}

func TestOpenBotSnapshotDisplayNameRenameAndFallback(t *testing.T) {
	sqlite3Bin := requireSQLite3(t)
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, openbotDBFilename)
	const agentUUID = "agent-11111111-2222-3333-4444-555555555555"

	execSQLiteSeed(t, sqlite3Bin, dbPath, fmt.Sprintf(`
CREATE TABLE projection_agents (
  agent_id TEXT PRIMARY KEY,
  slug TEXT,
  name TEXT,
  display_name TEXT,
  agent_json TEXT,
  updated_at TEXT
);
INSERT INTO projection_agents (agent_id, slug, name, display_name, agent_json, updated_at) VALUES
  ('%s', 'atlas', 'Atlas', 'Atlas', '{"id":"%s","display_name":"Atlas"}', '2026-12-25T10:00:00Z');
`, agentUUID, agentUUID))

	// 1. Initial snapshot carries live display_name "Atlas".
	snap1, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:     dataDir,
		ExternalID:  agentUUID,
		DisplayName: "Atlas",
		SQLite3Bin:  sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot(Atlas): %v", err)
	}
	if snap1.DisplayName != "Atlas" {
		t.Fatalf("snap1.DisplayName = %q, want %q", snap1.DisplayName, "Atlas")
	}

	// 2. Agent renamed in OpenBot ("Atlas" -> "Beacon") with same agent_id:
	// CollectOpenBotSnapshot must return "Beacon" even when opts.DisplayName still has "Atlas".
	execSQLiteSeed(t, sqlite3Bin, dbPath, fmt.Sprintf(`
UPDATE projection_agents
SET name = '  Beacon  ', display_name = '  Beacon  ', agent_json = '{"id":"%s","display_name":"Beacon"}', updated_at = '2026-12-25T11:00:00Z'
WHERE agent_id = '%s';
`, agentUUID, agentUUID))
	snap2, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:     dataDir,
		ExternalID:  agentUUID,
		DisplayName: "Atlas",
		SQLite3Bin:  sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot(Beacon): %v", err)
	}
	if snap2.DisplayName != "Beacon" {
		t.Fatalf("snap2.DisplayName = %q, want %q", snap2.DisplayName, "Beacon")
	}

	// 3. Missing display_name/name in OpenBot MUST NOT fall back to raw agent_id UUID, slug, or old opts.DisplayName.
	execSQLiteSeed(t, sqlite3Bin, dbPath, fmt.Sprintf(`
UPDATE projection_agents
SET name = '', display_name = '', agent_json = '{"id":"%s","slug":"atlas"}', updated_at = '2026-12-25T12:00:00Z'
WHERE agent_id = '%s';
`, agentUUID, agentUUID))
	snap3, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:     dataDir,
		ExternalID:  agentUUID,
		DisplayName: "Atlas",
		SQLite3Bin:  sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot(empty name): %v", err)
	}
	if snap3.DisplayName != "" {
		t.Fatalf("snap3.DisplayName = %q, want empty string (must not fall back to UUID/slug/opts.DisplayName)", snap3.DisplayName)
	}

	// 4. Over-length display_name is capped cleanly to MaxDisplayNameLen, and secret-like display_name fails closed.
	longName := strings.Repeat("N", coreagents.MaxDisplayNameLen+20)
	execSQLiteSeed(t, sqlite3Bin, dbPath, fmt.Sprintf(`
UPDATE projection_agents SET display_name = '%s', name = '', agent_json = '{}' WHERE agent_id = '%s';
`, longName, agentUUID))
	snapLong, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		ExternalID: agentUUID,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot(long name): %v", err)
	}
	if len(snapLong.DisplayName) != coreagents.MaxDisplayNameLen {
		t.Fatalf("len(snapLong.DisplayName) = %d, want %d", len(snapLong.DisplayName), coreagents.MaxDisplayNameLen)
	}

	syntheticSecret := "ghp_" + strings.Repeat("A1b2C3d4E", 4)
	execSQLiteSeed(t, sqlite3Bin, dbPath, fmt.Sprintf(`
UPDATE projection_agents SET display_name = '%s', name = '', agent_json = '{}' WHERE agent_id = '%s';
`, syntheticSecret, agentUUID))
	snapSecret, err := CollectOpenBotSnapshot(context.Background(), OpenBotCollectOptions{
		DataDir:    dataDir,
		ExternalID: agentUUID,
		SQLite3Bin: sqlite3Bin,
	})
	if err != nil {
		t.Fatalf("CollectOpenBotSnapshot(secret name): %v", err)
	}
	if snapSecret.DisplayName != "" {
		t.Fatalf("expected secret-like display_name dropped, got %q", snapSecret.DisplayName)
	}
}
