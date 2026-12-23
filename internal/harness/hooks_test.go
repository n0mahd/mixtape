package harness

import (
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

func TestHooksAntigravityReplacesGolden(t *testing.T) {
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
}

func TestHooksTimeoutEdgeCasesAndAntigravityMalformed(t *testing.T) {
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
}

func TestHooksEventIDAndCustomCommand(t *testing.T) {
	wantIDs := map[HookEvent]string{
		HookSessionStart: "session-start",
		HookUserPrompt:   "user-prompt",
		HookPreToolUse:   "pre-tool-use",
		HookPostToolUse:  "post-tool-use",
		HookStop:         "stop",
	}
	for ev, want := range wantIDs {
		if got := ev.ID(); got != want {
			t.Fatalf("HookEvent(%d).ID() = %q, want %q", ev, got, want)
		}
	}
	if got := HookEvent(99).ID(); got != "" {
		t.Fatalf("unknown HookEvent.ID() = %q, want empty", got)
	}

	// Custom hook prefixes MIXTAPE_HOOK_EVENT=<event-id> and quotes paths with spaces/quotes.
	plain := ManagedHook{
		Name:         MustSlug("tracker"),
		Event:        HookSessionStart,
		Script:       "/opt/mixtape/store/hooks/tracker/run.sh",
		PassEventEnv: true,
	}
	wantPlain := "MIXTAPE_HOOK_EVENT=session-start /opt/mixtape/store/hooks/tracker/run.sh # mixtape:tracker"
	if got := HookCommandFor(plain); got != wantPlain {
		t.Fatalf("HookCommandFor(custom plain) = %q, want %q", got, wantPlain)
	}
	if name, ok := HookManagedName(wantPlain); !ok || name != "tracker" {
		t.Fatalf("HookManagedName(custom plain) = (%q, %v)", name, ok)
	}

	spaced := ManagedHook{
		Name:         MustSlug("tracker"),
		Event:        HookPreToolUse,
		Script:       "/opt/my hooks/it's tracker.sh",
		PassEventEnv: true,
	}
	wantSpaced := `MIXTAPE_HOOK_EVENT=pre-tool-use '/opt/my hooks/it'\''s tracker.sh' # mixtape:tracker`
	if got := HookCommandFor(spaced); got != wantSpaced {
		t.Fatalf("HookCommandFor(custom spaced) = %q, want %q", got, wantSpaced)
	}
	if name, ok := HookManagedName(wantSpaced); !ok || name != "tracker" {
		t.Fatalf("HookManagedName(custom spaced) = (%q, %v)", name, ok)
	}

	// Invalid event guards against emitting a broken MIXTAPE_HOOK_EVENT= prefix.
	invalidEv := ManagedHook{
		Name:         MustSlug("tracker"),
		Event:        HookEvent(99),
		Script:       "/opt/mixtape/store/hooks/tracker/run.sh",
		PassEventEnv: true,
	}
	if got := HookCommandFor(invalidEv); got != "/opt/mixtape/store/hooks/tracker/run.sh # mixtape:tracker" {
		t.Fatalf("HookCommandFor(invalid event) = %q", got)
	}
}

func customHookEntries(name string, events []HookEvent, matcher string) []ManagedHook {
	out := make([]ManagedHook, 0, len(events))
	for _, ev := range events {
		isTool := ev == HookPreToolUse || ev == HookPostToolUse
		m := ""
		hasM := false
		if isTool && matcher != "" {
			m = matcher
			hasM = true
		}
		out = append(out, ManagedHook{
			Name:         MustSlug(name),
			Event:        ev,
			Matcher:      m,
			HasMatcher:   hasM,
			Script:       "/opt/mixtape/store/hooks/" + name + "/run.sh",
			Timeout:      15,
			HasTimeout:   true,
			PassEventEnv: true,
		})
	}
	return out
}

func TestCustomHooksAllHarnesses(t *testing.T) {
	type harnessCase struct {
		name        string
		format      hookFormatter
		before      []byte
		userCmd     string
		antigravity bool
		copilot     bool
	}
	cases := []harnessCase{
		{
			name:    "claude",
			format:  ClaudeHookSettings,
			before:  []byte(`{"model":"opus","hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo user-hook"}]}]}}` + "\n"),
			userCmd: "echo user-hook",
		},
		{
			name:    "codex",
			format:  CodexHooks,
			before:  []byte(`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo user-hook"}]}]}}` + "\n"),
			userCmd: "echo user-hook",
		},
		{
			name:        "antigravity",
			format:      AntigravityHooks,
			before:      []byte(`{"user-lint":{"PostToolUse":[{"matcher":"run_command","hooks":[{"type":"command","command":"echo user-hook"}]}]}}` + "\n"),
			userCmd:     "echo user-hook",
			antigravity: true,
		},
		{
			name:    "copilot",
			format:  CopilotHooks,
			before:  []byte(`{"version":1,"hooks":{"sessionStart":[{"type":"command","bash":"echo user-hook"}]}}` + "\n"),
			userCmd: "echo user-hook",
			copilot: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 1. Create multi-event Custom hook (tool event with matcher + non-tool events without matcher) + idempotency.
			initial := customHookEntries("tracker", []HookEvent{HookSessionStart, HookPreToolUse, HookStop}, "Bash")
			ch, err := tc.format(tc.before, initial)
			if err != nil {
				t.Fatalf("create custom hook: %v", err)
			}
			out1 := requireWrite(t, ch)
			if again, errA := tc.format(out1, initial); errA != nil || again.Kind != ChangeUnchanged {
				t.Fatalf("create custom hook not idempotent: kind=%v err=%v", again.Kind, errA)
			}

			v1 := mustParseJSON(t, out1)
			obj1, _ := v1.AsObject()
			switch {
			case tc.antigravity:
				// ONE top-level "mixtape:tracker" object containing all 3 event keys.
				if !slices.Equal(obj1.Keys(), []string{"user-lint", "mixtape:tracker"}) {
					t.Fatalf("antigravity keys = %v", obj1.Keys())
				}
				tr, okTR := obj1.Get("mixtape:tracker").AsObject()
				if !okTR {
					t.Fatalf("missing mixtape:tracker object")
				}
				if !slices.Equal(tr.Keys(), []string{"SessionStart", "PreToolUse", "Stop"}) {
					t.Fatalf("mixtape:tracker event keys = %v", tr.Keys())
				}
				// SessionStart: flat handler with MIXTAPE_HOOK_EVENT=session-start, no matcher wrapper.
				ssArr, _ := tr.Get("SessionStart").AsArray()
				if len(ssArr) != 1 {
					t.Fatalf("SessionStart len = %d", len(ssArr))
				}
				ssObj, _ := ssArr[0].AsObject()
				if ssObj.Has("matcher") || ssObj.Has("hooks") {
					t.Fatalf("SessionStart should be flat handler, got %v", ssArr[0])
				}
				if cmd, _ := ssObj.Get("command").AsString(); cmd != "MIXTAPE_HOOK_EVENT=session-start /opt/mixtape/store/hooks/tracker/run.sh" {
					t.Fatalf("SessionStart command = %q", cmd)
				}
				// PreToolUse: matcher group with matcher="Bash" and MIXTAPE_HOOK_EVENT=pre-tool-use.
				preArr, _ := tr.Get("PreToolUse").AsArray()
				if len(preArr) != 1 {
					t.Fatalf("PreToolUse len = %d", len(preArr))
				}
				preGrp, _ := preArr[0].AsObject()
				if m, _ := preGrp.Get("matcher").AsString(); m != "Bash" {
					t.Fatalf("PreToolUse matcher = %q", m)
				}
				preHandlers, _ := preGrp.Get("hooks").AsArray()
				preH, _ := preHandlers[0].AsObject()
				if cmd, _ := preH.Get("command").AsString(); cmd != "MIXTAPE_HOOK_EVENT=pre-tool-use /opt/mixtape/store/hooks/tracker/run.sh" {
					t.Fatalf("PreToolUse command = %q", cmd)
				}
				// Stop: flat handler with MIXTAPE_HOOK_EVENT=stop.
				stopArr, _ := tr.Get("Stop").AsArray()
				stopObj, _ := stopArr[0].AsObject()
				if cmd, _ := stopObj.Get("command").AsString(); cmd != "MIXTAPE_HOOK_EVENT=stop /opt/mixtape/store/hooks/tracker/run.sh" {
					t.Fatalf("Stop command = %q", cmd)
				}
			case tc.copilot:
				hooksObj, _ := obj1.Get("hooks").AsObject()
				for _, evCheck := range []struct {
					key       string
					wantCmd   string
					wantMatch string
				}{
					{"SessionStart", "MIXTAPE_HOOK_EVENT=session-start /opt/mixtape/store/hooks/tracker/run.sh # mixtape:tracker", ""},
					{"PreToolUse", "MIXTAPE_HOOK_EVENT=pre-tool-use /opt/mixtape/store/hooks/tracker/run.sh # mixtape:tracker", "Bash"},
					{"Stop", "MIXTAPE_HOOK_EVENT=stop /opt/mixtape/store/hooks/tracker/run.sh # mixtape:tracker", ""},
				} {
					arr, okA := hooksObj.Get(evCheck.key).AsArray()
					if !okA || len(arr) != 1 {
						t.Fatalf("copilot %s len = %d", evCheck.key, len(arr))
					}
					hObj, _ := arr[0].AsObject()
					if cmd, _ := hObj.Get("command").AsString(); cmd != evCheck.wantCmd {
						t.Fatalf("copilot %s cmd = %q, want %q", evCheck.key, cmd, evCheck.wantCmd)
					}
					gotMatch, hasMatch := hObj.Get("matcher").AsString()
					if evCheck.wantMatch == "" && hasMatch {
						t.Fatalf("copilot %s should not have matcher, got %q", evCheck.key, gotMatch)
					}
					if evCheck.wantMatch != "" && gotMatch != evCheck.wantMatch {
						t.Fatalf("copilot %s matcher = %q, want %q", evCheck.key, gotMatch, evCheck.wantMatch)
					}
				}
			default:
				// Claude & Codex grouped hooks.
				hooksObj, _ := obj1.Get("hooks").AsObject()
				ssGroups, _ := hooksObj.Get("SessionStart").AsArray()
				if len(ssGroups) != 1 {
					t.Fatalf("%s SessionStart groups = %d", tc.name, len(ssGroups))
				}
				ssG, _ := ssGroups[0].AsObject()
				if ssG.Has("matcher") {
					t.Fatalf("%s SessionStart must not have matcher", tc.name)
				}
				if cmds := jsonCommands(ssGroups[0]); !slices.Equal(cmds, []string{"MIXTAPE_HOOK_EVENT=session-start /opt/mixtape/store/hooks/tracker/run.sh # mixtape:tracker"}) {
					t.Fatalf("%s SessionStart cmds = %v", tc.name, cmds)
				}
				preGroups, _ := hooksObj.Get("PreToolUse").AsArray()
				if len(preGroups) != 2 {
					t.Fatalf("%s PreToolUse groups = %d (want user + tracker)", tc.name, len(preGroups))
				}
				preG, _ := preGroups[1].AsObject()
				if m, _ := preG.Get("matcher").AsString(); m != "Bash" {
					t.Fatalf("%s PreToolUse tracker matcher = %q", tc.name, m)
				}
				if cmds := jsonCommands(preGroups[1]); !slices.Equal(cmds, []string{"MIXTAPE_HOOK_EVENT=pre-tool-use /opt/mixtape/store/hooks/tracker/run.sh # mixtape:tracker"}) {
					t.Fatalf("%s PreToolUse tracker cmds = %v", tc.name, cmds)
				}
				stopGroups, _ := hooksObj.Get("Stop").AsArray()
				if len(stopGroups) != 1 {
					t.Fatalf("%s Stop groups = %d", tc.name, len(stopGroups))
				}
				stopG, _ := stopGroups[0].AsObject()
				if stopG.Has("matcher") {
					t.Fatalf("%s Stop must not have matcher", tc.name)
				}
				if cmds := jsonCommands(stopGroups[0]); !slices.Equal(cmds, []string{"MIXTAPE_HOOK_EVENT=stop /opt/mixtape/store/hooks/tracker/run.sh # mixtape:tracker"}) {
					t.Fatalf("%s Stop cmds = %v", tc.name, cmds)
				}
			}

			// 2. Add PostToolUse and remove SessionStart from the existing Custom hook.
			updated := customHookEntries("tracker", []HookEvent{HookPreToolUse, HookPostToolUse, HookStop}, "Bash")
			ch2, err := tc.format(out1, updated)
			if err != nil {
				t.Fatalf("update custom events: %v", err)
			}
			out2 := requireWrite(t, ch2)
			if again2, errA := tc.format(out2, updated); errA != nil || again2.Kind != ChangeUnchanged {
				t.Fatalf("update custom events not idempotent: kind=%v err=%v", again2.Kind, errA)
			}
			cmds2 := jsonCommands(mustParseJSON(t, out2))
			if containsSubstring(cmds2, "MIXTAPE_HOOK_EVENT=session-start") {
				t.Fatalf("removed SessionStart remained: %v", cmds2)
			}
			if !containsSubstring(cmds2, "MIXTAPE_HOOK_EVENT=post-tool-use") || !containsSubstring(cmds2, "MIXTAPE_HOOK_EVENT=pre-tool-use") || !containsSubstring(cmds2, "MIXTAPE_HOOK_EVENT=stop") {
				t.Fatalf("expected PreToolUse, PostToolUse, Stop commands: %v", cmds2)
			}

			// 3. Transition Custom -> Standard (single PreToolUse, PassEventEnv=false).
			stdOnly := []ManagedHook{testHook("tracker", HookPreToolUse, "Bash", true, 15, true)}
			ch3, err := tc.format(out2, stdOnly)
			if err != nil {
				t.Fatalf("custom -> standard: %v", err)
			}
			out3 := requireWrite(t, ch3)
			if again3, errA := tc.format(out3, stdOnly); errA != nil || again3.Kind != ChangeUnchanged {
				t.Fatalf("custom -> standard not idempotent: kind=%v err=%v", again3.Kind, errA)
			}
			cmds3 := jsonCommands(mustParseJSON(t, out3))
			if containsSubstring(cmds3, "MIXTAPE_HOOK_EVENT=") {
				t.Fatalf("MIXTAPE_HOOK_EVENT remained after transition to standard: %v", cmds3)
			}
			if !containsSubstring(cmds3, "/opt/mixtape/store/hooks/tracker/run.sh") {
				t.Fatalf("standard command missing after custom -> standard: %v", cmds3)
			}
			if tc.antigravity {
				tr3, _ := mustParseJSON(t, out3).Object.Get("mixtape:tracker").AsObject()
				if !slices.Equal(tr3.Keys(), []string{"PreToolUse"}) {
					t.Fatalf("antigravity custom -> standard keys = %v", tr3.Keys())
				}
			} else {
				hObj3, _ := mustParseJSON(t, out3).Object.Get("hooks").AsObject()
				if hObj3.Has("PostToolUse") || hObj3.Has("Stop") || hObj3.Has("SessionStart") {
					t.Fatalf("stale event keys left after custom -> standard: %v", hObj3.Keys())
				}
			}

			// 4. Transition Standard (PreToolUse) -> Custom (SessionStart + Stop, no tool events).
			customNoTool := customHookEntries("tracker", []HookEvent{HookSessionStart, HookStop}, "")
			ch4, err := tc.format(out3, customNoTool)
			if err != nil {
				t.Fatalf("standard -> custom: %v", err)
			}
			out4 := requireWrite(t, ch4)
			if again4, errA := tc.format(out4, customNoTool); errA != nil || again4.Kind != ChangeUnchanged {
				t.Fatalf("standard -> custom not idempotent: kind=%v err=%v", again4.Kind, errA)
			}
			cmds4 := jsonCommands(mustParseJSON(t, out4))
			if containsSubstring(cmds4, "MIXTAPE_HOOK_EVENT=pre-tool-use") {
				t.Fatalf("stale pre-tool-use env remained: %v", cmds4)
			}
			if !containsSubstring(cmds4, "MIXTAPE_HOOK_EVENT=session-start") || !containsSubstring(cmds4, "MIXTAPE_HOOK_EVENT=stop") {
				t.Fatalf("missing session-start/stop after standard -> custom: %v", cmds4)
			}
			// Verify old standard PreToolUse entry for tracker is completely gone (only user hook may remain).
			if tc.antigravity {
				tr4, _ := mustParseJSON(t, out4).Object.Get("mixtape:tracker").AsObject()
				if !slices.Equal(tr4.Keys(), []string{"SessionStart", "Stop"}) {
					t.Fatalf("antigravity standard -> custom keys = %v", tr4.Keys())
				}
			} else {
				hObj4, _ := mustParseJSON(t, out4).Object.Get("hooks").AsObject()
				if preVal := hObj4.Get("PreToolUse"); preVal != nil {
					if containsSubstring(jsonCommands(preVal), "mixtape:tracker") {
						t.Fatalf("old PreToolUse tracker entry remained after standard -> custom: %v", jsonCommands(preVal))
					}
				}
			}

			// 5. Remove/disable Custom hook completely -> all event entries gone, user hook untouched.
			ch5, err := tc.format(out4, nil)
			if err != nil {
				t.Fatalf("remove custom hook: %v", err)
			}
			out5 := requireWrite(t, ch5)
			if again5, errA := tc.format(out5, nil); errA != nil || again5.Kind != ChangeUnchanged {
				t.Fatalf("remove custom hook not idempotent: kind=%v err=%v", again5.Kind, errA)
			}
			if strings.Contains(string(out5), "tracker") || strings.Contains(string(out5), "MIXTAPE_HOOK_EVENT") {
				t.Fatalf("custom hook remnants left after removal:\n%s", string(out5))
			}
			if !strings.Contains(string(out5), tc.userCmd) {
				t.Fatalf("user hook lost after custom hook removal:\n%s", string(out5))
			}
		})
	}
}
