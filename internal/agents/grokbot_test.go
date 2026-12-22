//go:build unix

package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

func TestGrokBotDiscoverCollectAndExclusions(t *testing.T) {
	dir := t.TempDir()
	fakeTok := "ghp_" + "0123456789abcdefghij" + "1234567890"
	fakeKey := "sk_" + "live_" + "0123456789abcdefghij" + "123456"

	mustWrite := func(rel, body string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	mustWrite("AGENTS.md", "# Grok Agent\n\nBe direct.\nAPI_TOKEN="+fakeTok+"\n")
	mustWrite("rules/style.md", "# Style\n\nKeep diffs minimal.\n")
	mustWrite("memory/context.md", "# Context\n\nRepo uses Go.\n")
	mustWrite("memory-v2/nested/note.md", "# V2 Note\n\nStructured note.\n")
	mustWrite("agents/reviewer.md", "# Reviewer\n\nCheck security boundaries.\n")
	mustWrite("mcp_credentials.json", `{"token":"`+fakeKey+`"}`)
	mustWrite(".env", "SECRET_KEY="+fakeKey+"\n")
	mustWrite("leader-1.sock", "socket-placeholder")
	mustWrite("config.toml", `
[mcp_servers.docs]
transport = "http"
url = "https://user:pass@docs.example.com/mcp?token=`+fakeTok+`"
enabled = true

[mcp_servers.docs.headers]
Authorization = "Bearer `+fakeKey+`"

[mcp_servers.local-tools]
command = "npx"
enabled = false

[mcp_servers.local-tools.env]
API_KEY = "`+fakeKey+`"
`)
	if err := os.MkdirAll(filepath.Join(dir, "skills", "code-review"), 0o750); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}

	// Symlinked file inside memory/ must be ignored and set CompleteInventory=false.
	outside := filepath.Join(t.TempDir(), "escape.md")
	if err := os.WriteFile(outside, []byte("OUTSIDE_ESCAPE_CONTENT"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "memory", "escape.md")); err != nil {
		t.Fatalf("symlink escape.md: %v", err)
	}

	discovered, err := DiscoverGrokBotAgents(context.Background(), GrokBotCollectOptions{
		DataDir: dir,
		Machine: "dev-box",
		Now:     func() time.Time { return time.Unix(1700000000, 0) },
	})
	if err != nil {
		t.Fatalf("DiscoverGrokBotAgents: %v", err)
	}
	if len(discovered) != 1 {
		t.Fatalf("expected 1 discovered grokbot agent, got %+v", discovered)
	}
	d := discovered[0]
	if d.Provider != coreagents.ProviderGrokBot || !d.CanPush || d.NotesCount != 4 || d.SkillsCount != 1 || d.MCPCount != 2 {
		t.Fatalf("unexpected grokbot discovery: %+v", d)
	}

	snap, err := CollectGrokBotSnapshot(context.Background(), GrokBotCollectOptions{
		DataDir: dir,
		Machine: "dev-box",
		Now:     func() time.Time { return time.Unix(1700000000, 0) },
	})
	if err != nil {
		t.Fatalf("CollectGrokBotSnapshot: %v", err)
	}
	if snap.CompleteInventory {
		t.Fatal("expected CompleteInventory=false because of symlinked memory/escape.md")
	}

	byPath := make(map[string]coreagents.RemoteFile, len(snap.Files))
	for _, f := range snap.Files {
		byPath[f.RelPath] = f
		if line, hit := secret.FirstLine(f.Content); hit {
			t.Fatalf("file %s contains unredacted secret at line %d:\n%s", f.RelPath, line, f.Content)
		}
		for _, forbidden := range []string{fakeTok, fakeKey, "OUTSIDE_ESCAPE_CONTENT", "user:pass", "socket-placeholder"} {
			if strings.Contains(f.Content, forbidden) {
				t.Fatalf("file %s leaked forbidden string %q:\n%s", f.RelPath, forbidden, f.Content)
			}
		}
	}

	for _, wantPath := range []string{
		"INSTRUCTIONS.md",
		"memory/context.md",
		"memory/rules/style.md",
		"memory/v2/nested/note.md",
		"memory/agents/reviewer.md",
		"skills.md",
		"mcp-servers.md",
	} {
		if _, ok := byPath[wantPath]; !ok {
			t.Fatalf("missing expected snapshot file %s; got=%v", wantPath, snap.Files)
		}
	}
	if !strings.Contains(byPath["INSTRUCTIONS.md"].Content, redactedLineMarker) {
		t.Fatalf("expected redacted marker in INSTRUCTIONS.md:\n%s", byPath["INSTRUCTIONS.md"].Content)
	}
	if !strings.Contains(byPath["mcp-servers.md"].Content, "https://docs.example.com/mcp") {
		t.Fatalf("expected sanitized MCP URL in mcp-servers.md:\n%s", byPath["mcp-servers.md"].Content)
	}

	// Symlinked root directory is refused.
	symRoot := filepath.Join(t.TempDir(), "grok-link")
	if err := os.Symlink(dir, symRoot); err != nil {
		t.Fatalf("symlink root: %v", err)
	}
	if _, err := CollectGrokBotSnapshot(context.Background(), GrokBotCollectOptions{DataDir: symRoot}); err == nil {
		t.Fatal("CollectGrokBotSnapshot accepted symlinked root")
	}
}

func TestGrokBotLocalProviderPushGuardsAndBackup(t *testing.T) {
	dir := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "replaced")
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("old instructions\n"), 0o600); err != nil {
		t.Fatalf("seed AGENTS.md: %v", err)
	}

	prov := &GrokBotLocalProvider{
		DataDir:   dir,
		BackupDir: backupDir,
		Now:       func() time.Time { return time.Unix(1700001234, 0) },
	}
	if !prov.Capabilities().CanPull || !prov.Capabilities().CanPush {
		t.Fatalf("unexpected capabilities: %+v", prov.Capabilities())
	}

	cfg := coreagents.WorkspaceConfig{Slug: "grok-main", Provider: coreagents.ProviderGrokBot, Mode: coreagents.SyncModeTwoWay}
	err := prov.Push(context.Background(), cfg, nil, []coreagents.RemoteFile{
		{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "new instructions\n"},
		{RelPath: "memory/notes.md", Kind: coreagents.FileKindMemory, Content: "# Notes\n"},
		{RelPath: "rules/style.md", Kind: coreagents.FileKindMemory, Content: "# Style\n"},
		{RelPath: "memory/rules/review.md", Kind: coreagents.FileKindMemory, Content: "# Review\n"},
	})
	if err != nil {
		t.Fatalf("Push valid markdown files: %v", err)
	}

	// Verify written content and non-executable 0644 mode.
	for _, tc := range []struct {
		rel  string
		want string
	}{
		{"AGENTS.md", "new instructions\n"},
		{"memory/notes.md", "# Notes\n"},
		{"rules/style.md", "# Style\n"},
		{"rules/review.md", "# Review\n"},
	} {
		full := filepath.Join(dir, filepath.FromSlash(tc.rel))
		info, statErr := os.Lstat(full)
		if statErr != nil {
			t.Fatalf("lstat %s: %v", tc.rel, statErr)
		}
		if info.Mode().Perm()&0o111 != 0 {
			t.Fatalf("%s has executable bits: %o", tc.rel, info.Mode().Perm())
		}
		//nolint:gosec // test reads temp file
		raw, rErr := os.ReadFile(full)
		if rErr != nil || string(raw) != tc.want {
			t.Fatalf("%s = (%q, %v), want %q", tc.rel, string(raw), rErr, tc.want)
		}
	}

	// Verify backup of overwritten AGENTS.md exists.
	backupFile := filepath.Join(backupDir, "grokbot", "1700001234", "AGENTS.md")
	//nolint:gosec // test reads temp backup file
	backedUp, err := os.ReadFile(backupFile)
	if err != nil || string(backedUp) != "old instructions\n" {
		t.Fatalf("backup file = (%q, %v), want old instructions", string(backedUp), err)
	}

	// Refusals: secret content, config.toml, mcp_credentials.json, unmanaged paths, symlinks.
	fakeTok := "ghp_" + "0123456789abcdefghij" + "1234567890"
	refusedCases := []coreagents.RemoteFile{
		{RelPath: "INSTRUCTIONS.md", Content: "TOKEN=" + fakeTok + "\n"},
		{RelPath: "config.toml", Content: "x = 1\n"},
		{RelPath: "mcp_credentials.json", Content: "{}"},
		{RelPath: "mcp-servers.md", Content: "# MCP\n"},
		{RelPath: "skills.md", Content: "# Skills\n"},
		{RelPath: "memory/nested/deep.md", Content: "nope"},
		{RelPath: "memory/.hidden.md", Content: "nope"},
		{RelPath: "memory/script.sh", Content: "echo hi"},
	}
	for _, rf := range refusedCases {
		if pushErr := prov.Push(context.Background(), cfg, nil, []coreagents.RemoteFile{rf}); pushErr == nil {
			t.Fatalf("Push unexpectedly accepted %q", rf.RelPath)
		}
	}

	// Symlink target refusal.
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("untouched"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "memory", "sym.md")); err != nil {
		t.Fatalf("symlink sym.md: %v", err)
	}
	if pushErr := prov.Push(context.Background(), cfg, nil, []coreagents.RemoteFile{
		{RelPath: "memory/sym.md", Content: "overwritten"},
	}); pushErr == nil {
		t.Fatal("Push overwrote symlinked memory/sym.md")
	}
	//nolint:gosec // test reads temp file
	stillOutside, readErr := os.ReadFile(outside)
	if readErr != nil {
		t.Fatalf("read outside: %v", readErr)
	}
	if string(stillOutside) != "untouched" {
		t.Fatalf("symlink target was modified: %q", string(stillOutside))
	}
}
