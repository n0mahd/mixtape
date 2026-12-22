package client

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
)

func TestMachineViewAndBuildProposalForKeyCoverAllOutsideKinds(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)

	// Prepare minimal knowledge store so outside scans have a baseline.
	knowledge := filepath.Join(paths.Sources, "knowledge")
	if err := os.MkdirAll(filepath.Join(knowledge, "memory"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(knowledge, "AGENTS.md"), []byte("# Global\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (Config{
		Hub:      "https://hub.example.test",
		ClientID: "c1",
		Token:    NewSecretString("tok"),
		Machine:  "box-1",
	}).Save(paths.Config); err != nil {
		t.Fatal(err)
	}
	var applied uint64 = 1
	if err := (State{LastApplied: &applied}).Save(paths.State); err != nil {
		t.Fatal(err)
	}

	// 1. Outside skill.
	skillDir := filepath.Join(home, ".claude", "skills", "local-helper")
	if err := os.MkdirAll(skillDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: local-helper\ndescription: Local helper\n---\nBody\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Outside instruction (~/.claude/CLAUDE.md).
	if err := os.WriteFile(filepath.Join(home, ".claude", "CLAUDE.md"), []byte("# My local Claude rules\nAlways check tests.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Outside memory note (~/.claude/projects/-tmp-stray/memory/notes.md).
	memDir := filepath.Join(home, ".claude", "projects", "-tmp-stray", "memory")
	if err := os.MkdirAll(memDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memDir, "notes.md"), []byte("# Stray Note\nRemember this.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. Outside hook + MCP server in ~/.claude/settings.json and ~/.claude.json.
	settingsJSON := `{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [{"type": "command", "command": "echo checking-command"}]
      }
    ]
  }
}`
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(settingsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeJSON := `{"mcpServers":{"local-docs":{"command":"npx","args":["-y","docs-mcp"]}}}`
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(claudeJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// 5. Outside subagent (~/.claude/agents/reviewer.md).
	agentsDir := filepath.Join(home, ".claude", "agents")
	if err := os.MkdirAll(agentsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "reviewer.md"), []byte("---\nname: reviewer\ndescription: Code reviewer\n---\nReview carefully.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	backend := NewLocalUIBackend(paths, nil)
	mv := backend.MachineView(context.Background())

	byKind := make(map[string]string)
	for _, row := range mv.Found {
		byKind[row.Kind] = row.Key
	}
	for _, wantKind := range []string{"Skill", "Subagent", "Hook", "Instruction", "Memory", "MCP server"} {
		if _, ok := byKind[wantKind]; !ok {
			t.Fatalf("MachineView.Found missing kind %q; got rows=%+v", wantKind, mv.Found)
		}
	}

	// Verify BuildProposalForKey builds valid proposals for Skill, Subagent, Hook, Instruction, and Memory.
	proposalChecks := []struct {
		foundKind string
		wantKind  catalog.ProposalKind
	}{
		{"Skill", catalog.ProposalSkill},
		{"Subagent", catalog.ProposalSubagent},
		{"Hook", catalog.ProposalHook},
		{"Instruction", catalog.ProposalInstruction},
		{"Memory", catalog.ProposalNote},
	}
	for _, tc := range proposalChecks {
		key := byKind[tc.foundKind]
		prop, err := BuildProposalForKey(paths, key)
		if err != nil {
			t.Fatalf("BuildProposalForKey(%s, %q): %v", tc.foundKind, key, err)
		}
		if prop.Kind != tc.wantKind {
			t.Fatalf("BuildProposalForKey(%s): kind=%q want=%q", tc.foundKind, prop.Kind, tc.wantKind)
		}
	}

	// MCP server gives explicit hub-import guidance rather than "no outside item".
	if _, err := BuildProposalForKey(paths, byKind["MCP server"]); err == nil || !strings.Contains(err.Error(), "hub's MCP page") {
		t.Fatalf("expected hub MCP import guidance error, got %v", err)
	}
}

func TestBuildProposalForKeySkillAndMemoryGuards(t *testing.T) {
	base := t.TempDir()
	// Use a sibling directory whose name shares the exact $HOME prefix ("user" vs "user2")
	// to verify path-separator boundary enforcement.
	home := filepath.Join(base, "user")
	siblingOutside := filepath.Join(base, "user2")
	if err := os.MkdirAll(home, 0o750); err != nil {
		t.Fatal(err)
	}
	paths := NewPaths(home)

	knowledge := filepath.Join(paths.Sources, "knowledge")
	if err := os.MkdirAll(filepath.Join(knowledge, "memory"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(knowledge, "AGENTS.md"), []byte("# Global\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Mark one skill and one individual memory note as kept in mixtape/placements.toml.
	if err := os.MkdirAll(filepath.Join(knowledge, "mixtape"), 0o750); err != nil {
		t.Fatal(err)
	}
	placements := `
[keep]
items = [
  "skill:~/.claude/skills/kept-skill",
  "memory:~/.claude/projects/-tmp-stray/memory/kept-note.md",
]
`
	if err := os.WriteFile(filepath.Join(knowledge, catalog.PlacementsFile), []byte(placements), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (Config{
		Hub:      "https://hub.example.test",
		ClientID: "c1",
		Token:    NewSecretString("tok"),
		Machine:  "box-1",
	}).Save(paths.Config); err != nil {
		t.Fatal(err)
	}
	var applied uint64 = 1
	if err := (State{LastApplied: &applied}).Save(paths.State); err != nil {
		t.Fatal(err)
	}

	writeSkill := func(dir, name string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		md := "---\nname: " + name + "\ndescription: Test skill\n---\nBody\n"
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(md), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	skillsRoot := filepath.Join(home, ".claude", "skills")
	if err := os.MkdirAll(skillsRoot, 0o750); err != nil {
		t.Fatal(err)
	}

	// 1. Symlinked skill targeting outside $HOME (sibling with shared prefix /user2).
	outsideTarget := filepath.Join(siblingOutside, "escape-skill")
	writeSkill(outsideTarget, "escape-skill")
	if err := os.Symlink(outsideTarget, filepath.Join(skillsRoot, "escape-skill")); err != nil {
		t.Fatal(err)
	}

	// 2. Kept skill.
	writeSkill(filepath.Join(skillsRoot, "kept-skill"), "kept-skill")

	// 3. Tool-owned skill (symlink into $HOME/node_modules/... so it's inside $HOME but tool-owned).
	toolTarget := filepath.Join(home, "node_modules", "some-pkg", "tool-skill")
	writeSkill(toolTarget, "tool-skill")
	if err := os.Symlink(toolTarget, filepath.Join(skillsRoot, "tool-skill")); err != nil {
		t.Fatal(err)
	}

	// 4. Regular skill folder containing an internal symlink.
	internalSymDir := filepath.Join(skillsRoot, "internal-sym")
	writeSkill(internalSymDir, "internal-sym")
	if err := os.Symlink(filepath.Join(internalSymDir, "SKILL.md"), filepath.Join(internalSymDir, "link.md")); err != nil {
		t.Fatal(err)
	}

	// 5. Legitimate symlinked skill strictly inside $HOME.
	inHomeTarget := filepath.Join(home, "my-skills", "good-link")
	writeSkill(inHomeTarget, "good-link")
	if err := os.Symlink(inHomeTarget, filepath.Join(skillsRoot, "good-link")); err != nil {
		t.Fatal(err)
	}

	// 6. Per-file kept memory note alongside an unkept note in the same directory.
	memDir := filepath.Join(home, ".claude", "projects", "-tmp-stray", "memory")
	if err := os.MkdirAll(memDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memDir, "kept-note.md"), []byte("# Kept\nLeave outside.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memDir, "open-note.md"), []byte("# Open\nBring in.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	refused := []struct {
		name    string
		key     string
		wantSub string
	}{
		{
			name:    "symlink outside home with shared prefix",
			key:     catalog.KeepKey(catalog.KeepSkill, "~/.claude/skills/escape-skill"),
			wantSub: "home folder",
		},
		{
			name:    "kept skill",
			key:     catalog.KeepKey(catalog.KeepSkill, "~/.claude/skills/kept-skill"),
			wantSub: "left outside",
		},
		{
			name:    "tool-owned skill",
			key:     catalog.KeepKey(catalog.KeepSkill, "~/.claude/skills/tool-skill"),
			wantSub: "owned by",
		},
		{
			name:    "skill with internal symlink",
			key:     catalog.KeepKey(catalog.KeepSkill, "~/.claude/skills/internal-sym"),
			wantSub: "symlink",
		},
		{
			name:    "per-file kept memory note",
			key:     catalog.KeepKey(catalog.KeepMemory, "~/.claude/projects/-tmp-stray/memory/kept-note.md"),
			wantSub: "no outside item",
		},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildProposalForKey(paths, tc.key); err == nil {
				t.Fatalf("expected error for %s (%s), got nil", tc.name, tc.key)
			} else if !strings.Contains(strings.ToLower(err.Error()), tc.wantSub) {
				t.Fatalf("error for %s = %q, want substring %q", tc.name, err.Error(), tc.wantSub)
			}
		})
	}

	// Legitimate in-home symlinked skill and unkept memory note still succeed.
	if prop, err := BuildProposalForKey(paths, catalog.KeepKey(catalog.KeepSkill, "~/.claude/skills/good-link")); err != nil {
		t.Fatalf("expected in-home symlinked skill to succeed, got %v", err)
	} else if prop.Kind != catalog.ProposalSkill || prop.Name != "good-link" {
		t.Fatalf("unexpected skill proposal: %+v", prop)
	}
	if prop, err := BuildProposalForKey(paths, catalog.KeepKey(catalog.KeepMemory, "~/.claude/projects/-tmp-stray/memory/open-note.md")); err != nil {
		t.Fatalf("expected unkept memory note to succeed, got %v", err)
	} else if prop.Kind != catalog.ProposalNote {
		t.Fatalf("unexpected memory proposal: %+v", prop)
	}
}
