package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
)

func TestSyncProjectInstructionBridgesPreservesUserClaudeMDAndAllInvariants(t *testing.T) {
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "proj")
	initTestRepo(t, repo)

	mustWriteTestFile(t, filepath.Join(repo, "AGENTS.md"), "# Project Rules\n")
	mustGit(t, repo, "add", "AGENTS.md")
	mustGit(t, repo, "commit", "-q", "-m", "add AGENTS.md")

	// 1. User-owned CLAUDE.md (without BridgeMarker) MUST NEVER be clobbered!
	userClaude := "# My Handcrafted Claude Instructions\nDo not overwrite me.\n"
	mustWriteTestFile(t, filepath.Join(repo, "CLAUDE.md"), userClaude)

	res, err := SyncProjectInstructionBridges(repo, []BridgeSpec{
		{Name: "CLAUDE.md", Target: "AGENTS.md", Kind: catalog.BridgeClaudeImport{}},
		{Name: "GEMINI.md", Target: "AGENTS.md", Kind: catalog.BridgeSymlink{}},
	})
	if err != nil {
		t.Fatalf("SyncProjectInstructionBridges: %v", err)
	}
	if len(res.Skipped) != 1 || res.Skipped[0] != "CLAUDE.md" {
		t.Fatalf("expected CLAUDE.md skipped, got %+v", res)
	}
	if len(res.Created) != 1 || res.Created[0] != "GEMINI.md" {
		t.Fatalf("expected GEMINI.md created, got %+v", res)
	}
	gotClaude, err := os.ReadFile(filepath.Join(repo, "CLAUDE.md")) // #nosec G304 -- test path inside TempDir
	if err != nil || string(gotClaude) != userClaude {
		t.Fatalf("user CLAUDE.md was modified! got %q", string(gotClaude))
	}
	if target, ok := IsKnownBridgeSymlink(filepath.Join(repo, "GEMINI.md")); !ok || target != "AGENTS.md" {
		t.Fatalf("GEMINI.md symlink not created properly: (%q, %v)", target, ok)
	}

	// 2. Remove user CLAUDE.md, sync again -> creates marked bridge & records in .git/info/exclude.
	if rmErr := os.Remove(filepath.Join(repo, "CLAUDE.md")); rmErr != nil {
		t.Fatal(rmErr)
	}
	res, err = SyncProjectInstructionBridges(repo, []BridgeSpec{
		{Name: "CLAUDE.md", Target: "AGENTS.md", Kind: catalog.BridgeClaudeImport{}},
		{Name: "GEMINI.md", Target: "AGENTS.md", Kind: catalog.BridgeSymlink{}},
	})
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	gotBridge, err := os.ReadFile(filepath.Join(repo, "CLAUDE.md")) // #nosec G304 -- test path inside TempDir
	if err != nil {
		t.Fatal(err)
	}
	if tgt, ok := IsMixtapeInstructionBridgeContent(string(gotBridge)); !ok || tgt != "AGENTS.md" {
		t.Fatalf("CLAUDE.md is not a valid Mixtape bridge: %q", string(gotBridge))
	}
	managed, err := ReadManagedBridgeNames(repo)
	if err != nil || len(managed) != 2 {
		t.Fatalf("ReadManagedBridgeNames = (%v, %v)", managed, err)
	}

	// 3. If user edits CLAUDE.md (removing marker) and we drop it from desired,
	// Mixtape MUST NOT delete the user's file!
	mustWriteTestFile(t, filepath.Join(repo, "CLAUDE.md"), "# User took ownership\n")
	res, err = SyncProjectInstructionBridges(repo, nil)
	if err != nil {
		t.Fatalf("cleanup sync: %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(repo, "GEMINI.md")); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale GEMINI.md bridge to be removed")
	}
	gotOwned, err := os.ReadFile(filepath.Join(repo, "CLAUDE.md")) // #nosec G304 -- test path inside TempDir
	if err != nil || string(gotOwned) != "# User took ownership\n" {
		t.Fatalf("user-owned CLAUDE.md was deleted or modified: (%q, %v)", string(gotOwned), err)
	}
	if len(res.Removed) != 1 || res.Removed[0] != "GEMINI.md" {
		t.Fatalf("expected only GEMINI.md removed, got %+v", res.Removed)
	}

	// 4. Tracked file must NEVER be touched by bridges.
	if tr := IsPathTracked(repo, "AGENTS.md"); tr != TrackedYes {
		t.Fatalf("expected AGENTS.md TrackedYes, got %v", tr)
	}
	if tr := IsPathTracked(repo, "UNTRACKED.md"); tr != TrackedNo {
		t.Fatalf("expected UNTRACKED.md TrackedNo, got %v", tr)
	}
}

func TestOutsideSkillsHooksSubagentsAndT3Antigravity(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	knowledge := filepath.Join(home, "Knowledge")
	if err := os.MkdirAll(knowledge, 0o750); err != nil {
		t.Fatal(err)
	}
	mustWriteTestFile(t, filepath.Join(knowledge, "AGENTS.md"), "# Global\n")

	// Outside skill in ~/.claude/skills/custom.
	mustWriteTestFile(t, filepath.Join(home, ".claude", "skills", "custom", "SKILL.md"),
		"---\ndescription: Custom outside skill\n---\n\nDo stuff.\n")

	// Symlinked ~/.codex/skills ancestor test for ReadSkillTreeSafe.
	realSkills := filepath.Join(home, "real-skills", "demo")
	mustWriteTestFile(t, filepath.Join(realSkills, "SKILL.md"), "---\ndescription: Demo\n---\n")
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "real-skills"), filepath.Join(home, ".codex", "skills")); err != nil {
		t.Fatal(err)
	}

	// Outside Claude hook.
	mustWriteTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {"type": "command", "command": "echo guard", "timeout": 10}
        ]
      }
    ]
  }
}`)

	// Isolated T3 Antigravity profile with AGENTS.md.
	t3Cfg := filepath.Join(home, filepath.FromSlash(T3AntigravityProvidersRel), "abc123def456", "config")
	mustWriteTestFile(t, filepath.Join(t3Cfg, "AGENTS.md"), "# Isolated T3 Antigravity Rules\n")

	srcs := Sources{Home: home, Knowledge: knowledge}
	dirs := T3AntigravityConfigDirs(home)
	if len(dirs) != 1 || dirs[0] != t3Cfg {
		t.Fatalf("T3AntigravityConfigDirs = %v, want [%s]", dirs, t3Cfg)
	}

	out := ScanOutside(srcs, nil, catalog.Keep{})
	var foundCustom, foundDemo *OutsideSkill
	for i := range out.Skills {
		switch out.Skills[i].Name {
		case "custom":
			foundCustom = &out.Skills[i]
		case "demo":
			foundDemo = &out.Skills[i]
		}
	}
	if foundCustom == nil {
		t.Fatalf("expected outside skill 'custom' in %+v", out.Skills)
	}
	if foundDemo == nil {
		t.Fatalf("expected outside skill 'demo' in %+v", out.Skills)
	}
	// ReadSkillTreeSafe must reject OwnFolder behind symlinked ~/.codex/skills.
	if _, err := ReadSkillTreeSafe(home, *foundDemo, false); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected ReadSkillTreeSafe symlink error, got %v", err)
	}

	// Outside hook discovered & generates valid manifest + script.
	if len(out.Hooks) != 1 {
		t.Fatalf("expected 1 outside hook, got %+v", out.Hooks)
	}
	manifestText, err := HookManifestForOutside(out.Hooks[0], "box")
	if err != nil {
		t.Fatalf("HookManifestForOutside: %v", err)
	}
	m, err := ParseHookManifest(manifestText)
	if err != nil || m.Event != catalog.HookPreToolUse {
		t.Fatalf("ParseHookManifest = (%+v, %v)", m, err)
	}
	if !strings.HasPrefix(HookScriptForOutside(out.Hooks[0]), "#!/bin/sh\n") {
		t.Fatalf("unexpected hook script: %s", HookScriptForOutside(out.Hooks[0]))
	}

	// Isolated T3 Antigravity instruction discovered.
	foundT3Instr := false
	for _, instr := range out.Instructions {
		if instr.Path == filepath.Join(t3Cfg, "AGENTS.md") {
			foundT3Instr = true
		}
	}
	if !foundT3Instr {
		t.Fatalf("expected isolated T3 Antigravity AGENTS.md in %+v", out.Instructions)
	}

	// NotesIndex idempotency.
	first := NotesIndex(nil, "shop", "box", []string{"a.md"})
	again := NotesIndex(&first, "shop", "other", []string{"a.md", "b.md"})
	if strings.Count(again, "](a.md)") != 1 || !strings.Contains(again, "- [b.md](b.md) · from other\n") {
		t.Fatalf("NotesIndex unexpected output:\n%s", again)
	}

	// Project Claude skill link/unlink.
	proj := filepath.Join(home, "Projects", "demo")
	initTestRepo(t, proj)
	mustWriteTestFile(t, filepath.Join(proj, ".agents", "skills", "deploy", "SKILL.md"), "---\ndescription: d\n---\n")
	mustGit(t, proj, "add", ".agents/skills/deploy/SKILL.md")
	mustGit(t, proj, "commit", "-q", "-m", "add skill")

	slug, err := kernel.NewSlug("deploy")
	if err != nil {
		t.Fatal(err)
	}
	created, err := LinkProjectSkillForClaude(proj, slug)
	if err != nil || !created {
		t.Fatalf("LinkProjectSkillForClaude = (%v, %v)", created, err)
	}
	if st := ProjectClaudeLinkState(proj, slug); st != ClaudeLinkLinked {
		t.Fatalf("expected ClaudeLinkLinked, got %v", st)
	}
	removed, err := UnlinkProjectSkillForClaude(proj, slug)
	if err != nil || !removed {
		t.Fatalf("UnlinkProjectSkillForClaude = (%v, %v)", removed, err)
	}
	if st := ProjectClaudeLinkState(proj, slug); st != ClaudeLinkMissing {
		t.Fatalf("expected ClaudeLinkMissing, got %v", st)
	}
}

func TestOutsideAntigravityPreInvocationHook(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	knowledge := filepath.Join(home, "Knowledge")
	if err := os.MkdirAll(knowledge, 0o750); err != nil {
		t.Fatal(err)
	}

	// Hand-edited PreInvocation hook alongside a Mixtape-managed hook in ~/.gemini/config/hooks.json.
	agHooksPath := filepath.Join(home, ".gemini", "config", "hooks.json")
	mustWriteTestFile(t, agHooksPath, `{
  "turn-reminder": {
    "PreInvocation": [
      {
        "type": "command",
        "command": "python3 ~/.gemini/hooks/remind.py",
        "timeout": 5
      }
    ]
  },
  "mixtape:managed-prompt": {
    "PreInvocation": [
      {
        "type": "command",
        "command": "/opt/mixtape/store/hooks/managed-prompt/run.sh",
        "timeout": 5
      }
    ]
  }
}`)

	// Isolated T3 Antigravity profile with its own hand-edited pre_invocation hook.
	t3Cfg := filepath.Join(home, filepath.FromSlash(T3AntigravityProvidersRel), strings.Repeat("a", 64), "config")
	mustWriteTestFile(t, filepath.Join(t3Cfg, "hooks.json"), `{
  "pre_invocation": [
    {
      "type": "command",
      "command": "bash ~/.gemini/hooks/t3-remind.sh"
    }
  ]
}`)

	srcs := Sources{Home: home, Knowledge: knowledge}
	hooks := ScanOutsideHooks(srcs, catalog.Keep{}, "")
	if len(hooks) != 2 {
		t.Fatalf("expected 2 outside Antigravity hooks (excluding mixtape:*), got %d: %+v", len(hooks), hooks)
	}
	for _, h := range hooks {
		if h.Kind != kernel.HarnessAntigravity {
			t.Fatalf("expected Antigravity kind, got %v", h.Kind)
		}
		if h.MixtapeEvent == nil || *h.MixtapeEvent != catalog.HookUserPrompt {
			t.Fatalf("expected MixtapeEvent=user-prompt for %+v, got %v", h, h.MixtapeEvent)
		}
		if hard := h.HardBlocked(); hard != "" {
			t.Fatalf("expected PreInvocation hook not hard-blocked, got %q", hard)
		}
	}
}
