package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFingerprintIgnoresClaudeProjectTranscriptsTracksMemory(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	knowledge := filepath.Join(root, "knowledge")
	if err := os.MkdirAll(knowledge, 0o750); err != nil {
		t.Fatalf("mkdir knowledge: %v", err)
	}
	projDir := filepath.Join(home, ".claude", "projects", "-home-u-Projects-app")
	memDir := filepath.Join(projDir, "memory")
	if err := os.MkdirAll(memDir, 0o750); err != nil {
		t.Fatalf("mkdir memDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(memDir, "MEMORY.md"), []byte("# Memory\n"), 0o600); err != nil {
		t.Fatalf("write MEMORY.md: %v", err)
	}

	srcs := Sources{Home: home, Knowledge: knowledge}
	fp0 := Fingerprint(srcs, nil)

	// Writing massive .jsonl transcripts outside memory/ must NOT perturb Fingerprint.
	if err := os.WriteFile(filepath.Join(projDir, "session-001.jsonl"), []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(projDir, "subagents"), 0o750); err != nil {
		t.Fatalf("mkdir subagents: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "subagents", "agent-1.jsonl"), []byte(`{"ok":true}`+"\n"), 0o600); err != nil {
		t.Fatalf("write subagent transcript: %v", err)
	}
	if fp1 := Fingerprint(srcs, nil); fp1 != fp0 {
		t.Fatalf("expected .claude/projects transcripts to be ignored by Fingerprint (fp0=%d, fp1=%d)", fp0, fp1)
	}

	// Editing a memory note inside memory/ MUST change Fingerprint.
	if err := os.WriteFile(filepath.Join(memDir, "MEMORY.md"), []byte("# Memory\nUpdated note.\n"), 0o600); err != nil {
		t.Fatalf("update MEMORY.md: %v", err)
	}
	fp2 := Fingerprint(srcs, nil)
	if fp2 == fp0 {
		t.Fatalf("expected editing ~/.claude/projects/<proj>/memory/MEMORY.md to change Fingerprint")
	}

	// Editing a file in Knowledge MUST change Fingerprint.
	if err := os.WriteFile(filepath.Join(knowledge, "AGENTS.md"), []byte("# Rules\n"), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	if fp3 := Fingerprint(srcs, nil); fp3 == fp2 {
		t.Fatalf("expected Knowledge edit to change Fingerprint")
	}
}

func TestRepoMetaFingerprintDetectsGitMetaChanges(t *testing.T) {
	root := t.TempDir()
	gitDir := filepath.Join(root, ".git")
	refsHeads := filepath.Join(gitDir, "refs", "heads")
	if err := os.MkdirAll(refsHeads, 0o750); err != nil {
		t.Fatalf("mkdir refs/heads: %v", err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatalf("write HEAD: %v", err)
	}
	if err := os.WriteFile(filepath.Join(refsHeads, "main"), []byte("0000000000000000000000000000000000000001\n"), 0o600); err != nil {
		t.Fatalf("write main ref: %v", err)
	}

	fp1 := RepoMetaFingerprint([]string{root})
	fp2 := RepoMetaFingerprint([]string{root})
	if fp1 != fp2 {
		t.Fatalf("expected stable RepoMetaFingerprint (%d != %d)", fp1, fp2)
	}

	// Updating refs/heads/main changes fingerprint immediately.
	if err := os.WriteFile(filepath.Join(refsHeads, "main"), []byte("0000000000000000000000000000000000000002\n"), 0o600); err != nil {
		t.Fatalf("update main ref: %v", err)
	}
	if fp3 := RepoMetaFingerprint([]string{root}); fp3 == fp1 {
		t.Fatalf("expected RepoMetaFingerprint to change when refs/heads/main changes")
	}
}
