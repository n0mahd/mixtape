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

func TestMuseDiscoverCollectAndExclusions(t *testing.T) {
	dir := t.TempDir()
	shareSkills := filepath.Join(t.TempDir(), "share-skills")
	fakeTok := "ghp_" + "0123456789abcdefghij" + "1234567890"
	fakeKey := "sk_" + "live_" + "0123456789abcdefghij" + "123456"

	mustWrite := func(base, rel, body string) {
		t.Helper()
		full := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	mustWrite(dir, "AGENTS.md", "# Muse Instructions\n\nWrite concise plans.\nAPI_KEY="+fakeTok+"\n")
	mustWrite(dir, "memory/projects/web.md", "# Web Project\n\nUse semantic HTML.\n")
	mustWrite(dir, "memory/local-tracing/trace.md", "TRACE_MUST_NOT_COLLECT")
	mustWrite(dir, "memory/session-log.jsonl", `{"secret":"`+fakeKey+`"}`)
	mustWrite(dir, "local-tracing/event.jsonl", `{"trace":"secret"}`)
	mustWrite(dir, "credentials.json", `{"apiKey":"`+fakeKey+`"}`)
	mustWrite(dir, "settings.json", `{
  "mcpServers": {
    "notes": {
      "type": "http",
      "url": "https://user:pass@notes.example.com/mcp?api_key=`+fakeTok+`",
      "headers": {"Authorization": "Bearer `+fakeKey+`"},
      "enabled": true
    },
    "stdio-tool": {
      "command": "mxtp",
      "env": {"SECRET": "`+fakeKey+`"},
      "disabled": true
    }
  },
  "apiKey": "`+fakeKey+`"
}`)
	if err := os.MkdirAll(filepath.Join(dir, "skills", "muse-skill-1"), 0o750); err != nil {
		t.Fatalf("mkdir cfg skill: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(shareSkills, "muse-skill-2"), 0o750); err != nil {
		t.Fatalf("mkdir share skill: %v", err)
	}

	// Symlinked file in memory/ must be refused without following.
	outside := filepath.Join(t.TempDir(), "escape.md")
	if err := os.WriteFile(outside, []byte("MUSE_OUTSIDE_SECRET"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "memory", "escape.md")); err != nil {
		t.Fatalf("symlink escape.md: %v", err)
	}

	discovered, err := DiscoverMuseAgents(context.Background(), MuseCollectOptions{
		DataDir:       dir,
		ShareSkillDir: shareSkills,
		Machine:       "workstation",
		Now:           func() time.Time { return time.Unix(1700000000, 0) },
	})
	if err != nil {
		t.Fatalf("DiscoverMuseAgents: %v", err)
	}
	if len(discovered) != 1 {
		t.Fatalf("expected 1 discovered muse agent, got %+v", discovered)
	}
	d := discovered[0]
	if d.Provider != coreagents.ProviderMuse || !d.CanPush || d.NotesCount != 1 || d.SkillsCount != 2 || d.MCPCount != 2 {
		t.Fatalf("unexpected muse discovery: %+v", d)
	}

	snap, err := CollectMuseSnapshot(context.Background(), MuseCollectOptions{
		DataDir:       dir,
		ShareSkillDir: shareSkills,
		Machine:       "workstation",
		Now:           func() time.Time { return time.Unix(1700000000, 0) },
	})
	if err != nil {
		t.Fatalf("CollectMuseSnapshot: %v", err)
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
		for _, forbidden := range []string{fakeTok, fakeKey, "TRACE_MUST_NOT_COLLECT", "MUSE_OUTSIDE_SECRET", "user:pass"} {
			if strings.Contains(f.Content, forbidden) {
				t.Fatalf("file %s leaked forbidden string %q:\n%s", f.RelPath, forbidden, f.Content)
			}
		}
	}

	for _, wantPath := range []string{
		"INSTRUCTIONS.md",
		"memory/projects/web.md",
		"skills.md",
		"mcp-servers.md",
	} {
		if _, ok := byPath[wantPath]; !ok {
			t.Fatalf("missing expected muse file %s; got=%v", wantPath, snap.Files)
		}
	}
	if !strings.Contains(byPath["INSTRUCTIONS.md"].Content, redactedLineMarker) {
		t.Fatalf("expected redacted marker in INSTRUCTIONS.md:\n%s", byPath["INSTRUCTIONS.md"].Content)
	}
	if !strings.Contains(byPath["skills.md"].Content, "muse-skill-1") || !strings.Contains(byPath["skills.md"].Content, "muse-skill-2") {
		t.Fatalf("expected both config and share skills in skills.md:\n%s", byPath["skills.md"].Content)
	}
	if !strings.Contains(byPath["mcp-servers.md"].Content, "https://notes.example.com/mcp") {
		t.Fatalf("expected sanitized URL in mcp-servers.md:\n%s", byPath["mcp-servers.md"].Content)
	}
}

func TestMuseLocalProviderPushGuardsAndBackup(t *testing.T) {
	dir := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "replaced")
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("prior muse rules\n"), 0o600); err != nil {
		t.Fatalf("seed AGENTS.md: %v", err)
	}

	prov := &MuseLocalProvider{
		DataDir:   dir,
		BackupDir: backupDir,
		Now:       func() time.Time { return time.Unix(1700005678, 0) },
	}
	if !prov.Capabilities().CanPull || !prov.Capabilities().CanPush {
		t.Fatalf("unexpected capabilities: %+v", prov.Capabilities())
	}

	cfg := coreagents.WorkspaceConfig{Slug: "muse-main", Provider: coreagents.ProviderMuse, Mode: coreagents.SyncModeTwoWay}
	if err := prov.Push(context.Background(), cfg, nil, []coreagents.RemoteFile{
		{RelPath: "INSTRUCTIONS.md", Kind: coreagents.FileKindInstruction, Content: "updated muse rules\n"},
		{RelPath: "memory/summary.md", Kind: coreagents.FileKindMemory, Content: "# Summary\n"},
	}); err != nil {
		t.Fatalf("MuseLocalProvider.Push valid files: %v", err)
	}

	for _, tc := range []struct {
		rel  string
		want string
	}{
		{"AGENTS.md", "updated muse rules\n"},
		{"memory/summary.md", "# Summary\n"},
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

	backupFile := filepath.Join(backupDir, "muse", "1700005678", "AGENTS.md")
	//nolint:gosec // test reads temp backup file
	backedUp, err := os.ReadFile(backupFile)
	if err != nil || string(backedUp) != "prior muse rules\n" {
		t.Fatalf("backup = (%q, %v), want prior muse rules", string(backedUp), err)
	}

	// Refusals: secrets, settings.json, credentials.json, rules/*, nested subdirs, symlinks.
	fakeTok := "ghp_" + "0123456789abcdefghij" + "1234567890"
	for _, rf := range []coreagents.RemoteFile{
		{RelPath: "INSTRUCTIONS.md", Content: "TOKEN=" + fakeTok + "\n"},
		{RelPath: "settings.json", Content: "{}"},
		{RelPath: "credentials.json", Content: "{}"},
		{RelPath: "rules/style.md", Content: "# Not allowed in Muse"},
		{RelPath: "memory/nested/deep.md", Content: "nope"},
		{RelPath: "memory/run.sh", Content: "echo hi"},
	} {
		if pushErr := prov.Push(context.Background(), cfg, nil, []coreagents.RemoteFile{rf}); pushErr == nil {
			t.Fatalf("MuseLocalProvider.Push unexpectedly accepted %q", rf.RelPath)
		}
	}
}

func TestMuseSnapshotCollisionAndOverlongPathSkipsGracefully(t *testing.T) {
	dir := t.TempDir()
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

	mustWrite("AGENTS.md", "# Muse\n")
	mustWrite("memory/clean.md", "# Clean\n")
	longSeg := strings.Repeat("m", 120)
	mustWrite("memory/"+longSeg+"/"+longSeg+"/overlong.md", "# Too long\n")
	mustWrite("memory/Topic/a.md", "# Upper\n")
	mustWrite("memory/topic/b.md", "# Lower\n")

	snap, err := CollectMuseSnapshot(context.Background(), MuseCollectOptions{
		DataDir: dir,
		Now:     func() time.Time { return time.Unix(1700000000, 0) },
	})
	if err != nil {
		t.Fatalf("CollectMuseSnapshot aborted instead of skipping offending files: %v", err)
	}
	if snap.CompleteInventory {
		t.Fatal("expected CompleteInventory=false when offending paths were skipped")
	}
	foundClean := false
	for _, f := range snap.Files {
		if f.RelPath == "memory/clean.md" {
			foundClean = true
		}
		if strings.Contains(f.RelPath, "overlong.md") {
			t.Fatalf("overlong path leaked into muse snapshot: %s", f.RelPath)
		}
	}
	if !foundClean {
		t.Fatalf("expected valid memory/clean.md to survive: %+v", snap.Files)
	}
}
