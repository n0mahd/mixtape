package harness

import (
	"slices"
	"strings"
	"testing"
)

func renderCommandFixture(t *testing.T, kind DefKind, format DefFormat, name string) Rendered {
	t.Helper()
	text := readFixtureString(t, "commands/"+name+".md")
	def, err := ParseDefinition(text)
	if err != nil {
		t.Fatalf("ParseDefinition(%s): %v", name, err)
	}
	return RenderDefinition(kind, format, name, def)
}

func assertCommandGolden(t *testing.T, kind DefKind, format DefFormat, name string) {
	t.Helper()
	r := renderCommandFixture(t, kind, format, name)
	if r.Kind != RenderedFile {
		t.Fatalf("%s wasn't rendered for %v: %+v", name, format, r)
	}
	ext := "md"
	if format == DefFormatCodex {
		ext = "toml"
	}
	assertGolden(t, "commands/"+name+"."+format.ID()+"."+ext, r.Bytes)
}

func TestCommandsClaudeCodeGrokAndPiLinkTheStoreFile(t *testing.T) {
	for _, name := range []string{"review", "plain", "forked"} {
		if got := renderCommandFixture(t, DefKindCommand, DefFormatClaude, name); got.Kind != RenderedStore {
			t.Fatalf("command %s: got %+v, want RenderedStore", name, got)
		}
	}
	for _, name := range []string{"reviewer", "scout", "guarded"} {
		if got := renderCommandFixture(t, DefKindAgent, DefFormatClaude, name); got.Kind != RenderedStore {
			t.Fatalf("agent %s: got %+v, want RenderedStore", name, got)
		}
	}
}

func TestCommandsOpenCodeKeepDescriptionAndWholePrompt(t *testing.T) {
	assertCommandGolden(t, DefKindCommand, DefFormatOpenCode, "review")
	assertCommandGolden(t, DefKindCommand, DefFormatOpenCode, "plain")
}

func TestCommandsSubagentsCarryOverToOpenCodeAndCodex(t *testing.T) {
	assertCommandGolden(t, DefKindAgent, DefFormatOpenCode, "reviewer")
	assertCommandGolden(t, DefKindAgent, DefFormatCodex, "reviewer")
}

func TestCommandsWhatWouldChangeBehaviorIsNotWritten(t *testing.T) {
	skipReason := func(kind DefKind, format DefFormat, name string) string {
		r := renderCommandFixture(t, kind, format, name)
		if r.Kind != RenderedSkip {
			t.Fatalf("%s: expected RenderedSkip, got %+v", name, r)
		}
		return r.Reason
	}
	if got := skipReason(DefKindCommand, DefFormatOpenCode, "forked"); got != "it sets `context` and `agent`, which OpenCode has no way to carry over" {
		t.Fatalf("forked: got %q", got)
	}
	if got := skipReason(DefKindAgent, DefFormatOpenCode, "scout"); got != "it sets `tools`, which OpenCode has no way to carry over" {
		t.Fatalf("scout: got %q", got)
	}
	if got := skipReason(DefKindAgent, DefFormatCodex, "guarded"); got != "it sets `permissionMode` and `hooks`, which Codex has no way to carry over" {
		t.Fatalf("guarded: got %q", got)
	}
}

func TestCommandsCodexNeedsDescriptionAndPrompt(t *testing.T) {
	def, err := ParseDefinition("---\nname: x\n---\nDo it.\n")
	if err != nil {
		t.Fatal(err)
	}
	got := RenderDefinition(DefKindAgent, DefFormatCodex, "x", def)
	if got.Kind != RenderedSkip || got.Reason != "it has no description, which Codex requires" {
		t.Fatalf("no desc: got %+v", got)
	}
	def2, err := ParseDefinition("---\ndescription: d\n---\n\n")
	if err != nil {
		t.Fatal(err)
	}
	got2 := RenderDefinition(DefKindAgent, DefFormatCodex, "x", def2)
	if got2.Kind != RenderedSkip {
		t.Fatalf("empty prompt: expected RenderedSkip, got %+v", got2)
	}
}

func TestCommandsRoundTripToStore(t *testing.T) {
	back := func(kind DefKind, format DefFormat, name string) string {
		ext := "md"
		if format == DefFormatCodex {
			ext = "toml"
		}
		text := readFixtureString(t, "commands/"+name+"."+format.ID()+"."+ext)
		out, err := ToStore(kind, format, name, text)
		if err != nil {
			t.Fatalf("ToStore(%s, %v): %v", name, format, err)
		}
		return out
	}

	reviewer := back(DefKindAgent, DefFormatCodex, "reviewer")
	if ocRev := back(DefKindAgent, DefFormatOpenCode, "reviewer"); reviewer != ocRev {
		t.Fatalf("codex vs opencode reviewer mismatch:\n%s\n---\n%s", reviewer, ocRev)
	}
	wantPrefix := "---\nname: reviewer\ndescription: \"Reviews code for correctness and \\\"obvious\\\" risks. Use after any change.\"\n---\nYou are a careful code reviewer.\n"
	if !strings.HasPrefix(reviewer, wantPrefix) {
		t.Fatalf("reviewer prefix mismatch:\n%s", reviewer)
	}

	def, err := ParseDefinition(reviewer)
	if err != nil {
		t.Fatal(err)
	}
	again := RenderDefinition(DefKindAgent, DefFormatCodex, "reviewer", def)
	if again.Kind != RenderedFile {
		t.Fatalf("expected RenderedFile, got %+v", again)
	}
	if string(again.Bytes) != readFixtureString(t, "commands/reviewer.codex.toml") {
		t.Fatalf("round-trip reviewer.codex.toml mismatch:\n%s", string(again.Bytes))
	}

	review := back(DefKindCommand, DefFormatOpenCode, "review")
	wantRevPrefix := "---\ndescription: \"Review the staged changes: correctness first\"\n---\n## Context\n"
	if !strings.HasPrefix(review, wantRevPrefix) {
		t.Fatalf("review prefix mismatch:\n%s", review)
	}

	claude := readFixtureString(t, "commands/review.md")
	gotClaude, err := ToStore(DefKindCommand, DefFormatClaude, "review", claude)
	if err != nil || gotClaude != claude {
		t.Fatalf("claude ToStore mismatch: err=%v got=%q", err, gotClaude)
	}
}

func TestCommandsWhatWouldBeLostIsNotBroughtIn(t *testing.T) {
	if _, err := ToStore(DefKindAgent, DefFormatOpenCode, "build", "---\ndescription: Build\nmode: primary\n---\nBuild it.\n"); err == nil || err.Error() != "it is one of OpenCode's main agents, not a subagent" {
		t.Fatalf("main agent: err=%v", err)
	}
	if _, err := ToStore(DefKindCommand, DefFormatOpenCode, "test", "---\ndescription: Test\nagent: plan\nsubtask: true\n---\nTest $1.\n"); err == nil || err.Error() != "it sets `agent` and `subtask`, which Mixtape's format has no way to carry" {
		t.Fatalf("opencode extra keys: err=%v", err)
	}
	if _, err := ToStore(DefKindAgent, DefFormatCodex, "x", "name = \"x\"\ndescription = \"d\"\ndeveloper_instructions = \"p\"\nsandbox_mode = \"read-only\"\n"); err == nil || err.Error() != "it sets `sandbox_mode`, which Mixtape's format has no way to carry" {
		t.Fatalf("codex extra keys: err=%v", err)
	}
}

func TestCommandsUnitHelpers(t *testing.T) {
	for _, l := range Layouts() {
		for _, d := range l.CommandDirs {
			if _, ok := CommandFormat(d); !ok {
				t.Fatalf("CommandFormat(%q) missing", d)
			}
		}
		for _, d := range l.AgentDirs {
			if _, ok := AgentFormat(d); !ok {
				t.Fatalf("AgentFormat(%q) missing", d)
			}
		}
	}
	if f, ok := CommandFormat(".claude/commands"); !ok || f != DefFormatClaude {
		t.Fatalf("CommandFormat(.claude/commands) = %v, %v", f, ok)
	}
	if f, ok := AgentFormat(".claude/agents"); !ok || f != DefFormatClaude {
		t.Fatalf("AgentFormat(.claude/agents) = %v, %v", f, ok)
	}
	if _, ok := AgentFormat(".config/opencode/commands"); ok {
		t.Fatalf("expected AgentFormat(.config/opencode/commands) false")
	}

	gotTools := splitTools("Read, Grep,Bash(git diff:*, x)")
	if !slices.Equal(gotTools, []string{"Read", "Grep", "Bash(git diff:*, x)"}) {
		t.Fatalf("splitTools: %v", gotTools)
	}
	d, err := ParseDefinition("---\ntools:\n  - Read\n  - Bash\nname: r\n---\nbody\n")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(d.Tools["tools"], []string{"Read", "Bash"}) || !slices.Equal(d.Keys, []string{"tools", "name"}) {
		t.Fatalf("parsed tools/keys: %+v", d)
	}

	d2, err := ParseDefinition("---\ndescription: Review: the diff\n---\nx")
	if err != nil {
		t.Fatal(err)
	}
	if desc, ok := d2.Description(); !ok || desc != "Review: the diff" {
		t.Fatalf("unquoted colon description: %q, %v", desc, ok)
	}
	d3, err := ParseDefinition("Just a prompt\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(d3.Keys) != 0 || d3.Body != "Just a prompt\n" {
		t.Fatalf("no frontmatter: %+v", d3)
	}
	if _, err := ParseDefinition("---\n- a\n---\n"); err == nil {
		t.Fatalf("expected error for list frontmatter")
	}
	if _, err := ParseDefinition("---\na: [\n---\n"); err == nil {
		t.Fatalf("expected error for broken flow seq")
	}
}

func TestYAMLFrontmatterExtendedBlockScalarsAndMultilinePlain(t *testing.T) {
	frontmatter := `name: multi
description: A long plain scalar
  spanning multiple indented lines
  in frontmatter
literal_keep: |+ # trailing comment
  one
  two

folded_keep: >+ # folded comment
  hello
  world

explicit_indent: |2
    two-space-indented
  base-line
`
	def, err := ParseDefinition("---\n" + frontmatter + "---\nbody text\n")
	if err != nil {
		t.Fatalf("ParseDefinition failed: %v", err)
	}
	if desc, ok := def.Description(); !ok || desc != "A long plain scalar spanning multiple indented lines in frontmatter" {
		t.Fatalf("Description = (%q, %v)", desc, ok)
	}
	m, err := parseYAMLMapping(frontmatter)
	if err != nil {
		t.Fatalf("parseYAMLMapping failed: %v", err)
	}
	if got := m.vals["literal_keep"].str; got != "one\ntwo\n\n" {
		t.Fatalf("literal_keep = %q, want %q", got, "one\ntwo\n\n")
	}
	if got := m.vals["folded_keep"].str; got != "hello world\n\n" {
		t.Fatalf("folded_keep = %q, want %q", got, "hello world\n\n")
	}
	if got := m.vals["explicit_indent"].str; got != "  two-space-indented\nbase-line\n" {
		t.Fatalf("explicit_indent = %q, want %q", got, "  two-space-indented\nbase-line\n")
	}

	foldedEdgeCases := `leading_blank: >

  hello
  world
blank_before_indented: >
  para1

    indented
two_blanks_before_indented: >
  para1


    indented
blank_after_indented: >2
    indented

  para2
mixed: >
  a
  b

    c
    d

  e
`
	em, err := parseYAMLMapping(foldedEdgeCases)
	if err != nil {
		t.Fatalf("parseYAMLMapping(foldedEdgeCases) failed: %v", err)
	}
	for k, want := range map[string]string{
		"leading_blank":              "\nhello world\n",
		"blank_before_indented":      "para1\n\n  indented\n",
		"two_blanks_before_indented": "para1\n\n\n  indented\n",
		"blank_after_indented":       "  indented\n\npara2\n",
		"mixed":                      "a b\n\n  c\n  d\n\ne\n",
	} {
		if got := em.vals[k].str; got != want {
			t.Fatalf("%s = %q, want %q", k, got, want)
		}
	}
}
