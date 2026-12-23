package client

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

func writeTestExec(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o700); err != nil { // #nosec G302 -- test hook script must be executable
		t.Fatal(err)
	}
}

func TestCustomHookDesiredExpansionAndMatcherGating(t *testing.T) {
	knowledge := t.TempDir()

	// Custom hook spanning non-tool + tool events with a matcher, timeout, harnesses, and machines.
	customDir := filepath.Join(knowledge, "hooks", "lifecycle-guard")
	if err := os.MkdirAll(customDir, 0o750); err != nil {
		t.Fatal(err)
	}
	customToml := `description = "Custom lifecycle guard"
mode = "custom"
events = ["session-start", "user-prompt", "pre-tool-use", "stop"]
matcher = "Bash|Edit"
run = "run.sh"
timeout = 15
harnesses = ["claude-code", "codex", "antigravity", "copilot"]
machines = ["laptop"]
`
	if err := os.WriteFile(filepath.Join(customDir, "hook.toml"), []byte(customToml), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestExec(t, filepath.Join(customDir, "run.sh"), "#!/bin/sh\nexit 0\n")

	// Standard hook with replaces.
	stdDir := filepath.Join(knowledge, "hooks", "std-guard")
	if err := os.MkdirAll(stdDir, 0o750); err != nil {
		t.Fatal(err)
	}
	stdToml := `description = "Standard guard"
event = "pre-tool-use"
matcher = "Bash"
run = "run.sh"
replaces = "old-guard.sh"
`
	if err := os.WriteFile(filepath.Join(stdDir, "hook.toml"), []byte(stdToml), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestExec(t, filepath.Join(stdDir, "run.sh"), "#!/bin/sh\nexit 0\n")

	desired := ReadDesired(knowledge, "")
	if len(desired.Problems) > 0 {
		t.Fatalf("unexpected problems: %v", desired.Problems)
	}

	var customSpecs []HookSpec
	var stdSpecs []HookSpec
	for _, spec := range desired.Hooks {
		switch spec.Hook.Name.String() {
		case "lifecycle-guard":
			customSpecs = append(customSpecs, spec)
		case "std-guard":
			stdSpecs = append(stdSpecs, spec)
		}
	}

	if len(customSpecs) != 4 {
		t.Fatalf("expected 4 expanded specs for custom hook, got %d", len(customSpecs))
	}
	for _, spec := range customSpecs {
		if !spec.Hook.PassEventEnv {
			t.Errorf("event %v: expected PassEventEnv=true", spec.Hook.Event)
		}
		if !spec.Hook.HasTimeout || spec.Hook.Timeout != 15 {
			t.Errorf("event %v: expected Timeout=15, got has=%v val=%d", spec.Hook.Event, spec.Hook.HasTimeout, spec.Hook.Timeout)
		}
		if spec.Hook.HasReplaces {
			t.Errorf("event %v: custom hook must not set Replaces", spec.Hook.Event)
		}
		if len(spec.Harnesses) != 4 || len(spec.Machines) != 1 || spec.Machines[0] != "laptop" {
			t.Errorf("event %v: harnesses/machines not preserved: %v / %v", spec.Hook.Event, spec.Harnesses, spec.Machines)
		}
		if spec.Hook.Event == harness.HookPreToolUse {
			if !spec.Hook.HasMatcher || spec.Hook.Matcher != "Bash|Edit" {
				t.Errorf("pre-tool-use: expected Matcher=Bash|Edit, got has=%v val=%q", spec.Hook.HasMatcher, spec.Hook.Matcher)
			}
		} else if spec.Hook.HasMatcher || spec.Hook.Matcher != "" {
			t.Errorf("non-tool event %v: expected no matcher, got has=%v val=%q", spec.Hook.Event, spec.Hook.HasMatcher, spec.Hook.Matcher)
		}
	}

	if len(stdSpecs) != 1 {
		t.Fatalf("expected 1 spec for standard hook, got %d", len(stdSpecs))
	}
	if stdSpecs[0].Hook.PassEventEnv {
		t.Errorf("standard hook must not set PassEventEnv")
	}
	if !stdSpecs[0].Hook.HasReplaces || stdSpecs[0].Hook.Replaces != "old-guard.sh" {
		t.Errorf("standard hook lost Replaces: %+v", stdSpecs[0].Hook)
	}
}

func TestCustomHookPlanApplyAndDedupedReportCount(t *testing.T) {
	home := t.TempDir()
	sources := filepath.Join(home, ".local", "share", "mixtape", "sources")
	knowledge := filepath.Join(sources, "knowledge")
	stateDir := filepath.Join(home, ".local", "state", "mixtape-client")

	// Seed Claude Code, Codex, Antigravity, Copilot, and Grok harness dirs.
	for _, rel := range []string{
		".claude",
		".codex",
		".gemini/config",
		".copilot/hooks",
		".grok/hooks",
	} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(rel)), 0o750); err != nil {
			t.Fatal(err)
		}
	}

	// Custom hook without requiring a tool event (plus one tool event to test matcher gating).
	customDir := filepath.Join(knowledge, "hooks", "smart-loop")
	if err := os.MkdirAll(customDir, 0o750); err != nil {
		t.Fatal(err)
	}
	customToml := `description = "Dynamic lifecycle controller"
mode = "custom"
events = ["session-start", "user-prompt", "pre-tool-use", "stop"]
matcher = "Bash"
run = "run.sh"
timeout = 12
`
	if err := os.WriteFile(filepath.Join(customDir, "hook.toml"), []byte(customToml), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestExec(t, filepath.Join(customDir, "run.sh"), "#!/bin/sh\ncase \"$MIXTAPE_HOOK_EVENT\" in\n  *) exit 0 ;;\nesac\n")

	// Custom hook with NO tool events at all (pure lifecycle).
	pureDir := filepath.Join(knowledge, "hooks", "pure-lifecycle")
	if err := os.MkdirAll(pureDir, 0o750); err != nil {
		t.Fatal(err)
	}
	pureToml := `description = "Session start and stop only"
mode = "custom"
events = ["session-start", "stop"]
run = "run.sh"
`
	if err := os.WriteFile(filepath.Join(pureDir, "hook.toml"), []byte(pureToml), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestExec(t, filepath.Join(pureDir, "run.sh"), "#!/bin/sh\nexit 0\n")

	desired := ReadDesired(knowledge, "")
	if len(desired.Problems) > 0 {
		t.Fatalf("unexpected desired problems: %v", desired.Problems)
	}

	plan := PlanMachine(home, desired, []string{knowledge}, nil, stateDir)
	if len(plan.Conflicts) > 0 {
		t.Fatalf("unexpected plan conflicts: %v", plan.Conflicts)
	}
	res := ApplyPlan(plan, NewKeeper(filepath.Join(stateDir, "replaced"), home, 1700000000))
	if len(res.Problems) > 0 {
		t.Fatalf("ApplyPlan problems: %v", res.Problems)
	}

	// Verify Claude settings.json has MIXTAPE_HOOK_EVENT=... and matcher only on PreToolUse.
	claudeRaw, err := safefs.ReadBoundedRegular(filepath.Join(home, ".claude", "settings.json"), 1024*1024)
	if err != nil {
		t.Fatalf("read claude settings.json: %v", err)
	}
	claudeText := string(claudeRaw)
	for _, want := range []string{
		"MIXTAPE_HOOK_EVENT=session-start",
		"MIXTAPE_HOOK_EVENT=user-prompt",
		"MIXTAPE_HOOK_EVENT=pre-tool-use",
		"MIXTAPE_HOOK_EVENT=stop",
		"# mixtape:smart-loop",
		"# mixtape:pure-lifecycle",
	} {
		if !strings.Contains(claudeText, want) {
			t.Errorf("claude settings.json missing %q:\n%s", want, claudeText)
		}
	}
	// Matcher "Bash" must appear only once in Claude settings (on PreToolUse for smart-loop).
	if got := strings.Count(claudeText, `"matcher": "Bash"`); got != 1 {
		t.Errorf("expected exactly 1 Bash matcher in claude settings.json, got %d:\n%s", got, claudeText)
	}

	// Verify Codex hooks.json has MIXTAPE_HOOK_EVENT=...
	codexRaw, err := safefs.ReadBoundedRegular(filepath.Join(home, ".codex", "hooks.json"), 1024*1024)
	if err != nil {
		t.Fatalf("read codex hooks.json: %v", err)
	}
	if !strings.Contains(string(codexRaw), "MIXTAPE_HOOK_EVENT=session-start") || !strings.Contains(string(codexRaw), "MIXTAPE_HOOK_EVENT=pre-tool-use") {
		t.Errorf("codex hooks.json missing MIXTAPE_HOOK_EVENT entries:\n%s", codexRaw)
	}

	// Verify Antigravity hooks.json has MIXTAPE_HOOK_EVENT=...
	agRaw, err := safefs.ReadBoundedRegular(filepath.Join(home, ".gemini", "config", "hooks.json"), 1024*1024)
	if err != nil {
		t.Fatalf("read antigravity hooks.json: %v", err)
	}
	if !strings.Contains(string(agRaw), "MIXTAPE_HOOK_EVENT=session-start") || !strings.Contains(string(agRaw), "MIXTAPE_HOOK_EVENT=stop") {
		t.Errorf("antigravity hooks.json missing MIXTAPE_HOOK_EVENT entries:\n%s", agRaw)
	}

	// Verify Copilot mixtape.json has MIXTAPE_HOOK_EVENT=...
	copRaw, err := safefs.ReadBoundedRegular(filepath.Join(home, ".copilot", "hooks", "mixtape.json"), 1024*1024)
	if err != nil {
		t.Fatalf("read copilot hooks/mixtape.json: %v", err)
	}
	if !strings.Contains(string(copRaw), "MIXTAPE_HOOK_EVENT=session-start") || !strings.Contains(string(copRaw), "MIXTAPE_HOOK_EVENT=pre-tool-use") {
		t.Errorf("copilot mixtape.json missing MIXTAPE_HOOK_EVENT entries:\n%s", copRaw)
	}

	// Verify Grok deduplicated against Claude Code (no duplicate mixtape.json written).
	if _, statErr := os.Stat(filepath.Join(home, ".grok", "hooks", "mixtape.json")); !os.IsNotExist(statErr) {
		t.Errorf("expected Grok mixtape.json to be omitted when all events are already installed via Claude Code")
	}

	// Verify BuildHarnessReports counts DISTINCT managed hook slugs (2, NOT 6!).
	reports := BuildHarnessReports(home, sources, []string{knowledge}, MCPNotes{})
	wantCounts := map[kernel.HarnessKind]uint32{
		kernel.HarnessClaudeCode:  2,
		kernel.HarnessCodex:       2,
		kernel.HarnessAntigravity: 2,
		kernel.HarnessCopilot:     2,
		kernel.HarnessGrok:        0, // deduped into Claude
	}
	for _, rep := range reports {
		if want, ok := wantCounts[rep.Kind]; ok {
			if rep.HooksManaged != want {
				t.Errorf("harness %s: expected HooksManaged=%d (distinct slugs), got %d", rep.Kind.ID(), want, rep.HooksManaged)
			}
		}
	}
}

func TestCustomHookGrokPreservesGrokOnlySiblingWhenClaudePresent(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, ".local", "state", "mixtape-client")
	for _, rel := range []string{".claude", ".grok/hooks"} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(rel)), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	slug, err := harness.NewSlug("shared-custom")
	if err != nil {
		t.Fatal(err)
	}
	desired := Desired{
		Hooks: []HookSpec{
			{
				Hook: harness.ManagedHook{
					Name:         slug,
					Event:        harness.HookSessionStart,
					Script:       "/tmp/run.sh",
					PassEventEnv: true,
				},
				Harnesses: []kernel.HarnessKind{kernel.HarnessClaudeCode, kernel.HarnessGrok},
			},
			{
				Hook: harness.ManagedHook{
					Name:         slug,
					Event:        harness.HookStop,
					Script:       "/tmp/run.sh",
					PassEventEnv: true,
				},
				Harnesses: []kernel.HarnessKind{kernel.HarnessGrok},
			},
		},
	}

	plan := PlanMachine(home, desired, nil, nil, stateDir)
	res := ApplyPlan(plan, NewKeeper(filepath.Join(stateDir, "replaced"), home, 1700000000))
	if len(res.Problems) > 0 {
		t.Fatalf("ApplyPlan problems: %v", res.Problems)
	}
	grokRaw, err := safefs.ReadBoundedRegular(filepath.Join(home, ".grok", "hooks", "mixtape.json"), 1024*1024)
	if err != nil {
		t.Fatalf("read grok mixtape.json: %v", err)
	}
	grokText := string(grokRaw)
	if !strings.Contains(grokText, "MIXTAPE_HOOK_EVENT=stop") {
		t.Errorf("expected Grok-only sibling event stop to be preserved:\n%s", grokText)
	}
	if strings.Contains(grokText, "MIXTAPE_HOOK_EVENT=session-start") {
		t.Errorf("expected Claude-covered session-start event to be deduped from Grok:\n%s", grokText)
	}
}

func TestKeepWhatRunsHereDeduplicatesCustomHookSkipProblems(t *testing.T) {
	home := t.TempDir()
	slug, err := harness.NewSlug("missing-tool-hook")
	if err != nil {
		t.Fatal(err)
	}
	desired := Desired{
		Hooks: []HookSpec{
			{
				Hook:     harness.ManagedHook{Name: slug, Event: harness.HookSessionStart, Script: "/tmp/run.sh", PassEventEnv: true},
				Requires: []string{"definitely-not-installed-binary-xyz"},
			},
			{
				Hook:     harness.ManagedHook{Name: slug, Event: harness.HookStop, Script: "/tmp/run.sh", PassEventEnv: true},
				Requires: []string{"definitely-not-installed-binary-xyz"},
			},
		},
	}
	skipped := desired.KeepWhatRunsHere(home, "laptop")
	if len(desired.Hooks) != 0 {
		t.Fatalf("expected all specs skipped, got %d", len(desired.Hooks))
	}
	if len(skipped) != 1 {
		t.Fatalf("expected 1 deduplicated skip message, got %d: %v", len(skipped), skipped)
	}
	if len(desired.Typed) != 1 {
		t.Fatalf("expected 1 deduplicated typed problem, got %d", len(desired.Typed))
	}
}
