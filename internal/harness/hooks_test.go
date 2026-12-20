package harness

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
)

type hookFormatter func(current []byte, desired []ManagedHook) (Change, error)

func testHook(name string, event HookEvent, matcher string, hasMatcher bool, timeout uint32, hasTimeout bool) ManagedHook {
	return ManagedHook{
		Name:       MustSlug(name),
		Event:      event,
		Matcher:    matcher,
		HasMatcher: hasMatcher,
		Script:     "/opt/mixtape/store/hooks/" + name + "/run.sh",
		Timeout:    timeout,
		HasTimeout: hasTimeout,
	}
}

func desiredHooks() []ManagedHook {
	return []ManagedHook{
		testHook("format-on-save", HookPostToolUse, "Edit|Write", true, 30, true),
		testHook("guard", HookPreToolUse, "Bash", true, 20, true),
		testHook("session-note", HookSessionStart, "", false, 0, false),
		testHook("prompt-log", HookUserPrompt, "", false, 5, true),
	}
}

func collectJSONCommands(v *JSONValue, out *[]string) {
	if v == nil {
		return
	}
	switch v.Kind {
	case JSONObject:
		if v.Object == nil {
			return
		}
		for _, m := range v.Object.Members {
			if m.Key == "command" {
				if s, ok := m.Value.AsString(); ok {
					*out = append(*out, s)
				}
			} else {
				collectJSONCommands(m.Value, out)
			}
		}
	case JSONArray:
		for _, item := range v.Array {
			collectJSONCommands(item, out)
		}
	case JSONNull, JSONBool, JSONNumber, JSONString:
	}
}

func jsonCommands(v *JSONValue) []string {
	out := make([]string, 0)
	collectJSONCommands(v, &out)
	return out
}

var claudeUserCommands = []string{
	"bash ~/.claude/hooks/block-force-push.sh",
	"python3 ~/.claude/hooks/no-worktrees.py",
	`npx prettier --write "$CLAUDE_FILE_PATHS"`,
	"echo 'remember the style guide'",
}

func TestHooksGoldenOutputsMatchAndAreIdempotent(t *testing.T) {
	want := desiredHooks()
	cases := []struct {
		name   string
		format hookFormatter
		before string
		after  string
	}{
		{"claude", ClaudeHookSettings, "claude/settings.before.json", "claude/settings.after.json"},
		{"codex", CodexHooks, "codex/hooks.before.json", "codex/hooks.after.json"},
		{"antigravity", AntigravityHooks, "antigravity/hooks.before.json", "antigravity/hooks.after.json"},
		{"gemini", GeminiHookSettings, "gemini/settings.before.json", "gemini/settings.after.json"},
		{"copilot", CopilotHooks, "copilot/mixtape.before.json", "copilot/mixtape.after.json"},
	}
	for _, tc := range cases {
		ch, err := tc.format(readFixtureBytes(t, tc.before), want)
		if err != nil {
			t.Fatalf("case %s: %v", tc.name, err)
		}
		out := requireWrite(t, ch)
		assertGolden(t, tc.after, out)
		again, err := tc.format(out, want)
		if err != nil {
			t.Fatalf("case %s idempotent err: %v", tc.name, err)
		}
		if again.Kind != ChangeUnchanged {
			t.Fatalf("case %s not idempotent: got %v\n%s", tc.name, again.Kind, string(again.Bytes))
		}
	}
}

func TestHooksMissingFileIsCreatedThenRemoved(t *testing.T) {
	want := desiredHooks()
	cases := []struct {
		name   string
		format hookFormatter
	}{
		{"claude", ClaudeHookSettings},
		{"gemini", GeminiHookSettings},
		{"copilot", CopilotHooks},
	}
	for _, tc := range cases {
		ch, err := tc.format(nil, nil)
		if err != nil || ch.Kind != ChangeUnchanged {
			t.Fatalf("case %s empty: ch=%v err=%v", tc.name, ch.Kind, err)
		}
		ch, err = tc.format(nil, want)
		if err != nil {
			t.Fatalf("case %s create err: %v", tc.name, err)
		}
		created := requireWrite(t, ch)
		again, err := tc.format(created, want)
		if err != nil || again.Kind != ChangeUnchanged {
			t.Fatalf("case %s idempotent: ch=%v err=%v", tc.name, again.Kind, err)
		}
		switch tc.name {
		case "gemini":
			if !strings.HasPrefix(string(created), "{\n  \"hooks\": {") {
				t.Fatalf("gemini created unexpected: %s", string(created))
			}
		case "copilot":
			v := mustParseJSON(t, created)
			obj, _ := v.AsObject()
			ver, ok := obj.Get("version").AsUint64()
			if !ok || ver != 1 {
				t.Fatalf("copilot version: %v %v", ver, ok)
			}
		}
		rm, err := tc.format(created, nil)
		if err != nil || rm.Kind != ChangeRemove {
			t.Fatalf("case %s remove: ch=%v err=%v", tc.name, rm.Kind, err)
		}
	}
}

func TestHooksFormatsRefuseFilesTheyCannotRead(t *testing.T) {
	want := desiredHooks()
	claudeCases := []struct {
		name      string
		bytes     []byte
		isJSONErr bool
	}{
		{"claude_truncated", []byte(`{ "hooks": `), true},
		{"claude_array_hooks", []byte(`{ "hooks": [] }`), false},
		{"claude_array_root", []byte(`[]`), false},
	}
	for _, tc := range claudeCases {
		_, err := ClaudeHookSettings(tc.bytes, want)
		var fe *FormatError
		if !errors.As(err, &fe) {
			t.Fatalf("case %s: expected FormatError, got %v", tc.name, err)
		}
		if tc.isJSONErr && fe.Kind != FormatErrInvalidJSON {
			t.Fatalf("case %s: expected InvalidJSON, got %v", tc.name, fe)
		}
		if !tc.isJSONErr && fe.Kind != FormatErrUnexpectedShape {
			t.Fatalf("case %s: expected UnexpectedShape, got %v", tc.name, fe)
		}
	}
	for _, bad := range []string{`{"hooks": []}`, `{"hooks": {"BeforeTool": {}}}`, `{ nope`} {
		if _, err := GeminiHookSettings([]byte(bad), want); err == nil {
			t.Fatalf("gemini expected error for %s", bad)
		}
	}
}

func TestHooksClaudeKeepsEverythingNonMixtape(t *testing.T) {
	before := mustParseJSON(t, readFixtureBytes(t, "claude/settings.before.json"))
	after := mustParseJSON(t, readFixtureBytes(t, "claude/settings.after.json"))
	bObj, _ := before.AsObject()
	aObj, _ := after.AsObject()
	for _, key := range []string{"$schema", "model", "permissions", "env", "statusLine", "theme"} {
		if !bObj.Get(key).Equal(aObj.Get(key)) {
			t.Fatalf("key %s differed", key)
		}
	}
	if !slices.Equal(bObj.Keys(), aObj.Keys()) {
		t.Fatalf("key order changed: %v vs %v", bObj.Keys(), aObj.Keys())
	}
	cmds := jsonCommands(after)
	for _, user := range claudeUserCommands {
		if !slices.Contains(cmds, user) {
			t.Fatalf("missing user command %q", user)
		}
	}
	if containsSubstring(cmds, "mixtape:stray") || containsSubstring(cmds, "mixtape:old-reminder") {
		t.Fatalf("stale mixtape hook remained: %v", cmds)
	}
	hooksObj, _ := aObj.Get("hooks").AsObject()
	if hooksObj.Has("Stop") {
		t.Fatalf("emptied Stop event should be dropped")
	}
}

func TestHooksClaudeRemovesDroppedHookAndKeepsUserHooks(t *testing.T) {
	after := readFixtureBytes(t, "claude/settings.after.json")
	var fewer []ManagedHook
	for _, h := range desiredHooks() {
		if h.Name.String() != "format-on-save" {
			fewer = append(fewer, h)
		}
	}
	ch, err := ClaudeHookSettings(after, fewer)
	if err != nil {
		t.Fatal(err)
	}
	out := mustParseJSON(t, requireWrite(t, ch))
	cmds := jsonCommands(out)
	if containsSubstring(cmds, "mixtape:format-on-save") {
		t.Fatalf("format-on-save should be gone")
	}
	if !containsSubstring(cmds, "mixtape:guard") {
		t.Fatalf("guard should stay")
	}
	for _, user := range claudeUserCommands {
		if !slices.Contains(cmds, user) {
			t.Fatalf("missing user command %q", user)
		}
	}
}

func TestHooksClaudeRemovingAllLeavesUserOnlyAndOnlyMixtapeRemoved(t *testing.T) {
	after := readFixtureBytes(t, "claude/settings.after.json")
	ch, err := ClaudeHookSettings(after, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := mustParseJSON(t, requireWrite(t, ch))
	rawCmds := jsonCommands(out)
	var cmds []string
	for _, c := range rawCmds {
		if !strings.HasPrefix(c, "~") {
			cmds = append(cmds, c)
		}
	}
	slices.Sort(cmds)
	wantUser := slices.Clone(claudeUserCommands)
	slices.Sort(wantUser)
	if !slices.Equal(cmds, wantUser) {
		t.Fatalf("got %v, want %v", cmds, wantUser)
	}

	only := readFixtureBytes(t, "claude/settings.only-mixtape.json")
	rm, err := ClaudeHookSettings(only, nil)
	if err != nil || rm.Kind != ChangeRemove {
		t.Fatalf("only-mixtape remove: ch=%v err=%v", rm.Kind, err)
	}
}

func TestHooksClaudeMovesChangedEventAndKeepsEmptyHooksObject(t *testing.T) {
	after := readFixtureBytes(t, "claude/settings.after.json")
	moved := desiredHooks()
	moved[1].Event = HookPostToolUse
	ch, err := ClaudeHookSettings(after, moved)
	if err != nil {
		t.Fatal(err)
	}
	out := mustParseJSON(t, requireWrite(t, ch))
	obj, _ := out.AsObject()
	hooksObj, _ := obj.Get("hooks").AsObject()
	pre := jsonCommands(hooksObj.Get("PreToolUse"))
	post := jsonCommands(hooksObj.Get("PostToolUse"))
	if containsSubstring(pre, "mixtape:guard") || !containsSubstring(post, "mixtape:guard") {
		t.Fatalf("move failed: pre=%v post=%v", pre, post)
	}

	emptyHooks := []byte("{\n  \"hooks\": {}\n}\n")
	ch2, err := ClaudeHookSettings(emptyHooks, nil)
	if err != nil || ch2.Kind != ChangeUnchanged {
		t.Fatalf("empty hooks object: ch=%v err=%v", ch2.Kind, err)
	}
}

func TestHooksCodexAndAntigravity(t *testing.T) {
	cmds := jsonCommands(mustParseJSON(t, readFixtureBytes(t, "codex/hooks.after.json")))
	if !slices.Contains(cmds, "python3 ~/.codex/hooks/pre_tool_use_policy.py") || containsSubstring(cmds, "mixtape:old-reminder") {
		t.Fatalf("codex after cmds: %v", cmds)
	}

	v := mustParseJSON(t, readFixtureBytes(t, "antigravity/hooks.after.json"))
	obj, _ := v.AsObject()
	wantKeys := []string{
		"lint-checker",
		"mixtape:format-on-save",
		"safety-gate",
		"mixtape:guard",
		"mixtape:session-note",
		"mixtape:prompt-log",
	}
	if !slices.Equal(obj.Keys(), wantKeys) {
		t.Fatalf("antigravity keys: %v vs %v", obj.Keys(), wantKeys)
	}
	pl, okPL := obj.Get("mixtape:prompt-log").AsObject()
	if !okPL {
		t.Fatalf("missing mixtape:prompt-log object")
	}
	preInv, okPI := pl.Get("PreInvocation").AsArray()
	if !okPI || len(preInv) != 1 {
		t.Fatalf("expected flat PreInvocation array of length 1, got %v", pl.Get("PreInvocation"))
	}
	piHandler, okPIH := preInv[0].AsObject()
	if !okPIH || piHandler.Has("matcher") || piHandler.Has("hooks") {
		t.Fatalf("expected flat handler without matcher wrapper, got %v", preInv[0])
	}
	if typ, _ := piHandler.Get("type").AsString(); typ != "command" {
		t.Fatalf("PreInvocation type=%q", typ)
	}
	if cmd, _ := piHandler.Get("command").AsString(); cmd != "/opt/mixtape/store/hooks/prompt-log/run.sh" {
		t.Fatalf("PreInvocation command=%q", cmd)
	}
	if to, _ := piHandler.Get("timeout").AsUint64(); to != 5 {
		t.Fatalf("PreInvocation timeout=%d", to)
	}
	sg, _ := obj.Get("safety-gate").AsObject()
	if en, ok := sg.Get("enabled").AsBool(); !ok || en {
		t.Fatalf("safety-gate.enabled changed")
	}

	ch, err := AntigravityHooks(readFixtureBytes(t, "antigravity/hooks.after.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	rmObj, _ := mustParseJSON(t, requireWrite(t, ch)).AsObject()
	if !slices.Equal(rmObj.Keys(), []string{"lint-checker", "safety-gate"}) {
		t.Fatalf("antigravity remove keys: %v", rmObj.Keys())
	}
}

func importedHook(command string) ManagedHook {
	h := testHook("no-worktrees", HookPreToolUse, "Bash", true, 10, true)
	h.Replaces = command
	h.HasReplaces = true
	return h
}

func TestHooksImportedReplacesIdenticalHandMadeEntry(t *testing.T) {
	before := []byte(`{
  "model": "x",
  "hooks": {
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [
        {"type": "command", "command": "python3 ~/.claude/hooks/no-worktrees.py", "timeout": 10},
        {"type": "command", "command": "bash ~/.claude/hooks/other.sh"}
      ]},
      {"matcher": "Edit", "hooks": [
        {"type": "command", "command": "python3 ~/.claude/hooks/no-worktrees.py", "timeout": 10}
      ]},
      {"matcher": "Bash", "hooks": [
        {"type": "command", "command": "python3 ~/.claude/hooks/no-worktrees.py", "timeout": 30}
      ]}
    ]
  }
}`)
	hook := importedHook("python3 ~/.claude/hooks/no-worktrees.py")
	if got := ReplacedHandlers(before, []ManagedHook{hook}); !slices.Equal(got, []string{"no-worktrees"}) {
		t.Fatalf("ReplacedHandlers = %v", got)
	}
	for _, fn := range []hookFormatter{ClaudeHookSettings, CodexHooks} {
		ch, err := fn(before, []ManagedHook{hook})
		if err != nil {
			t.Fatal(err)
		}
		out := requireWrite(t, ch)
		v := mustParseJSON(t, out)
		obj, _ := v.AsObject()
		hObj, _ := obj.Get("hooks").AsObject()
		groups, _ := hObj.Get("PreToolUse").AsArray()
		if len(groups) != 4 {
			t.Fatalf("expected 4 groups, got %d", len(groups))
		}
		if cmds := jsonCommands(groups[0]); !slices.Equal(cmds, []string{"bash ~/.claude/hooks/other.sh"}) {
			t.Fatalf("group[0] cmds = %v", cmds)
		}
		g1, _ := groups[1].AsObject()
		if m, _ := g1.Get("matcher").AsString(); m != "Edit" {
			t.Fatalf("group[1] matcher = %q", m)
		}
		g2, _ := groups[2].AsObject()
		g2h, okG2 := g2.Get("hooks").AsArray()
		if !okG2 || len(g2h) == 0 {
			t.Fatalf("group[2] missing hooks")
		}
		g2h0, _ := g2h[0].AsObject()
		if tm, _ := g2h0.Get("timeout").AsUint64(); tm != 30 {
			t.Fatalf("group[2] timeout = %d", tm)
		}
		if cmds := jsonCommands(groups[3]); len(cmds) == 0 || !strings.HasSuffix(cmds[0], "# mixtape:no-worktrees") {
			t.Fatalf("group[3] cmds = %v", cmds)
		}
		if again, errA := fn(out, []ManagedHook{hook}); errA != nil || again.Kind != ChangeUnchanged {
			t.Fatalf("idempotent failed: %v %v", again.Kind, errA)
		}
		if left := ReplacedHandlers(out, []ManagedHook{hook}); len(left) != 0 {
			t.Fatalf("leftovers: %v", left)
		}
	}
	plain := hook
	plain.HasReplaces = false
	plain.Replaces = ""
	if got := ReplacedHandlers(before, []ManagedHook{plain}); len(got) != 0 {
		t.Fatalf("plain replaced = %v", got)
	}

	// Emptied group goes.
	single := []byte(`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"python3 ~/.claude/hooks/no-worktrees.py","timeout":10}]}]}}`)
	ch, err := ClaudeHookSettings(single, []ManagedHook{hook})
	if err != nil {
		t.Fatal(err)
	}
	outObj, _ := mustParseJSON(t, requireWrite(t, ch)).AsObject()
	hObj, _ := outObj.Get("hooks").AsObject()
	groups, _ := hObj.Get("PreToolUse").AsArray()
	if len(groups) != 1 {
		t.Fatalf("emptied group check failed: len=%d", len(groups))
	}
	if cmds := jsonCommands(groups[0]); len(cmds) == 0 || !strings.HasSuffix(cmds[0], "# mixtape:no-worktrees") {
		t.Fatalf("emptied group cmds=%v", cmds)
	}
	chPlain, err := ClaudeHookSettings(single, []ManagedHook{plain})
	if err != nil {
		t.Fatal(err)
	}
	pObj, _ := mustParseJSON(t, requireWrite(t, chPlain)).AsObject()
	phObj, _ := pObj.Get("hooks").AsObject()
	pGroups, _ := phObj.Get("PreToolUse").AsArray()
	if len(pGroups) != 2 {
		t.Fatalf("without replaces expected 2 groups, got %d", len(pGroups))
	}
}

func TestHooksGeminiSettingsBehavior(t *testing.T) {
	after := readFixtureBytes(t, "gemini/settings.after.json")
	text := string(after)
	for _, want := range []string{
		"// Set up by hand. Gemini CLI keeps these comments when it saves.",
		`"command": "$HOME/bin/no-force-push.sh", // mine`,
		`"matcher": "replace|write_file"`,
		`"timeout": 30000`,
		`"BeforeAgent"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("gemini after missing %q", want)
		}
	}
	if strings.Contains(text, "old-guard") {
		t.Fatalf("stale old-guard remained")
	}
	if strings.Contains(text, ",\n}") || strings.Contains(text, ",\n  }") || strings.Contains(text, ",\n    ]") {
		t.Fatalf("trailing comma found in gemini output")
	}

	// Remove restores owner hooks.
	ch, err := GeminiHookSettings(after, nil)
	if err != nil {
		t.Fatal(err)
	}
	gone := string(requireWrite(t, ch))
	if !strings.Contains(gone, "no-force-push") || strings.Contains(gone, "mixtape:") || !strings.Contains(gone, `"AfterAgent": []`) || !strings.Contains(gone, "// mine") {
		t.Fatalf("gemini remove unexpected:\n%s", gone)
	}

	// Re-serialized JSON layout stays unchanged.
	val, err := JSONCToValue(text)
	if err != nil {
		t.Fatal(err)
	}
	rewritten := val.EncodePrettyBytes()
	if ch2, err2 := GeminiHookSettings(rewritten, desiredHooks()); err2 != nil || ch2.Kind != ChangeUnchanged {
		t.Fatalf("gemini rewrite unchanged failed: %v %v", ch2.Kind, err2)
	}

	// Takes its handler out of an owner's group.
	shared := []byte("{\n  \"hooks\": {\n    \"BeforeTool\": [\n      {\n        \"hooks\": [\n          {\"type\": \"command\", \"command\": \"mine.sh\"},\n          {\"type\": \"command\", \"command\": \"/x/run.sh # mixtape:guard\"}\n        ]\n      }\n    ]\n  }\n}\n")
	ch3, err := GeminiHookSettings(shared, nil)
	if err != nil {
		t.Fatal(err)
	}
	out3 := string(requireWrite(t, ch3))
	if !strings.Contains(out3, "mine.sh") || strings.Contains(out3, "mixtape:") {
		t.Fatalf("gemini shared group:\n%s", out3)
	}
	if _, errV := JSONCToValue(out3); errV != nil {
		t.Fatalf("invalid jsonc: %v", errV)
	}

	// Keeps hooks.disabled list.
	disabledBefore := []byte("{\n  // Owner disabled one hook by name.\n  \"hooks\": {\n    \"disabled\": [\"catch-all-debug\"]\n  }\n}\n")
	chAdd, err := GeminiHookSettings(disabledBefore, desiredHooks())
	if err != nil {
		t.Fatal(err)
	}
	added := requireWrite(t, chAdd)
	if !strings.Contains(string(added), `"disabled": ["catch-all-debug"]`) || !strings.Contains(string(added), "# mixtape:guard") {
		t.Fatalf("gemini disabled add:\n%s", string(added))
	}
	chBack, err := GeminiHookSettings(added, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(requireWrite(t, chBack), disabledBefore) {
		t.Fatalf("gemini disabled restore mismatch")
	}
}

func TestHooksCopilotKeepsOwnerEntryAndDropsMixtape(t *testing.T) {
	after := readFixtureBytes(t, "copilot/mixtape.after.json")
	v := mustParseJSON(t, after)
	obj, _ := v.AsObject()
	if ver, _ := obj.Get("version").AsUint64(); ver != 1 {
		t.Fatalf("version=%d", ver)
	}
	hObj, _ := obj.Get("hooks").AsObject()
	pre, okPre := hObj.Get("PreToolUse").AsArray()
	if !okPre || len(pre) == 0 {
		t.Fatalf("missing PreToolUse")
	}
	pre0, _ := pre[0].AsObject()
	if m, _ := pre0.Get("matcher").AsString(); m != "Bash" {
		t.Fatalf("matcher=%q", m)
	}
	if ts, _ := pre0.Get("timeoutSec").AsUint64(); ts != 20 {
		t.Fatalf("timeoutSec=%d", ts)
	}
	ss, okSS := hObj.Get("sessionStart").AsArray()
	if !okSS || len(ss) == 0 {
		t.Fatalf("missing sessionStart")
	}
	ss0, _ := ss[0].AsObject()
	if b, _ := ss0.Get("bash").AsString(); b != "echo added by hand" {
		t.Fatalf("bash=%q", b)
	}
	if containsSubstring(jsonCommands(v), "old-guard") {
		t.Fatalf("old-guard remained")
	}

	ch, err := CopilotHooks(after, nil)
	if err != nil {
		t.Fatal(err)
	}
	keptObj, _ := mustParseJSON(t, requireWrite(t, ch)).AsObject()
	khObj, _ := keptObj.Get("hooks").AsObject()
	if khObj.Has("PreToolUse") || !khObj.Has("sessionStart") {
		t.Fatalf("copilot remove failed")
	}
}

func TestHooksAntigravityAndGeminiReplacesGolden(t *testing.T) {
	// Antigravity replaces golden.
	agBefore := readFixtureBytes(t, "antigravity/hooks.replaces.before.json")
	agGuard := testHook("guard", HookPreToolUse, "", false, 0, false)
	agGuard.Replaces, agGuard.HasReplaces = "python3 ~/.gemini/hooks/guard.py", true
	agFmt := testHook("fmt", HookPostToolUse, "", false, 15, true)
	agFmt.Replaces, agFmt.HasReplaces = "bash ~/.gemini/hooks/fmt.sh", true
	agLint := testHook("lint", HookPostToolUse, "run_command", true, 10, true)
	agLint.Replaces, agLint.HasReplaces = "./scripts/lint.sh", true
	agWant := []ManagedHook{agGuard, agFmt, agLint}

	if got := ReplacedAntigravityHandlers(agBefore, agWant); !slices.Equal(got, []string{"guard", "fmt", "lint"}) {
		t.Fatalf("ReplacedAntigravityHandlers = %v", got)
	}
	ch, err := AntigravityHooks(agBefore, agWant)
	if err != nil {
		t.Fatal(err)
	}
	agOut := requireWrite(t, ch)
	assertGolden(t, "antigravity/hooks.replaces.after.json", agOut)
	if again, errA := AntigravityHooks(agOut, agWant); errA != nil || again.Kind != ChangeUnchanged {
		t.Fatalf("antigravity replaces not idempotent: %v %v", again.Kind, errA)
	}
	if left := ReplacedAntigravityHandlers(agOut, agWant); len(left) != 0 {
		t.Fatalf("antigravity leftovers: %v", left)
	}

	// UserPrompt maps to flat-array PreInvocation in Antigravity, replacing legacy
	// pre_user_prompt / PreInvocation hand-edited entries while preserving other hand edits.
	upBefore := []byte("{\n  \"keep-hand\": {\n    \"PreInvocation\": [\n      {\n        \"type\": \"command\",\n        \"command\": \"echo keep-me\"\n      }\n    ]\n  },\n  \"pre_user_prompt\": [\n    {\n      \"command\": \"python3 ~/.gemini/hooks/prompt.py\"\n    }\n  ]\n}\n")
	upHook := testHook("prompt-log", HookUserPrompt, "", false, 0, false)
	upHook.Replaces, upHook.HasReplaces = "python3 ~/.gemini/hooks/prompt.py", true
	if got := ReplacedAntigravityHandlers(upBefore, []ManagedHook{upHook}); !slices.Equal(got, []string{"prompt-log"}) {
		t.Fatalf("expected prompt-log replaced for user-prompt, got %v", got)
	}
	chUP, errUP := AntigravityHooks(upBefore, []ManagedHook{upHook})
	if errUP != nil {
		t.Fatal(errUP)
	}
	upOut := requireWrite(t, chUP)
	upObj, _ := mustParseJSON(t, upOut).AsObject()
	if !slices.Equal(upObj.Keys(), []string{"keep-hand", "mixtape:prompt-log"}) {
		t.Fatalf("unexpected keys after user-prompt replace: %v", upObj.Keys())
	}
	plObj, _ := upObj.Get("mixtape:prompt-log").AsObject()
	plArr, okPLArr := plObj.Get("PreInvocation").AsArray()
	if !okPLArr || len(plArr) != 1 {
		t.Fatalf("expected flat PreInvocation array, got %v", plObj.Get("PreInvocation"))
	}
	plH, _ := plArr[0].AsObject()
	if plH.Has("matcher") || plH.Has("hooks") {
		t.Fatalf("expected flat handler without matcher wrapper")
	}
	if cmd, _ := plH.Get("command").AsString(); cmd != "/opt/mixtape/store/hooks/prompt-log/run.sh" {
		t.Fatalf("unexpected PreInvocation command: %q", cmd)
	}
	if againUP, errA := AntigravityHooks(upOut, []ManagedHook{upHook}); errA != nil || againUP.Kind != ChangeUnchanged {
		t.Fatalf("antigravity user-prompt not idempotent: %v %v", againUP.Kind, errA)
	}
	if leftUP := ReplacedAntigravityHandlers(upOut, []ManagedHook{upHook}); len(leftUP) != 0 {
		t.Fatalf("antigravity user-prompt leftovers: %v", leftUP)
	}
	// Removing the managed user-prompt hook leaves hand-edited PreInvocation intact.
	chUPRm, errUPRm := AntigravityHooks(upOut, nil)
	if errUPRm != nil {
		t.Fatal(errUPRm)
	}
	upRmObj, _ := mustParseJSON(t, requireWrite(t, chUPRm)).AsObject()
	if !slices.Equal(upRmObj.Keys(), []string{"keep-hand"}) {
		t.Fatalf("unexpected keys after user-prompt remove: %v", upRmObj.Keys())
	}

	// Replacing a named PreInvocation hook also matches PreInvocation event name.
	upNamedBefore := []byte("{\n  \"custom-prompt\": {\n    \"PreInvocation\": [\n      {\n        \"type\": \"command\",\n        \"command\": \"python3 ~/.gemini/hooks/prompt.py\",\n        \"timeout\": 5\n      }\n    ]\n  }\n}\n")
	upNamedHook := testHook("prompt-log", HookUserPrompt, "", false, 5, true)
	upNamedHook.Replaces, upNamedHook.HasReplaces = "python3 ~/.gemini/hooks/prompt.py", true
	if got := ReplacedAntigravityHandlers(upNamedBefore, []ManagedHook{upNamedHook}); !slices.Equal(got, []string{"prompt-log"}) {
		t.Fatalf("expected prompt-log replaced for named PreInvocation, got %v", got)
	}

	// Gemini replaces golden.
	gmBefore := readFixtureBytes(t, "gemini/settings.replaces.before.json")
	gmHook := testHook("no-force-push", HookPreToolUse, "run_shell_command", true, 5, true)
	gmHook.Replaces, gmHook.HasReplaces = "$HOME/bin/no-force-push.sh", true
	gmWant := []ManagedHook{gmHook}

	if got := ReplacedGeminiHandlers(gmBefore, gmWant); !slices.Equal(got, []string{"no-force-push"}) {
		t.Fatalf("ReplacedGeminiHandlers = %v", got)
	}
	chG, err := GeminiHookSettings(gmBefore, gmWant)
	if err != nil {
		t.Fatal(err)
	}
	gmOut := requireWrite(t, chG)
	assertGolden(t, "gemini/settings.replaces.after.json", gmOut)
	if again, errA := GeminiHookSettings(gmOut, gmWant); errA != nil || again.Kind != ChangeUnchanged {
		t.Fatalf("gemini replaces not idempotent: %v %v", again.Kind, errA)
	}
	if left := ReplacedGeminiHandlers(gmOut, gmWant); len(left) != 0 {
		t.Fatalf("gemini leftovers: %v", left)
	}

	// Claude tool name translated to Gemini matches too.
	gmHookClaude := testHook("no-force-push", HookPreToolUse, "Bash", true, 5, true)
	gmHookClaude.Replaces, gmHookClaude.HasReplaces = "$HOME/bin/no-force-push.sh", true
	if got := ReplacedGeminiHandlers(gmBefore, []ManagedHook{gmHookClaude}); !slices.Equal(got, []string{"no-force-push"}) {
		t.Fatalf("ReplacedGeminiHandlers (Bash) = %v", got)
	}
	chGC, err := GeminiHookSettings(gmBefore, []ManagedHook{gmHookClaude})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(requireWrite(t, chGC), readFixtureBytes(t, "gemini/settings.replaces.after.json")) {
		t.Fatalf("gemini Bash translation output mismatch")
	}

	// Raw Claude tool matchers in Gemini settings.
	rawBefore := []byte("{\n  \"hooks\": {\n    \"BeforeTool\": [\n      {\n        \"matcher\": \"Bash\",\n        \"hooks\": [{\"type\": \"command\", \"command\": \"$HOME/bin/guard-bash.sh\", \"timeout\": 5000}]\n      }\n    ],\n    \"AfterTool\": [\n      {\n        \"matcher\": \"Write\",\n        \"hooks\": [{\"type\": \"command\", \"command\": \"$HOME/bin/fmt-write.sh\", \"timeout\": 10000}]\n      }\n    ]\n  }\n}\n")
	gb := testHook("guard-bash", HookPreToolUse, "Bash", true, 5, true)
	gb.Replaces, gb.HasReplaces = "$HOME/bin/guard-bash.sh", true
	fw := testHook("fmt-write", HookPostToolUse, "Write", true, 10, true)
	fw.Replaces, fw.HasReplaces = "$HOME/bin/fmt-write.sh", true
	rawWant := []ManagedHook{gb, fw}
	if got := ReplacedGeminiHandlers(rawBefore, rawWant); !slices.Equal(got, []string{"guard-bash", "fmt-write"}) {
		t.Fatalf("raw replaced = %v", got)
	}
	chRaw, err := GeminiHookSettings(rawBefore, rawWant)
	if err != nil {
		t.Fatal(err)
	}
	rawOut := requireWrite(t, chRaw)
	rawText := string(rawOut)
	if strings.Contains(rawText, "$HOME/bin/guard-bash.sh") || strings.Contains(rawText, "$HOME/bin/fmt-write.sh") ||
		!strings.Contains(rawText, `"matcher": "run_shell_command"`) || !strings.Contains(rawText, `"matcher": "write_file"`) {
		t.Fatalf("raw gemini replaces unexpected:\n%s", rawText)
	}
	if again, errA := GeminiHookSettings(rawOut, rawWant); errA != nil || again.Kind != ChangeUnchanged {
		t.Fatalf("raw gemini not idempotent")
	}
}

func TestHooksTimeoutEdgeCasesAndAntigravityMalformed(t *testing.T) {
	// Gemini timeout edge cases.
	gmBefore := fmt.Sprintf(`{
  "hooks": {
    "BeforeTool": [
      {
        "matcher": "run_shell_command",
        "hooks": [
          {"type": "command", "command": "cmd-zero", "timeout": 0},
          {"type": "command", "command": "cmd-subsec", "timeout": 500},
          {"type": "command", "command": "cmd-neg", "timeout": -5000},
          {"type": "command", "command": "cmd-float", "timeout": 5000.0},
          {"type": "command", "command": "cmd-str", "timeout": "5000"},
          {"type": "command", "command": "cmd-null", "timeout": null},
          {"type": "command", "command": "cmd-max", "timeout": %d}
        ]
      }
    ]
  }
}
`, uint64(math.MaxUint64))

	mk := func(name, cmd string, timeout uint32, hasT bool) ManagedHook {
		h := testHook(name, HookPreToolUse, "Bash", true, timeout, hasT)
		h.Replaces, h.HasReplaces = cmd, true
		return h
	}
	valid := []ManagedHook{
		mk("zero", "cmd-zero", 0, false),
		mk("subsec", "cmd-subsec", 1, true),
		mk("max", "cmd-max", 0, false),
	}
	if got := ReplacedGeminiHandlers([]byte(gmBefore), valid); !slices.Equal(got, []string{"zero", "subsec", "max"}) {
		t.Fatalf("gemini valid timeouts = %v", got)
	}
	wrongSubsec := []ManagedHook{
		mk("subsec-none", "cmd-subsec", 0, false),
		mk("subsec-two", "cmd-subsec", 2, true),
	}
	if got := ReplacedGeminiHandlers([]byte(gmBefore), wrongSubsec); len(got) != 0 {
		t.Fatalf("wrongSubsec = %v", got)
	}
	nonU64 := []ManagedHook{
		mk("neg-none", "cmd-neg", 0, false),
		mk("float-none", "cmd-float", 0, false),
		mk("float-five", "cmd-float", 5, true),
		mk("str-none", "cmd-str", 0, false),
		mk("str-five", "cmd-str", 5, true),
		mk("null-none", "cmd-null", 0, false),
	}
	if got := ReplacedGeminiHandlers([]byte(gmBefore), nonU64); len(got) != 0 {
		t.Fatalf("nonU64 = %v", got)
	}
	all := append(slices.Clone(valid), nonU64...)
	ch, err := GeminiHookSettings([]byte(gmBefore), all)
	if err != nil {
		t.Fatal(err)
	}
	out := requireWrite(t, ch)
	text := string(out)
	for _, rm := range []string{"cmd-zero", "cmd-subsec", "cmd-max"} {
		if strings.Contains(text, rm) {
			t.Fatalf("%s should be removed", rm)
		}
	}
	for _, kept := range []string{"cmd-neg", "cmd-float", "cmd-str", "cmd-null"} {
		if !strings.Contains(text, kept) {
			t.Fatalf("%s should stay", kept)
		}
	}
	if again, errA := GeminiHookSettings(out, all); errA != nil || again.Kind != ChangeUnchanged {
		t.Fatalf("gemini edge cases not idempotent")
	}

	// Antigravity timeout edge cases.
	overU32 := uint64(math.MaxUint32) + 1
	agBefore := fmt.Sprintf(`{
  "pre_run_command": [
    {"command": "ag-zero", "timeout": 0},
    {"command": "ag-over", "timeout": %d},
    {"command": "ag-max", "timeoutSec": %d},
    {"command": "ag-neg", "timeout": -10},
    {"command": "ag-float", "timeout": 10.0},
    {"command": "ag-str", "timeout": "10"},
    {"command": "ag-null", "timeout": null},
    {"command": "ag-sec-neg", "timeoutSec": -5},
    {"command": "ag-sec-str", "timeoutSec": "5"}
  ]
}
`, overU32, uint64(math.MaxUint64))

	agNames := []string{"ag-zero", "ag-over", "ag-max", "ag-neg", "ag-float", "ag-str", "ag-null", "ag-sec-neg", "ag-sec-str"}
	agWant := make([]ManagedHook, len(agNames))
	for i, n := range agNames {
		h := testHook(n, HookPreToolUse, "", false, 0, false)
		h.Replaces, h.HasReplaces = n, true
		agWant[i] = h
	}
	if got := ReplacedAntigravityHandlers([]byte(agBefore), agWant); !slices.Equal(got, []string{"ag-zero", "ag-over", "ag-max"}) {
		t.Fatalf("ag timeout replaced = %v", got)
	}
	chAG, err := AntigravityHooks([]byte(agBefore), agWant)
	if err != nil {
		t.Fatal(err)
	}
	agOut := requireWrite(t, chAG)
	agObj, _ := mustParseJSON(t, agOut).AsObject()
	preArr, _ := agObj.Get("pre_run_command").AsArray()
	var remaining []string
	for _, e := range preArr {
		eo, _ := e.AsObject()
		if s, ok := eo.Get("command").AsString(); ok {
			remaining = append(remaining, s)
		}
	}
	if !slices.Equal(remaining, []string{"ag-neg", "ag-float", "ag-str", "ag-null", "ag-sec-neg", "ag-sec-str"}) {
		t.Fatalf("ag remaining = %v", remaining)
	}
	if again, errA := AntigravityHooks(agOut, agWant); errA != nil || again.Kind != ChangeUnchanged {
		t.Fatalf("ag edge cases not idempotent")
	}

	// Nested hooks and malformed shapes.
	nested := []byte(`{
  "hooks": {
    "pre_run_command": [
      42,
      "not-an-object",
      null,
      {"type": 123, "command": "python3 ~/guard.py"},
      {"type": true, "command": "python3 ~/guard.py"},
      {"command": "python3 ~/guard.py"}
    ],
    "post_write_code": [
      {"command": "echo keep-post"}
    ]
  }
}
`)
	guard := testHook("guard", HookPreToolUse, "", false, 0, false)
	guard.Replaces, guard.HasReplaces = "python3 ~/guard.py", true
	if got := ReplacedAntigravityHandlers(nested, []ManagedHook{guard}); !slices.Equal(got, []string{"guard"}) {
		t.Fatalf("nested replaced = %v", got)
	}
	chN, err := AntigravityHooks(nested, []ManagedHook{guard})
	if err != nil {
		t.Fatal(err)
	}
	nOut := requireWrite(t, chN)
	nObj, _ := mustParseJSON(t, nOut).AsObject()
	nhObj, _ := nObj.Get("hooks").AsObject()
	nPre, _ := nhObj.Get("pre_run_command").AsArray()
	if len(nPre) != 5 {
		t.Fatalf("expected 5 malformed entries kept, got %d", len(nPre))
	}
	if !nObj.Has("mixtape:guard") {
		t.Fatalf("expected mixtape:guard")
	}
	if again, errA := AntigravityHooks(nOut, []ManagedHook{guard}); errA != nil || again.Kind != ChangeUnchanged {
		t.Fatalf("nested not idempotent")
	}

	nestedOnly := []byte(`{"hooks":{"pre_run_command":[{"command":"python3 ~/guard.py"}]}}`)
	chNO, err := AntigravityHooks(nestedOnly, []ManagedHook{guard})
	if err != nil {
		t.Fatal(err)
	}
	noObj, _ := mustParseJSON(t, requireWrite(t, chNO)).AsObject()
	if noObj.Has("hooks") || !noObj.Has("mixtape:guard") {
		t.Fatalf("nestedOnly unexpected")
	}

	_, errArr := AntigravityHooks([]byte("[]"), []ManagedHook{guard})
	var fe *FormatError
	if !errors.As(errArr, &fe) || fe.Kind != FormatErrUnexpectedShape {
		t.Fatalf("expected UnexpectedShape for array root, got %v", errArr)
	}
	if got := ReplacedAntigravityHandlers([]byte("[]"), []ManagedHook{guard}); len(got) != 0 {
		t.Fatalf("expected empty replaced for array root")
	}
}

func TestHooksUnitHelpers(t *testing.T) {
	h := ManagedHook{Name: MustSlug("guard"), Event: HookPreToolUse, Script: "/opt/mixtape/hooks/guard/run.sh"}
	cmd := HookCommandFor(h)
	if cmd != "/opt/mixtape/hooks/guard/run.sh # mixtape:guard" {
		t.Fatalf("cmd = %q", cmd)
	}
	if name, ok := HookManagedName(cmd); !ok || name != "guard" {
		t.Fatalf("managed name = %q %v", name, ok)
	}

	hOdd := ManagedHook{Name: MustSlug("guard"), Event: HookPreToolUse, Script: "/opt/my hooks/it's.sh"}
	cmdOdd := HookCommandFor(hOdd)
	if cmdOdd != `'/opt/my hooks/it'\''s.sh' # mixtape:guard` {
		t.Fatalf("odd cmd = %q", cmdOdd)
	}
	if name, ok := HookManagedName(cmdOdd); !ok || name != "guard" {
		t.Fatalf("odd managed name = %q %v", name, ok)
	}

	for _, userCmd := range []string{
		"bash ~/.claude/hooks/guard.sh",
		"echo hi # mixtape:",
		"echo hi # mixtape:Not A Slug",
		"echo hi #mixtape:guard",
	} {
		if _, ok := HookManagedName(userCmd); ok {
			t.Fatalf("user command wrongly matched: %q", userCmd)
		}
	}

	// Gemini matcher unit cases.
	matcherCases := [][2]string{
		{"Bash", "run_shell_command"},
		{"Edit|Write", "replace|write_file"},
		{"mcp__.*", "mcp__.*"},
		{"Bashful|LSP", "Bashful|LSP"},
		{"Grep|LS", "grep_search|list_directory"},
		{"Read.*", "read_file.*"},
	}
	for _, mc := range matcherCases {
		if got := GeminiMatcher(mc[0]); got != mc[1] {
			t.Fatalf("GeminiMatcher(%q) = %q, want %q", mc[0], got, mc[1])
		}
	}
}
