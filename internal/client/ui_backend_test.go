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
