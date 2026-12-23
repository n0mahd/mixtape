//go:build unix

package store

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
)

func strPtrTest(s string) *string { return &s }
func u32PtrTest(n uint32) *uint32 { return &n }

func TestParseHookManifestStandardAndCustom(t *testing.T) {
	// Standard mode with omitted mode.
	std, err := ParseHookManifest(`
description = "Block force push"
event = "pre-tool-use"
matcher = "Bash"
run = "run.sh"
timeout = 15
`)
	if err != nil {
		t.Fatalf("ParseHookManifest standard: %v", err)
	}
	if std.Mode != "" || std.EffectiveMode() != catalog.HookModeStandard || std.IsCustom() || std.Event != catalog.HookPreToolUse || !std.Enabled {
		t.Fatalf("unexpected standard manifest: %+v", std)
	}

	// Standard mode with explicit mode = "standard".
	stdExplicit, err := ParseHookManifest(`
description = "Block force push"
mode = "standard"
event = "pre-tool-use"
run = "run.sh"
`)
	if err != nil {
		t.Fatalf("ParseHookManifest explicit standard: %v", err)
	}
	if stdExplicit.Mode != catalog.HookModeStandard || stdExplicit.IsCustom() || stdExplicit.Event != catalog.HookPreToolUse {
		t.Fatalf("unexpected explicit standard manifest: %+v", stdExplicit)
	}

	// Custom mode without any tool event (decoupled from tool-use events).
	customNoTool, err := ParseHookManifest(`
description = "Session lifecycle logger"
mode = "custom"
events = ["session-start", "stop"]
run = "run.sh"
timeout = 10
`)
	if err != nil {
		t.Fatalf("ParseHookManifest custom non-tool: %v", err)
	}
	if customNoTool.Mode != catalog.HookModeCustom || !customNoTool.IsCustom() || customNoTool.Event != "" {
		t.Fatalf("unexpected custom manifest metadata: %+v", customNoTool)
	}
	wantEvs := []catalog.HookEvent{catalog.HookSessionStart, catalog.HookStop}
	if !slices.Equal(customNoTool.Events, wantEvs) || customNoTool.HasToolEvent() || !customNoTool.Enabled {
		t.Fatalf("unexpected custom events/flags: %+v", customNoTool)
	}

	// Custom mode with single non-tool event and empty matcher string allowed.
	customEmptyMatcher, err := ParseHookManifest(`
description = "Stop notifier"
mode = "custom"
events = ["stop"]
matcher = ""
run = "run.sh"
`)
	if err != nil {
		t.Fatalf("ParseHookManifest custom empty matcher: %v", err)
	}
	if !slices.Equal(customEmptyMatcher.Events, []catalog.HookEvent{catalog.HookStop}) {
		t.Fatalf("unexpected single-event custom manifest: %+v", customEmptyMatcher)
	}

	// Custom mode with tool event + matcher.
	customWithTool, err := ParseHookManifest(`
description = "Session + Bash guard"
mode = "custom"
events = ["session-start", "pre-tool-use", "stop"]
matcher = "Bash"
run = "run.sh"
harnesses = ["claude-code", "antigravity"]
machines = ["dev-box"]
enabled = false
`)
	if err != nil {
		t.Fatalf("ParseHookManifest custom with tool: %v", err)
	}
	if !customWithTool.HasToolEvent() || customWithTool.Matcher == nil || *customWithTool.Matcher != "Bash" || customWithTool.Enabled {
		t.Fatalf("unexpected customWithTool: %+v", customWithTool)
	}
	if !slices.Equal(customWithTool.Harnesses, []kernel.HarnessKind{kernel.HarnessClaudeCode, kernel.HarnessAntigravity}) || !slices.Equal(customWithTool.Machines, []string{"dev-box"}) {
		t.Fatalf("unexpected harnesses/machines: %+v", customWithTool)
	}

	// Custom mode with retired-only harnesses disables itself cleanly.
	customRetired, err := ParseHookManifest(`
description = "Retired custom"
mode = "custom"
events = ["session-start", "stop"]
run = "run.sh"
harnesses = ["gemini"]
enabled = true
`)
	if err != nil {
		t.Fatalf("ParseHookManifest custom retired: %v", err)
	}
	if customRetired.Enabled || len(customRetired.Harnesses) != 0 {
		t.Fatalf("expected retired-only custom hook disabled, got %+v", customRetired)
	}

	// Rejection cases.
	for _, tc := range []struct {
		name    string
		toml    string
		wantSub string
	}{
		{
			name: "standard_rejects_events_omitted_mode",
			toml: `
description = "Bad"
event = "stop"
events = ["stop"]
run = "run.sh"
`,
			wantSub: `events requires mode = "custom"`,
		},
		{
			name: "standard_rejects_events_explicit_mode",
			toml: `
description = "Bad"
mode = "standard"
events = ["stop"]
run = "run.sh"
`,
			wantSub: `events requires mode = "custom"`,
		},
		{
			name: "standard_missing_event",
			toml: `
description = "Bad"
run = "run.sh"
`,
			wantSub: "missing field `event`",
		},
		{
			name: "custom_missing_events",
			toml: `
description = "Bad"
mode = "custom"
run = "run.sh"
`,
			wantSub: "non-empty `events`",
		},
		{
			name: "custom_empty_events",
			toml: `
description = "Bad"
mode = "custom"
events = []
run = "run.sh"
`,
			wantSub: "non-empty `events`",
		},
		{
			name: "custom_duplicate_events",
			toml: `
description = "Bad"
mode = "custom"
events = ["stop", "session-start", "stop"]
run = "run.sh"
`,
			wantSub: "duplicate event",
		},
		{
			name: "custom_rejects_event",
			toml: `
description = "Bad"
mode = "custom"
event = "stop"
events = ["stop"]
run = "run.sh"
`,
			wantSub: "cannot set `event`",
		},
		{
			name: "custom_rejects_replaces",
			toml: `
description = "Bad"
mode = "custom"
events = ["stop"]
replaces = "echo hi"
run = "run.sh"
`,
			wantSub: "cannot set `replaces`",
		},
		{
			name: "custom_matcher_without_tool_event",
			toml: `
description = "Bad"
mode = "custom"
events = ["session-start", "stop"]
matcher = "Bash"
run = "run.sh"
`,
			wantSub: "tool event",
		},
		{
			name: "invalid_mode",
			toml: `
description = "Bad"
mode = "magic"
event = "stop"
run = "run.sh"
`,
			wantSub: "unknown hook mode",
		},
		{
			name: "mode_not_string",
			toml: `
description = "Bad"
mode = 123
event = "stop"
run = "run.sh"
`,
			wantSub: "`mode` must be a string",
		},
		{
			name: "events_not_array",
			toml: `
description = "Bad"
mode = "custom"
events = "stop"
run = "run.sh"
`,
			wantSub: "`events` must be an array",
		},
		{
			name: "events_unknown_value",
			toml: `
description = "Bad"
mode = "custom"
events = ["session-start", "not-an-event"]
run = "run.sh"
`,
			wantSub: "unknown hook event",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, pErr := ParseHookManifest(tc.toml)
			if pErr == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(pErr.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", pErr.Error(), tc.wantSub)
			}
		})
	}
}

func TestHookManifestTextStandardIdenticalAndCustomCanonical(t *testing.T) {
	// Standard mode output must stay byte-for-byte identical whether Mode is "" or HookModeStandard.
	stdFields := HookFields{
		Description: "Guard dangerous shell commands",
		Event:       catalog.HookPreToolUse,
		Matcher:     strPtrTest("Bash"),
		Run:         "run.sh",
		Timeout:     u32PtrTest(20),
		Harnesses:   []kernel.HarnessKind{kernel.HarnessClaudeCode, kernel.HarnessCodex},
		Replaces:    strPtrTest("python3 ~/.claude/hooks/guard.py"),
		Machines:    []string{"laptop"},
		Enabled:     false,
	}
	wantStd := "" +
		"description = \"Guard dangerous shell commands\"\n" +
		"event = \"pre-tool-use\"\n" +
		"matcher = \"Bash\"\n" +
		"run = \"run.sh\"\n" +
		"timeout = 20\n" +
		"harnesses = [\"claude-code\", \"codex\"]\n" +
		"replaces = \"python3 ~/.claude/hooks/guard.py\"\n" +
		"machines = [\"laptop\"]\n" +
		"enabled = false\n"

	gotEmptyMode, err := HookManifestText(stdFields)
	if err != nil {
		t.Fatalf("HookManifestText standard empty mode: %v", err)
	}
	if gotEmptyMode != wantStd {
		t.Fatalf("standard empty mode mismatch:\ngot:\n%s\nwant:\n%s", gotEmptyMode, wantStd)
	}

	stdExplicit := stdFields
	stdExplicit.Mode = catalog.HookModeStandard
	gotExplicitStd, err := HookManifestText(stdExplicit)
	if err != nil {
		t.Fatalf("HookManifestText explicit standard: %v", err)
	}
	if gotExplicitStd != wantStd {
		t.Fatalf("standard explicit mode mismatch:\ngot:\n%s\nwant:\n%s", gotExplicitStd, wantStd)
	}

	// Custom mode orders events canonically by catalog.AllHookEvents() and omits empty matcher.
	customFields := HookFields{
		Description: "Track lifecycle and Bash calls",
		Mode:        catalog.HookModeCustom,
		Events:      []catalog.HookEvent{catalog.HookStop, catalog.HookPreToolUse, catalog.HookSessionStart},
		Matcher:     strPtrTest("Bash"),
		Run:         "run.sh",
		Timeout:     u32PtrTest(15),
		Harnesses:   []kernel.HarnessKind{kernel.HarnessClaudeCode, kernel.HarnessAntigravity},
		Machines:    []string{"box-a"},
		Enabled:     false,
	}
	wantCustom := "" +
		"description = \"Track lifecycle and Bash calls\"\n" +
		"mode = \"custom\"\n" +
		"events = [\"session-start\", \"pre-tool-use\", \"stop\"]\n" +
		"matcher = \"Bash\"\n" +
		"run = \"run.sh\"\n" +
		"timeout = 15\n" +
		"harnesses = [\"claude-code\", \"antigravity\"]\n" +
		"machines = [\"box-a\"]\n" +
		"enabled = false\n"

	gotCustom, err := HookManifestText(customFields)
	if err != nil {
		t.Fatalf("HookManifestText custom: %v", err)
	}
	if gotCustom != wantCustom {
		t.Fatalf("custom manifest mismatch:\ngot:\n%s\nwant:\n%s", gotCustom, wantCustom)
	}

	// Parse back and verify HookFieldsOf clones Events and preserves Mode.
	parsed, err := ParseHookManifest(gotCustom)
	if err != nil {
		t.Fatalf("ParseHookManifest(gotCustom): %v", err)
	}
	fieldsBack := HookFieldsOf(parsed)
	if fieldsBack.Mode != catalog.HookModeCustom || !slices.Equal(fieldsBack.Events, []catalog.HookEvent{catalog.HookSessionStart, catalog.HookPreToolUse, catalog.HookStop}) {
		t.Fatalf("HookFieldsOf mismatch: %+v", fieldsBack)
	}
	fieldsBack.Events[0] = catalog.HookUserPrompt
	if parsed.Events[0] != catalog.HookSessionStart {
		t.Fatalf("HookFieldsOf did not clone Events")
	}

	// Custom mode without tool events and without matcher succeeds.
	noToolText, err := HookManifestText(HookFields{
		Description: "Session boundaries",
		Mode:        catalog.HookModeCustom,
		Events:      []catalog.HookEvent{catalog.HookStop, catalog.HookSessionStart},
		Matcher:     strPtrTest("   "),
		Run:         "run.sh",
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("HookManifestText custom non-tool: %v", err)
	}
	if strings.Contains(noToolText, "matcher") || !strings.Contains(noToolText, `events = ["session-start", "stop"]`) {
		t.Fatalf("unexpected non-tool custom text:\n%s", noToolText)
	}

	// Custom mode validation errors.
	for _, tc := range []struct {
		name   string
		fields HookFields
	}{
		{
			name: "custom_empty_events",
			fields: HookFields{
				Description: "x", Mode: catalog.HookModeCustom, Run: "run.sh", Enabled: true,
			},
		},
		{
			name: "custom_duplicate_events",
			fields: HookFields{
				Description: "x", Mode: catalog.HookModeCustom,
				Events: []catalog.HookEvent{catalog.HookStop, catalog.HookStop}, Run: "run.sh", Enabled: true,
			},
		},
		{
			name: "custom_unknown_event",
			fields: HookFields{
				Description: "x", Mode: catalog.HookModeCustom,
				Events: []catalog.HookEvent{catalog.HookEvent("bogus")}, Run: "run.sh", Enabled: true,
			},
		},
		{
			name: "custom_with_replaces",
			fields: HookFields{
				Description: "x", Mode: catalog.HookModeCustom,
				Events: []catalog.HookEvent{catalog.HookStop}, Replaces: strPtrTest("echo hi"), Run: "run.sh", Enabled: true,
			},
		},
		{
			name: "custom_matcher_without_tool_event",
			fields: HookFields{
				Description: "x", Mode: catalog.HookModeCustom,
				Events:  []catalog.HookEvent{catalog.HookSessionStart, catalog.HookStop},
				Matcher: strPtrTest("Bash"), Run: "run.sh", Enabled: true,
			},
		},
		{
			name: "invalid_mode",
			fields: HookFields{
				Description: "x", Mode: catalog.HookMode("bogus"), Event: catalog.HookStop, Run: "run.sh", Enabled: true,
			},
		},
		{
			name: "standard_with_events",
			fields: HookFields{
				Description: "x", Event: catalog.HookStop,
				Events: []catalog.HookEvent{catalog.HookStop}, Run: "run.sh", Enabled: true,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := HookManifestText(tc.fields); err == nil {
				t.Fatalf("HookManifestText(%s) unexpectedly succeeded", tc.name)
			}
		})
	}
}

func TestCustomHookScanReadAndReview(t *testing.T) {
	tmp := t.TempDir()
	knowledge := filepath.Join(tmp, "knowledge")
	initTestRepo(t, knowledge)

	customTOML, err := HookManifestText(HookFields{
		Description: "Track session and Bash activity",
		Mode:        catalog.HookModeCustom,
		Events:      []catalog.HookEvent{catalog.HookSessionStart, catalog.HookPreToolUse, catalog.HookStop},
		Matcher:     strPtrTest("Bash"),
		Run:         "run.sh",
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("HookManifestText: %v", err)
	}
	mustWriteTestFile(t, filepath.Join(knowledge, "hooks", "tracker", "hook.toml"), customTOML)
	runSh := filepath.Join(knowledge, "hooks", "tracker", "run.sh")
	mustWriteTestFile(t, runSh, "#!/bin/sh\necho \"$MIXTAPE_HOOK_EVENT\"\n")
	if chErr := os.Chmod(runSh, 0o755); chErr != nil { // #nosec G302 -- executable hook script in test repo
		t.Fatal(chErr)
	}
	mustGit(t, knowledge, "add", ".")
	mustGit(t, knowledge, "commit", "-q", "-m", "Add custom hook")

	// 1. ReadHook loads custom hook cleanly.
	loaded, err := ReadHook(knowledge, kernel.Slug("tracker"))
	if err != nil {
		t.Fatalf("ReadHook: %v", err)
	}
	if !loaded.Manifest.IsCustom() || len(loaded.Manifest.Events) != 3 || !loaded.Executable || loaded.ScriptMissing {
		t.Fatalf("unexpected LoadedHook: %+v", loaded)
	}

	// 2. LoadCatalog scans custom hook cleanly with zero problems.
	cat := LoadCatalog(Sources{Home: tmp, Knowledge: knowledge})
	if len(cat.Problems) != 0 {
		t.Fatalf("unexpected catalog problems: %+v", cat.Problems)
	}
	if len(cat.Hooks) != 1 || cat.Hooks[0].Name != "tracker" || !cat.Hooks[0].Manifest.IsCustom() || !cat.Hooks[0].ScriptPresent {
		t.Fatalf("unexpected scanned hooks: %+v", cat.Hooks)
	}

	// 3. ReviewUpdate renders clear non-empty When text for custom hooks.
	m1 := mustManifestForRepo(t, knowledge, 1)
	rev := ReviewUpdate(Sources{Home: tmp, Knowledge: knowledge}, nil, m1)
	if len(rev.Hooks) != 1 || rev.Hooks[0].Name != "tracker" {
		t.Fatalf("unexpected reviewed hooks: %+v", rev.Hooks)
	}
	wantWhen := "When a session starts, Before a tool runs (Bash), When a response finishes"
	if rev.Hooks[0].When != wantWhen {
		t.Fatalf("reviewed custom hook When = %q, want %q", rev.Hooks[0].When, wantWhen)
	}

	// 4. Standard WhenManifest remains identical to WhenEvent.
	stdManifest := catalog.HookManifest{Event: catalog.HookPreToolUse, Matcher: strPtrTest("Bash")}
	if got := WhenManifest(stdManifest); got != WhenEvent(catalog.HookPreToolUse, strPtrTest("Bash")) {
		t.Fatalf("WhenManifest(standard) = %q", got)
	}

	// 5. alreadyInMixtapeHook skips custom hooks cleanly.
	if alreadyInMixtapeHook(&cat, kernel.HarnessClaudeCode, "~/.claude/settings.json", catalog.FoundHook{
		Event:   "PreToolUse",
		Command: "echo hi",
	}) {
		t.Fatalf("custom hook should never match alreadyInMixtapeHook")
	}
}
