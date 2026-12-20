package harness

import (
	"bytes"
	"testing"
)

const testStoreAgents = "/srv/knowledge/AGENTS.md"

func TestInstructionsContainment(t *testing.T) {
	global := "# Global\n\nBe brief.\n- Use tabs\n"
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"blank_lines_ignored", "Be brief.\n\n\n- Use tabs\n", true},
		{"crlf_and_trailing_spaces", "Be brief.   \r\n", true},
		{"empty_file", "", true},
		{"missing_period", "Be brief\n", false},
		{"indentation_counts", "  Be brief.\n", false},
		{"extra_word", "Be brief. Always.\n", false},
	}
	for _, tc := range cases {
		if got := Contained(tc.text, global, nil); got != tc.want {
			t.Fatalf("case %s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestInstructionsOwnFileInGlobalBecomesLinkOrImport(t *testing.T) {
	global := "# Global\n\n<!-- mixtape: from ~/.codex/AGENTS.md -->\n\nUse rg.\nNo emojis.\n"
	got := PlanInstructionLink(
		"/u/.codex/AGENTS.md",
		InstructionFile{Kind: InstructionRegular, Text: "Use rg.\n\nNo emojis.\n"},
		testStoreAgents,
		global,
		[]string{"/srv/knowledge"},
	)
	if got.Kind != InstructionReplaceFileWithLink || got.Target != testStoreAgents {
		t.Fatalf("expected ReplaceFileWithLink, got %+v", got)
	}
	got2 := PlanInstructionLink(
		"/u/.codex/AGENTS.md",
		InstructionFile{Kind: InstructionRegular, Text: "Use rg.\nNo emojis.\nAnd one more.\n"},
		testStoreAgents,
		global,
		[]string{"/srv/knowledge"},
	)
	if got2.Kind != InstructionActionConflict || got2.Conflict != InstructionConflictUserFile {
		t.Fatalf("expected UserFile conflict, got %+v", got2)
	}

	globalShort := "# Global\nUse rg.\n"
	for _, txt := range []string{
		"Use rg.\n",
		"Use rg.\n@/srv/knowledge/AGENTS.md\n",
		"@~/Knowledge/AGENTS.md\nUse rg.\n",
	} {
		plan := PlanClaudeMD(
			"/u/.claude/CLAUDE.md",
			InstructionFile{Kind: InstructionRegular, Text: txt},
			testStoreAgents,
			globalShort,
			[]string{"/srv/knowledge", "/u/Knowledge"},
			"/u",
		)
		if plan.Kind != InstructionWrite || string(plan.Bytes) != "@"+testStoreAgents+"\n" {
			t.Fatalf("text %q: got %+v", txt, plan)
		}
	}
	planOwn := PlanClaudeMD(
		"/u/.claude/CLAUDE.md",
		InstructionFile{Kind: InstructionRegular, Text: "Use rg.\nMine only.\n"},
		testStoreAgents,
		globalShort,
		[]string{"/srv/knowledge"},
		"/u",
	)
	if planOwn.Kind != InstructionWrite || string(planOwn.Bytes) != "Use rg.\nMine only.\n@"+testStoreAgents+"\n" {
		t.Fatalf("own text: got %+v", planOwn)
	}
	planKeep := PlanClaudeMD(
		"/u/.claude/CLAUDE.md",
		InstructionFile{Kind: InstructionRegular, Text: "@" + testStoreAgents + "\n"},
		testStoreAgents,
		globalShort,
		[]string{"/srv/knowledge"},
		"/u",
	)
	if planKeep.Kind != InstructionKeep {
		t.Fatalf("just import: got %+v", planKeep)
	}
}

func TestInstructionsAppendSectionAndWithoutImports(t *testing.T) {
	into := "# Shop\n\nShip on Fridays.\n"
	out := AppendSection(into, "CLAUDE.md", "\n\nRun the tests.\n  - twice\n\n")
	want := "# Shop\n\nShip on Fridays.\n\n<!-- mixtape: from CLAUDE.md -->\n\nRun the tests.\n  - twice\n"
	if out != want {
		t.Fatalf("AppendSection:\ngot:  %q\nwant: %q", out, want)
	}
	if AppendSection(out, "CLAUDE.md", "Run the tests.\n") != out {
		t.Fatalf("expected no repeats")
	}
	if AppendSection(into, "x", "\n \n") != into {
		t.Fatalf("blank text should add nothing")
	}
	if got := AppendSection("", "~/.codex/AGENTS.md", "Use rg."); got != "<!-- mixtape: from ~/.codex/AGENTS.md -->\n\nUse rg.\n" {
		t.Fatalf("from empty: %q", got)
	}
	if got := AppendSection("no newline", "a-->b", "x"); got != "no newline\n\n<!-- mixtape: from a->b -->\n\nx\n" {
		t.Fatalf("comment escape: %q", got)
	}
	if !Contained("Run the tests.\n  - twice\n", out, nil) {
		t.Fatalf("appended text must be contained")
	}

	impText := "@AGENTS.md\n# Mine\n@~/notes.md\n@./AGENTS.md\n"
	if got := WithoutImportsOf(impText, "/r/AGENTS.md", "/r", "/u"); got != "# Mine\n@~/notes.md\n" {
		t.Fatalf("WithoutImportsOf: %q", got)
	}
}

func TestInstructionsClaudeSettingGoldenAndComposition(t *testing.T) {
	before := readFixtureBytes(t, "claude/settings.before.json")
	ch, err := ClaudeAgentsMDSetting(before, ClaudeAgentsMDAlongside)
	if err != nil {
		t.Fatal(err)
	}
	out := requireWrite(t, ch)
	assertGolden(t, "claude/settings.agents-md.json", out)
	if val, ok := ReadClaudeAgentsMD(out); !ok || val != "claude-md-and-agents-md" {
		t.Fatalf("ReadClaudeAgentsMD = %q %v", val, ok)
	}
	if again, errA := ClaudeAgentsMDSetting(out, ClaudeAgentsMDAlongside); errA != nil || again.Kind != ChangeUnchanged {
		t.Fatalf("idempotent failed: %v %v", again.Kind, errA)
	}

	bVal := mustParseJSON(t, before)
	aVal := mustParseJSON(t, out)
	aObj, _ := aVal.AsObject()
	aObj.Delete("pluginConfigs")
	if !bVal.Equal(aVal) {
		t.Fatalf("only pluginConfigs should have changed")
	}

	// Composition with hooks.
	hook := ManagedHook{
		Name:       MustSlug("guard"),
		Event:      HookPreToolUse,
		Matcher:    "Bash",
		HasMatcher: true,
		Script:     "/srv/knowledge/hooks/guard/run.sh",
	}
	chH, err := ClaudeHookSettings(nil, []ManagedHook{hook})
	if err != nil {
		t.Fatal(err)
	}
	hooksBytes := requireWrite(t, chH)
	chBoth, err := ClaudeAgentsMDSetting(hooksBytes, ClaudeAgentsMDNever)
	if err != nil {
		t.Fatal(err)
	}
	both := requireWrite(t, chBoth)
	if chCheckH, errH := ClaudeHookSettings(both, []ManagedHook{hook}); errH != nil || chCheckH.Kind != ChangeUnchanged {
		t.Fatalf("hooks over both: %v %v", chCheckH.Kind, errH)
	}
	if chCheckS, errS := ClaudeAgentsMDSetting(both, ClaudeAgentsMDNever); errS != nil || chCheckS.Kind != ChangeUnchanged {
		t.Fatalf("setting over both: %v %v", chCheckS.Kind, errS)
	}
	if val, ok := ReadClaudeAgentsMD(both); !ok || val != "claude-md" {
		t.Fatalf("read both: %q %v", val, ok)
	}

	// Legacy entry kept in step + odd shapes refused.
	legacy := []byte(`{"pluginConfigs":{"agents-md@builtin":{"options":{"instructionFiles":"claude-md"},"enabled":true}}}`)
	chL, err := ClaudeAgentsMDSetting(legacy, ClaudeAgentsMDWhenNoClaudeMD)
	if err != nil {
		t.Fatal(err)
	}
	lObj, _ := mustParseJSON(t, requireWrite(t, chL)).AsObject()
	pc, _ := lObj.Get("pluginConfigs").AsObject()
	for _, id := range []string{"cc-plugin-agents-md@builtin", "agents-md@builtin"} {
		p, _ := pc.Get(id).AsObject()
		opts, _ := p.Get("options").AsObject()
		if v, _ := opts.Get("instructionFiles").AsString(); v != "claude-md-or-agents-md" {
			t.Fatalf("%s: got %q", id, v)
		}
	}
	legP, _ := pc.Get("agents-md@builtin").AsObject()
	if en, ok := legP.Get("enabled").AsBool(); !ok || !en {
		t.Fatalf("legacy enabled lost")
	}
	if _, err := ClaudeAgentsMDSetting([]byte(`{"pluginConfigs":[]}`), ClaudeAgentsMDNever); err == nil {
		t.Fatalf("expected error for array pluginConfigs")
	}
	if _, err := ClaudeAgentsMDSetting([]byte("not json"), ClaudeAgentsMDNever); err == nil {
		t.Fatalf("expected error for invalid json")
	}
	if _, ok := ReadClaudeAgentsMD([]byte("{}")); ok {
		t.Fatalf("expected empty ReadClaudeAgentsMD")
	}
}

func TestInstructionsExcludeBlockCases(t *testing.T) {
	own := "# git ls-files --others --exclude-from=.git/info/exclude\n*.swp\n"
	withSkill := own + "# mixtape:begin\n/.claude/skills/x\n# mixtape:end\nlast\n"
	unclosed := "*.swp\n# mixtape:begin\n/a\nmine\n"
	fixed := "*.swp\n# mixtape:begin\n/a\nmine\n/b\n# mixtape:end\n"
	ownerAfter := fixed + "*.log\n"
	cases := []struct {
		name  string
		input string
		add   []string
		want  string
	}{
		{"append_new_block", own, []string{"/CLAUDE.local.md"}, own + "# mixtape:begin\n/CLAUDE.local.md\n# mixtape:end\n"},
		{"add_to_existing_block", withSkill, []string{"/CLAUDE.local.md"}, own + "# mixtape:begin\n/.claude/skills/x\n/CLAUDE.local.md\n# mixtape:end\nlast\n"},
		{"from_empty", "", []string{"/a"}, "# mixtape:begin\n/a\n# mixtape:end\n"},
		{"unclosed_adds_entry_and_closes", unclosed, []string{"/b"}, fixed},
		{"closed_keeps_owner_tail", ownerAfter, []string{"/c"}, "*.swp\n# mixtape:begin\n/a\nmine\n/b\n/c\n# mixtape:end\n*.log\n"},
		{"unclosed_existing_entry_closes", unclosed, []string{"/a"}, "*.swp\n# mixtape:begin\n/a\nmine\n# mixtape:end\n"},
	}
	for _, tc := range cases {
		got := ExcludeWith(tc.input, tc.add)
		if got != tc.want {
			t.Fatalf("case %s:\ngot:  %q\nwant: %q", tc.name, got, tc.want)
		}
		if bytes.Count([]byte(got), []byte("# mixtape:begin")) != 1 {
			t.Fatalf("case %s: expected 1 begin marker", tc.name)
		}
		if ExcludeWith(got, tc.add) != got {
			t.Fatalf("case %s: not idempotent", tc.name)
		}
	}
	for _, txt := range []string{"", "*.swp\n", "*.swp", "# just a comment"} {
		if ExcludeWith(txt, nil) != txt {
			t.Fatalf("empty add mutated %q", txt)
		}
	}
}
