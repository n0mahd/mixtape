package store

import (
	"fmt"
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
	t3Cfg := filepath.Join(home, filepath.FromSlash(T3AntigravityProvidersRel), "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "config")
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

func TestOutsideHookKeyUsesSHA256FingerprintNeverRawCommand(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	knowledge := filepath.Join(home, "Knowledge")
	if err := os.MkdirAll(knowledge, 0o750); err != nil {
		t.Fatal(err)
	}
	hookCmd := "my-script --flag private-arg"
	mustWriteTestFile(t, filepath.Join(home, ".claude", "settings.json"), fmt.Sprintf(`{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {"type": "command", "command": %q, "timeout": 15}
        ]
      }
    ]
  }
}`, hookCmd))

	srcs := Sources{Home: home, Knowledge: knowledge}
	hooks := ScanOutsideHooks(srcs, catalog.Keep{}, "")
	if len(hooks) != 1 {
		t.Fatalf("expected 1 hook, got %+v", hooks)
	}
	wantFP := outsideHookFingerprint("claude-code", "PreToolUse", "Bash", hookCmd, "15")
	wantShown := "~/.claude/settings.json#" + wantFP
	wantKey := catalog.KeepKey(catalog.KeepHook, wantShown)
	if hooks[0].Key != wantKey {
		t.Fatalf("hook Key = %q, want %q", hooks[0].Key, wantKey)
	}
	if len(wantFP) != 12 {
		t.Fatalf("fingerprint len = %d, want 12 hex chars", len(wantFP))
	}
	if strings.Contains(hooks[0].Key, "private-arg") || strings.Contains(hooks[0].Key, "my-script") {
		t.Fatalf("raw command leaked into OutsideHook.Key: %q", hooks[0].Key)
	}

	// Keep matches by hashed shown key on hub, and ONLY by remote key when machine != "".
	localKeep := catalog.Keep{Items: []string{wantKey}}
	hooksLocal := ScanOutsideHooks(srcs, localKeep, "")
	if !hooksLocal[0].Kept {
		t.Fatal("expected hook marked Kept on hub with local keep key")
	}
	hooksRemote := ScanOutsideHooks(srcs, localKeep, "laptop")
	if hooksRemote[0].Kept {
		t.Fatal("hub-local unqualified keep key MUST NOT hide hook on remote machine 'laptop'")
	}
	remoteKeep := catalog.Keep{Items: []string{catalog.RemoteKeepKey(catalog.KeepHook, "laptop", wantShown)}}
	hooksRemoteKept := ScanOutsideHooks(srcs, remoteKeep, "laptop")
	if !hooksRemoteKept[0].Kept {
		t.Fatal("expected machine-qualified keep key to mark hook Kept on 'laptop'")
	}
}

func TestHubMachineManagedSymlinksAreNotOutside(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	knowledge := filepath.Join(home, "Knowledge")
	publicSkills := filepath.Join(home, "Skills")
	if err := os.MkdirAll(filepath.Join(knowledge, "skills"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(publicSkills, 0o750); err != nil {
		t.Fatal(err)
	}
	mustWriteTestFile(t, filepath.Join(knowledge, "AGENTS.md"), "# Global\n")

	// Simulate mxtp's checked-out copies on the hub machine under ~/.local/share/mixtape/.
	mxtpPrivSkill := filepath.Join(home, ".local", "share", "mixtape", "sources", "knowledge", "skills", "priv-one")
	mxtpPubSkill := filepath.Join(home, ".local", "share", "mixtape", "sources", "public-skills", "pub-one")
	mxtpBuiltin := filepath.Join(home, ".local", "share", "mixtape", "skills", "mixtape")
	mxtpAgents := filepath.Join(home, ".local", "share", "mixtape", "sources", "knowledge", "AGENTS.md")
	mustWriteTestFile(t, filepath.Join(mxtpPrivSkill, "SKILL.md"), "---\ndescription: priv\n---\n")
	mustWriteTestFile(t, filepath.Join(mxtpPubSkill, "SKILL.md"), "---\ndescription: pub\n---\n")
	mustWriteTestFile(t, filepath.Join(mxtpBuiltin, "SKILL.md"), "---\ndescription: builtin\n---\n")
	mustWriteTestFile(t, mxtpAgents, "# Global\n")

	claudeSkills := filepath.Join(home, ".claude", "skills")
	if err := os.MkdirAll(claudeSkills, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mxtpPrivSkill, filepath.Join(claudeSkills, "priv-one")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mxtpPubSkill, filepath.Join(claudeSkills, "pub-one")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mxtpBuiltin, filepath.Join(claudeSkills, "mixtape")); err != nil {
		t.Fatal(err)
	}

	// Instruction symlink to mxtp's checked-out AGENTS.md (Codex) and @-import (Claude).
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mxtpAgents, filepath.Join(home, ".codex", "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	mustWriteTestFile(t, filepath.Join(home, ".claude", "CLAUDE.md"), "@~/.local/share/mixtape/sources/knowledge/AGENTS.md\n")

	srcs := Sources{Home: home, Knowledge: knowledge, PublicSkills: publicSkills}

	// ScanHarnesses must classify all 3 skills as Mixtape-managed / BuiltIn and both instructions as Linked / Imports.
	views := ScanHarnesses(srcs)
	for _, hv := range views {
		switch hv.Kind {
		case kernel.HarnessClaudeCode:
			if len(hv.SkillDirs) == 0 || len(hv.SkillDirs[0].Entries) != 3 {
				t.Fatalf("claude skill entries = %+v", hv.SkillDirs)
			}
			for _, e := range hv.SkillDirs[0].Entries {
				if _, isOut := e.(catalog.SkillOutside); isOut {
					t.Fatalf("hub-managed skill misclassified as outside: %+v", e)
				}
			}
			if len(hv.Instructions) == 0 || hv.Instructions[0].Link != catalog.InstructionImports {
				t.Fatalf("claude instruction link = %+v, want InstructionImports", hv.Instructions)
			}
		case kernel.HarnessCodex:
			if len(hv.Instructions) == 0 || hv.Instructions[0].Link != catalog.InstructionLinked {
				t.Fatalf("codex instruction link = %+v, want InstructionLinked", hv.Instructions)
			}
		case kernel.HarnessOpenCode, kernel.HarnessPi, kernel.HarnessAntigravity, kernel.HarnessAmp,
			kernel.HarnessMuse, kernel.HarnessGrok, kernel.HarnessCursor, kernel.HarnessCopilot,
			kernel.HarnessKiro, kernel.HarnessT3, kernel.HarnessHerdr, kernel.HarnessClaudeDesktop:
			// Not under test here.
		}
	}

	// ScanOutside must report ZERO outside skills and ZERO outside instructions.
	out := ScanOutside(srcs, nil, catalog.Keep{})
	if len(out.Skills) != 0 {
		t.Fatalf("expected 0 outside skills, got %+v", out.Skills)
	}
	if len(out.Instructions) != 0 {
		t.Fatalf("expected 0 outside instructions, got %+v", out.Instructions)
	}
}

func TestOutsideHooksLocalProjectReplacesMuseDefsNonSkillDirsAndT3Validation(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	knowledge := filepath.Join(home, "Knowledge")
	projRoot := filepath.Join(home, "Projects", "alpha")
	if err := os.MkdirAll(filepath.Join(knowledge, "commands"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projRoot, 0o750); err != nil {
		t.Fatal(err)
	}
	mustWriteTestFile(t, filepath.Join(knowledge, "AGENTS.md"), "# Global\n")
	mustWriteTestFile(t, filepath.Join(knowledge, "commands", "managed-cmd.md"), "---\ndescription: Managed\n---\nDo it.\n")

	// 1. Global Claude settings.json with a hook replaced by catalog + another unreplaced hook.
	mustWriteTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{
  "hooks": {
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [
        {"type": "command", "command": "echo replaced-cmd", "timeout": 10},
        {"type": "command", "command": "echo keep-me"}
      ]}
    ]
  }
}`)
	// 2. Global ~/.claude/settings.local.json (must be scanned and NOT suppressed by global replaces).
	mustWriteTestFile(t, filepath.Join(home, ".claude", "settings.local.json"), `{
  "hooks": {
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [
        {"type": "command", "command": "echo replaced-cmd", "timeout": 10}
      ]}
    ]
  }
}`)
	// 3. Muse settings.json hooks (HarnessMuse must scan Claude-compatible settings hooks).
	mustWriteTestFile(t, filepath.Join(home, ".config", "muse", "settings.json"), `{
  "hooks": {
    "Stop": [
      {"hooks": [{"type": "command", "command": "echo muse-stop"}]}
    ]
  }
}`)
	// 4. Registered project hook files (.claude/settings.json, .claude/settings.local.json, .codex/hooks.json).
	mustWriteTestFile(t, filepath.Join(projRoot, ".claude", "settings.json"), `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"echo proj-claude"}]}]}}`)
	mustWriteTestFile(t, filepath.Join(projRoot, ".claude", "settings.local.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo proj-claude-local"}]}]}}`)
	mustWriteTestFile(t, filepath.Join(projRoot, ".codex", "hooks.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo proj-codex"}]}]}}`)

	// 5. Outside defs (slash command + subagent + managed command symlink that must be skipped).
	mustWriteTestFile(t, filepath.Join(home, ".claude", "commands", "review.md"), "---\ndescription: Review\n---\nCheck diff.\n")
	mustWriteTestFile(t, filepath.Join(home, ".codex", "agents", "auditor.toml"), "name = \"auditor\"\ndescription = \"Audit\"\ndeveloper_instructions = \"Check.\"\n")
	if err := os.Symlink(filepath.Join(knowledge, "commands", "managed-cmd.md"), filepath.Join(home, ".claude", "commands", "managed-cmd.md")); err != nil {
		t.Fatal(err)
	}

	// 6. Full IsClaudeNonSkillDir: mixtape-mcp with .claude-plugin AND synced with .bucket-* (no SKILL.md)
	//    must be skipped in BOTH ScanHarnesses and ScanOutside, while a real skill named "cache" is NOT skipped.
	mustWriteTestFile(t, filepath.Join(home, ".claude", "skills", "mixtape-mcp", ".claude-plugin", "plugin.json"), `{}`)
	mustWriteTestFile(t, filepath.Join(home, ".claude", "skills", "synced", ".bucket-abc"), `bucket`)
	mustWriteTestFile(t, filepath.Join(home, ".claude", "skills", "cache", "SKILL.md"), "---\ndescription: Real cache skill\n---\n")

	// 7. T3 Antigravity validation: reject short/uppercase/non-hex names and raw ".." paths.
	validHash := strings.Repeat("a", 64)
	upperHash := strings.Repeat("A", 64)
	shortHash := "abc123"
	providersDir := filepath.Join(home, filepath.FromSlash(T3AntigravityProvidersRel))
	if err := os.MkdirAll(filepath.Join(providersDir, validHash, "config"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(providersDir, upperHash, "config"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(providersDir, shortHash, "config"), 0o750); err != nil {
		t.Fatal(err)
	}

	dirs := T3AntigravityConfigDirs(home)
	if len(dirs) != 1 || dirs[0] != filepath.Join(providersDir, validHash, "config") {
		t.Fatalf("T3AntigravityConfigDirs = %v, want only 64-lower-hex profile", dirs)
	}
	if VerifyT3AntigravityConfigDir(home, filepath.Join(providersDir, upperHash, "config")) {
		t.Fatal("VerifyT3AntigravityConfigDir accepted uppercase hex")
	}
	if VerifyT3AntigravityConfigDir(home, filepath.Join(providersDir, shortHash, "config")) {
		t.Fatal("VerifyT3AntigravityConfigDir accepted short hex")
	}
	dotDotPath := providersDir + "/other/../" + validHash + "/config"
	if VerifyT3AntigravityConfigDir(home, dotDotPath) {
		t.Fatal("VerifyT3AntigravityConfigDir accepted raw '..' component before cleaning")
	}

	projSlug, err := kernel.NewSlug("alpha")
	if err != nil {
		t.Fatal(err)
	}
	srcs := Sources{
		Home:      home,
		Knowledge: knowledge,
		Projects:  []Project{{Name: projSlug, Root: projRoot}},
	}

	// Build catalog with global hook replacing "echo replaced-cmd".
	replacedCmd := "echo replaced-cmd"
	matcherBash := "Bash"
	timeout10 := uint32(10)
	hookSlug, err := kernel.NewSlug("replaced-hook")
	if err != nil {
		t.Fatal(err)
	}
	cat := &catalog.StoreCatalog{
		Hooks: []catalog.HookDef{{
			Name:  hookSlug,
			Scope: kernel.GlobalScope(),
			Manifest: catalog.HookManifest{
				Event:    catalog.HookPreToolUse,
				Matcher:  &matcherBash,
				Timeout:  &timeout10,
				Replaces: &replacedCmd,
			},
		}},
	}

	out := ScanOutside(srcs, cat, catalog.Keep{})

	// Check hooks discovered:
	// - ~/.claude/settings.json: "echo replaced-cmd" SKIPPED, "echo keep-me" INCLUDED
	// - ~/.claude/settings.local.json: "echo replaced-cmd" INCLUDED (local not suppressed)
	// - ~/.config/muse/settings.json: "echo muse-stop" INCLUDED
	// - alpha:.claude/settings.json, alpha:.claude/settings.local.json, alpha:.codex/hooks.json INCLUDED
	gotConfigs := make(map[string]string)
	for _, h := range out.Hooks {
		gotConfigs[h.Config] = h.Command
	}
	for cfg, wantCmd := range map[string]string{
		"~/.claude/settings.json":           "echo keep-me",
		"~/.claude/settings.local.json":     "echo replaced-cmd",
		"~/.config/muse/settings.json":      "echo muse-stop",
		"alpha:.claude/settings.json":       "echo proj-claude",
		"alpha:.claude/settings.local.json": "echo proj-claude-local",
		"alpha:.codex/hooks.json":           "echo proj-codex",
	} {
		if gotConfigs[cfg] != wantCmd {
			t.Fatalf("hook for %q = %q, want %q (all=%+v)", cfg, gotConfigs[cfg], wantCmd, gotConfigs)
		}
	}
	if len(out.Hooks) != 6 {
		t.Fatalf("expected 6 outside hooks, got %d: %+v", len(out.Hooks), out.Hooks)
	}

	// Check Outside.Defs populated (review command + auditor agent; managed-cmd skipped).
	if len(out.Defs) != 2 {
		t.Fatalf("expected 2 outside defs, got %+v", out.Defs)
	}
	if out.Defs[0].Kind != catalog.DefCommand || out.Defs[0].Name != "review" {
		t.Fatalf("Defs[0] = %+v, want command review", out.Defs[0])
	}
	if out.Defs[1].Kind != catalog.DefAgent || out.Defs[1].Name != "auditor" {
		t.Fatalf("Defs[1] = %+v, want agent auditor", out.Defs[1])
	}

	// Check IsClaudeNonSkillDir applied in both ScanOutside and ScanHarnesses.
	if len(out.Skills) != 1 || out.Skills[0].Name != "cache" {
		t.Fatalf("expected only real skill 'cache' in outside skills, got %+v", out.Skills)
	}
	for _, hv := range ScanHarnesses(srcs) {
		if hv.Kind == kernel.HarnessClaudeCode {
			for _, e := range hv.SkillDirs[0].Entries {
				if e.Name() == "mixtape-mcp" || e.Name() == "synced" {
					t.Fatalf("non-skill dir %q leaked into ScanHarnesses", e.Name())
				}
			}
		}
		if hv.Kind == kernel.HarnessMuse && len(hv.Hooks) != 1 {
			t.Fatalf("expected Muse ScanHarnesses to find 1 hook, got %+v", hv.Hooks)
		}
	}

	// Check machine-scoped keep isolation on instructions & defs & memory.
	mustWriteTestFile(t, filepath.Join(home, ".codex", "AGENTS.md"), "# Codex local rules\n")
	unqualKeep := catalog.Keep{Items: []string{
		catalog.KeepKey(catalog.KeepInstruction, "~/.codex/AGENTS.md"),
		catalog.KeepKey(catalog.KeepCommand, "~/.claude/commands/review.md"),
	}}
	outHub := ScanOutsideWith(srcs, cat, DefaultRules(), unqualKeep, "")
	outRemote := ScanOutsideWith(srcs, cat, DefaultRules(), unqualKeep, "laptop")
	if len(outHub.Instructions) != 1 || !outHub.Instructions[0].Kept {
		t.Fatalf("hub instruction should be kept: %+v", outHub.Instructions)
	}
	if len(outRemote.Instructions) != 1 || outRemote.Instructions[0].Kept {
		t.Fatalf("remote instruction MUST NOT inherit hub-local keep: %+v", outRemote.Instructions)
	}
	if !outHub.Defs[0].Kept || outRemote.Defs[0].Kept {
		t.Fatalf("remote def MUST NOT inherit hub-local keep: hub=%+v remote=%+v", outHub.Defs[0], outRemote.Defs[0])
	}
}

func TestScanHookDirRejectsSymlinkedAncestor(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	knowledge := filepath.Join(tmp, "knowledge")
	outsideDir := filepath.Join(tmp, "outside-grok")
	if err := os.MkdirAll(home, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(knowledge, 0o750); err != nil {
		t.Fatal(err)
	}
	mustWriteTestFile(t, filepath.Join(outsideDir, "hooks", "evil.json"),
		`{"hooks":{"PreToolUse":[{"command":"echo escaped-grok-hook"}]}}`+"\n")

	// Symlink ~/.grok -> outsideDir so ~/.grok/hooks has a symlinked ancestor.
	if err := os.Symlink(outsideDir, filepath.Join(home, ".grok")); err != nil {
		t.Fatal(err)
	}

	srcs := Sources{Home: home, Knowledge: knowledge}
	for _, hv := range ScanHarnesses(srcs) {
		if hv.Kind == kernel.HarnessGrok && len(hv.Hooks) > 0 {
			t.Fatalf("ScanHarnesses followed symlinked ~/.grok ancestor: %+v", hv.Hooks)
		}
	}
	out := ScanOutside(srcs, &catalog.StoreCatalog{}, catalog.Keep{})
	for _, h := range out.Hooks {
		if h.Kind == kernel.HarnessGrok {
			t.Fatalf("ScanOutside followed symlinked ~/.grok ancestor: %+v", h)
		}
	}
}
