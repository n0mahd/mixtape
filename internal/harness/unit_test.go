package harness

import (
	"errors"
	"go/parser"
	"go/token"
	"math/bits"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestLayoutAndClaudeProjectMemory(t *testing.T) {
	ls := Layouts()
	for _, kind := range AllKinds {
		count := 0
		for _, l := range ls {
			if l.Kind == kind {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("kind %v appeared %d times in Layouts", kind, count)
		}
	}
	doc := mustReadHarnessesDoc(t)
	for _, l := range ls {
		var all []string
		all = append(all, l.SkillDirs...)
		all = append(all, l.InstructionFiles...)
		if l.HasHookConfig {
			all = append(all, l.HookConfig)
		}
		all = append(all, l.CommandDirs...)
		all = append(all, l.AgentDirs...)
		all = append(all, l.ProjectSkillDirs...)
		all = append(all, l.ProjectInstructions...)
		all = append(all, l.Marker)
		for _, p := range all {
			if strings.HasPrefix(p, "/") || slices.Contains(strings.Split(p, "/"), "..") {
				t.Fatalf("unsafe layout path %q", p)
			}
		}

		var homePaths []string
		homePaths = append(homePaths, l.SkillDirs...)
		homePaths = append(homePaths, l.InstructionFiles...)
		if l.HasHookConfig {
			homePaths = append(homePaths, l.HookConfig)
		}
		homePaths = append(homePaths, l.CommandDirs...)
		homePaths = append(homePaths, l.AgentDirs...)
		for _, p := range homePaths {
			if !strings.Contains(doc, "`"+p+"`") {
				t.Fatalf("HARNESSES.md lacks %q", p)
			}
		}
	}
	if got := ClaudeProjectMemory("/home/u", "/home/u/Projects/my.app"); got != "/home/u/.claude/projects/-home-u-Projects-my-app/memory" {
		t.Fatalf("ClaudeProjectMemory = %q", got)
	}
}

func TestInMixtapeLayout(t *testing.T) {
	if !InMixtapeLayout([]byte("")) {
		t.Fatalf("empty should be in layout")
	}
	if !InMixtapeLayout([]byte("{\n  \"b\": 1,\n  \"a\": [\n    true\n  ]\n}\n")) {
		t.Fatalf("canonical pretty JSON should be in layout")
	}
	for _, bad := range []string{
		"{\"b\": 1}\n",
		"{\n  \"b\": 1\n}",
		"{\n  \"b\": 1,\n  \"b\": 2\n}\n",
		"[]\n",
		"// note\n{}\n",
	} {
		if InMixtapeLayout([]byte(bad)) {
			t.Fatalf("expected InMixtapeLayout(%q) = false", bad)
		}
	}
}

func mustJSONCObject(t *testing.T, text string) *jsoncObj {
	t.Helper()
	parsed, err := parseJSONC(text)
	if err != nil {
		t.Fatalf("parseJSONC(%q): %v", text, err)
	}
	obj := parsed.asObject()
	if obj == nil {
		t.Fatalf("parseJSONC(%q): expected object", text)
	}
	return obj
}

func TestJSONCUnitSuite(t *testing.T) {
	if got := StripJSONC("{\"x\\é\": 1}"); got != "{\"x\\é\": 1}" {
		t.Fatalf("StripJSONC wide char = %q", got)
	}
	if got := StripJSONC("\"\\"); got != "\"\\" {
		t.Fatalf("StripJSONC trailing backslash = %q", got)
	}

	txt := "// head\n{ /* a */ \"a\\u00e9\\ud83d\\ude00\": [1, -2.5e3, true, null,], \"b\": {\"c\": \"d\",}, }\n"
	o := mustJSONCObject(t, txt)
	if o.members[0].key != "a\u00e9\U0001F600" {
		t.Fatalf("key = %q", o.members[0].key)
	}
	bMem := o.get("b")
	if bMem == nil {
		t.Fatalf("missing member b")
	}
	b := bMem.value.asObject()
	if b == nil {
		t.Fatalf("member b is not an object")
	}
	cMem := b.get("c")
	if cMem == nil {
		t.Fatalf("missing member b.c")
	}
	if cStr, ok := cMem.value.asStr(); !ok || cStr != "d" {
		t.Fatalf("b.c = %q %v", cStr, ok)
	}

	badCases := []struct {
		text string
		line int
		col  int
	}{
		{`{"a": 1 "b": 2}`, 1, 9},
		{`{"a": 01}`, 1, 8},
		{"{\n  \"a\": tru\n}", 2, 8},
		{"{\"a\": \"x\n\"}", 1, 9},
		{`{"a": 1} x`, 1, 10},
		{"{/* open", 1, 2},
		{`{"a": "\ud800"}`, 1, 14},
		{"", 1, 1},
	}
	for _, tc := range badCases {
		_, errBad := parseJSONC(tc.text)
		var fe *FormatError
		if !errors.As(errBad, &fe) || fe.Kind != FormatErrInvalidJSONC || fe.Line != tc.line || fe.Column != tc.col {
			t.Fatalf("parseJSONC(%q): got %v, want line %d col %d", tc.text, errBad, tc.line, tc.col)
		}
	}

	deep := strings.Repeat("[", 200) + strings.Repeat("]", 200)
	if _, errDeep := parseJSONC(deep); errDeep == nil {
		t.Fatalf("expected deep nesting error")
	}

	notesTxt := "{\n  \"a\": 1, // one\n  \"b\": 2 // two\n  // not b's\n}"
	no := mustJSONCObject(t, notesTxt)
	if n, ok := no.members[0].note(notesTxt); !ok || n != "// one" {
		t.Fatalf("note[0] = %q %v", n, ok)
	}
	if n, ok := no.members[1].note(notesTxt); !ok || n != "// two" {
		t.Fatalf("note[1] = %q %v", n, ok)
	}

	multi := "{\n  \"a\": 1, // keep\n  \"b\": 2, // go\n  \"c\": 3\n}\n"
	oneLine := `{"a": 1, "b": 2}`
	rmCases := []struct {
		text  string
		index int
		want  string
	}{
		{multi, 1, "{\n  \"a\": 1, // keep\n  \"c\": 3\n}\n"},
		{multi, 2, "{\n  \"a\": 1, // keep\n  \"b\": 2 // go\n}\n"},
		{oneLine, 1, `{"a": 1}`},
		{oneLine, 0, `{"b": 2}`},
		{"{\r\n  \"a\": 1,\n  \"b\": 2\r\n}\r\n", 0, "{\r\n  \"b\": 2\r\n}\r\n"},
		{"{\n  \"a\": 1,\r\n  \"b\": 2\n}\n", 0, "{\n  \"b\": 2\n}\n"},
		{"{\r\n  \"a\": 1,\n  \"b\": 2\n}", 1, "{\r\n  \"a\": 1\n}"},
		{"{\r\n\"a\": 1,\n\"\u00e9\": 2\r\n}", 0, "{\r\n\"\u00e9\": 2\r\n}"},
	}
	for _, tc := range rmCases {
		obj := mustJSONCObject(t, tc.text)
		got := jsoncRemoveMember(tc.text, obj, tc.index)
		if got != tc.want {
			t.Fatalf("remove(%q, %d) = %q, want %q", tc.text, tc.index, got, tc.want)
		}
		if _, err2 := parseJSONC(got); err2 != nil {
			t.Fatalf("removed output invalid: %v", err2)
		}
	}

	mkItem := func(b string) jsoncNewMember { return jsoncNewMember{body: b, note: "// n", hasNote: true} }
	appBase := "{\n    \"a\": 1 // keep\n}\n"
	ap := mustJSONCObject(t, appBase)
	if got := jsoncAppendMembers(appBase, ap, []jsoncNewMember{mkItem(`"x": 2`), mkItem(`"y": 3`)}); got != "{\n    \"a\": 1, // keep\n    \"x\": 2, // n\n    \"y\": 3 // n\n}\n" {
		t.Fatalf("append 4-space:\n%q", got)
	}
	emp := "{}"
	ep := mustJSONCObject(t, emp)
	if got := jsoncAppendMembers(emp, ep, []jsoncNewMember{mkItem(`"x": 2`)}); got != "{\n  \"x\": 2 // n\n}" {
		t.Fatalf("append empty: %q", got)
	}
	inl := `{"a": 1}`
	ip := mustJSONCObject(t, inl)
	if got := jsoncAppendMembers(inl, ip, []jsoncNewMember{mkItem(`"x": 2`)}); got != "{\"a\": 1,\n  \"x\": 2 // n\n}" {
		t.Fatalf("append inline: %q", got)
	}
	trl := "{\n  \"a\": 1,\n}"
	tp := mustJSONCObject(t, trl)
	if got := jsoncAppendMembers(trl, tp, []jsoncNewMember{mkItem(`"x": 2`)}); got != "{\n  \"a\": 1,\n  \"x\": 2, // n\n}" {
		t.Fatalf("append trailing: %q", got)
	}
	tabs := "{\r\n\t\"a\": {\r\n\t}\r\n}"
	tabObj := mustJSONCObject(t, tabs)
	inner := tabObj.members[0].value.asObject()
	if inner == nil {
		t.Fatalf("expected inner object")
	}
	if got := jsoncAppendMembers(tabs, inner, []jsoncNewMember{mkItem(`"x": 2`)}); got != "{\r\n\t\"a\": {\r\n\t\t\"x\": 2 // n\r\n\t}\r\n}" {
		t.Fatalf("append tabs: %q", got)
	}
}

func TestPlacementUnitSuite(t *testing.T) {
	presentLayouts := func(kinds ...Kind) []Layout {
		var out []Layout
		for _, l := range Layouts() {
			if slices.Contains(kinds, l.Kind) {
				out = append(out, l)
			}
		}
		return out
	}

	check := func(p []Kind, w []Kind, r Reach, dirs []string, stuck []Kind) {
		t.Helper()
		got := SolvePlacement(presentLayouts(p...), harnessSet(w...), r, nil, func(Kind) bool { return false })
		if !slices.Equal(got.Folders, dirs) || len(got.SwitchOff) != 0 || !harnessSetsEqual(got.StuckOn, harnessSet(stuck...)) {
			t.Fatalf("check(%v, %v): got %+v", w, r, got)
		}
	}

	all5 := []Kind{HarnessClaudeCode, HarnessCodex, HarnessOpenCode, HarnessPi, HarnessAntigravity}
	cmd4 := []Kind{HarnessClaudeCode, HarnessGrok, HarnessOpenCode, HarnessPi}
	ag3 := []Kind{HarnessClaudeCode, HarnessCodex, HarnessGrok}
	check(all5, all5, ReachHome, []string{".claude/skills", ".agents/skills", ".gemini/config/skills"}, nil)
	check([]Kind{HarnessCodex, HarnessOpenCode}, []Kind{HarnessCodex}, ReachHome, []string{".codex/skills"}, nil)
	check([]Kind{HarnessCodex, HarnessAmp}, []Kind{HarnessAmp}, ReachProject, []string{".claude/skills"}, nil)
	check([]Kind{HarnessCodex, HarnessAmp, HarnessMuse, HarnessGrok}, []Kind{HarnessCodex}, ReachHome, []string{".codex/skills"}, []Kind{HarnessMuse})
	check([]Kind{HarnessCodex, HarnessPi, HarnessAntigravity, HarnessAmp, HarnessGrok}, []Kind{HarnessAmp}, ReachProject, []string{".claude/skills"}, []Kind{HarnessGrok})
	check(cmd4, cmd4, ReachCommands, []string{".claude/commands", ".config/opencode/commands", ".pi/agent/prompts"}, nil)
	check(cmd4, []Kind{HarnessGrok}, ReachCommands, []string{".grok/commands"}, nil)
	check(cmd4, []Kind{HarnessClaudeCode}, ReachCommands, []string{".claude/commands"}, []Kind{HarnessGrok})
	check(ag3, ag3, ReachAgents, []string{".claude/agents", ".codex/agents"}, nil)

	// Switch-off & own-dir cases.
	p1 := presentLayouts(HarnessClaudeCode, HarnessCodex, HarnessAntigravity)
	got1 := SolvePlacement(p1, harnessSet(HarnessClaudeCode, HarnessAntigravity), ReachProject, []string{".agents/skills"}, func(k Kind) bool { return k == HarnessCodex })
	if !slices.Equal(got1.Folders, []string{".claude/skills"}) || !harnessSetsEqual(got1.SwitchOff, harnessSet(HarnessCodex)) || !got1.Sees(HarnessClaudeCode, p1, ReachProject, []string{".agents/skills"}) || got1.Sees(HarnessCodex, p1, ReachProject, []string{".agents/skills"}) {
		t.Fatalf("project own-dir switch off failed: %+v", got1)
	}

	// Exhaustive optimality check across subsets up to 5 agents.
	var agents []Layout
	for _, l := range Layouts() {
		if len(l.SkillDirs) > 0 {
			agents = append(agents, l)
		}
	}
	sw := func(k Kind) bool { return k == HarnessClaudeCode || k == HarnessCodex }
	cases := []struct {
		reach Reach
		own   []string
	}{
		{ReachHome, nil},
		{ReachProject, nil},
		{ReachProject, []string{".agents/skills"}},
	}
	limit := uint32(1) << uint(len(agents))
	for _, tc := range cases {
		for pmask := range limit {
			if bits.OnesCount32(pmask) > 5 {
				continue
			}
			var p []Layout
			for i, l := range agents {
				if pmask&(uint32(1)<<uint(i)) != 0 {
					p = append(p, l)
				}
			}
			wLimit := uint32(1) << uint(len(p))
			for wmask := range wLimit {
				wanted := make(map[Kind]struct{})
				for i, l := range p {
					if wmask&(uint32(1)<<uint(i)) != 0 {
						wanted[l.Kind] = struct{}{}
					}
				}
				got := SolvePlacement(p, wanted, tc.reach, tc.own, sw)
				for k := range wanted {
					if !got.Sees(k, p, tc.reach, tc.own) {
						t.Fatalf("%v misses placement: %+v", k, got)
					}
				}
				if best, ok := searchPlacement(p, wanted, tc.reach, tc.own, sw); ok {
					if len(got.StuckOn) > len(best.StuckOn) || (len(got.StuckOn) == len(best.StuckOn) && len(got.SwitchOff) > len(best.SwitchOff)) {
						t.Fatalf("suboptimal placement: got %+v vs best %+v", got, best)
					}
				}
			}
		}
	}
}

func harnessSetsEqual(a, b map[Kind]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}

func TestReadersUnitSuite(t *testing.T) {
	for _, l := range Layouts() {
		r := ReadersOf(l.Kind)
		readsAny := len(l.InstructionFiles) > 0 || len(l.ProjectInstructions) > 0
		if (r != nil) != readsAny {
			t.Fatalf("%v readers presence mismatch", l.Kind)
		}
		if r == nil {
			continue
		}
		if (r.Home != nil) != (len(l.InstructionFiles) > 0) {
			t.Fatalf("%v home rules mismatch", l.Kind)
		}
		if r.Home != nil {
			if l.InstructionFiles[0] != r.Home.Shared || !slices.Contains(r.Home.Files, r.Home.Shared) {
				t.Fatalf("%v home shared mismatch", l.Kind)
			}
		}
		for _, p := range l.ProjectInstructions {
			found := false
			for _, f := range r.Project.Files {
				if f.Name == p {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("%v missing project instruction %q", l.Kind, p)
			}
		}
	}

	mkPresent := func(names ...string) PresentFiles {
		p := make(PresentFiles, len(names))
		for _, n := range names {
			p[n] = FileFacts{}
		}
		return p
	}
	onlyAgents := mkPresent("AGENTS.md")
	onlyClaude := mkPresent("CLAUDE.md")
	both := mkPresent("AGENTS.md", "CLAUDE.md")
	imp := mkPresent("AGENTS.md", "CLAUDE.md")
	imp["CLAUDE.md"] = FileFacts{Imports: stringSet("AGENTS.md")}
	lnk := mkPresent("AGENTS.md", "CLAUDE.md")
	lnk["CLAUDE.md"] = FileFacts{LinksTo: "AGENTS.md"}
	ign := mkPresent("CLAUDE.local.md")
	ign["CLAUDE.local.md"] = FileFacts{Ignored: true}

	if got := ProjectAccess(HarnessClaudeCode, "AGENTS.md", onlyAgents, ClaudeAgentsMDWhenNoClaudeMD); got.Kind != AccessSetting {
		t.Fatalf("claude default agents: %+v", got)
	}
	if got := ProjectAccess(HarnessClaudeCode, "AGENTS.md", both, ClaudeAgentsMDWhenNoClaudeMD); got.Kind != AccessNone || got.Why != WhyClaudeFiles || got.Blocker != "CLAUDE.md" {
		t.Fatalf("claude both default: %+v", got)
	}
	if got := ProjectAccess(HarnessClaudeCode, "AGENTS.md", both, ClaudeAgentsMDAlongside); got.Kind != AccessSetting {
		t.Fatalf("claude alongside: %+v", got)
	}
	if got := ProjectAccess(HarnessClaudeCode, "AGENTS.md", onlyAgents, ClaudeAgentsMDNever); got.Kind != AccessNone || got.Why != WhySettingOff {
		t.Fatalf("claude never: %+v", got)
	}
	if got := ProjectAccess(HarnessClaudeCode, "CLAUDE.md", both, ClaudeAgentsMDWhenNoClaudeMD); got.Kind != AccessDirect {
		t.Fatalf("claude direct: %+v", got)
	}
	if got := ProjectAccess(HarnessClaudeCode, "AGENTS.md", imp, ClaudeAgentsMDNever); got.Kind != AccessImport || got.Via != "CLAUDE.md" {
		t.Fatalf("claude import: %+v", got)
	}
	if got := ProjectAccess(HarnessClaudeCode, "AGENTS.md", lnk, ClaudeAgentsMDWhenNoClaudeMD); got.Kind != AccessLink || got.Via != "CLAUDE.md" {
		t.Fatalf("claude link: %+v", got)
	}
	if got := ProjectAccess(HarnessCodex, "AGENTS.md", lnk, ClaudeAgentsMDNever); got.Kind != AccessDirect {
		t.Fatalf("codex direct: %+v", got)
	}
	if got := ProjectAccess(HarnessOpenCode, "CLAUDE.md", both, ClaudeAgentsMDWhenNoClaudeMD); got.Kind != AccessNone || got.Why != WhyEarlier || got.Blocker != "AGENTS.md" {
		t.Fatalf("opencode earlier: %+v", got)
	}
	if got := ProjectAccess(HarnessOpenCode, "CLAUDE.md", onlyClaude, ClaudeAgentsMDWhenNoClaudeMD); got.Kind != AccessDirect {
		t.Fatalf("opencode direct: %+v", got)
	}
	if got := ProjectAccess(HarnessCodex, "CLAUDE.md", both, ClaudeAgentsMDWhenNoClaudeMD); got.Kind != AccessNone || got.Why != WhyNotItsName {
		t.Fatalf("codex claude.md: %+v", got)
	}
	if got := ProjectAccess(HarnessGrok, "CLAUDE.md", both, ClaudeAgentsMDWhenNoClaudeMD); got.Kind != AccessDirect {
		t.Fatalf("grok direct: %+v", got)
	}
	if got := ProjectAccess(HarnessGrok, "CLAUDE.local.md", ign, ClaudeAgentsMDWhenNoClaudeMD); got.Kind != AccessNone || got.Why != WhyIgnored {
		t.Fatalf("grok ignored: %+v", got)
	}

	// Home access.
	if got := HomeAccess(HarnessCodex, map[string]HomeFile{".codex/AGENTS.md": {Kind: HomeFileLinksGlobal}}); got.Kind != AccessLink || got.Via != ".codex/AGENTS.md" {
		t.Fatalf("codex home: %+v", got)
	}
	if got := HomeAccess(HarnessCodex, map[string]HomeFile{".codex/AGENTS.override.md": {Kind: HomeFileOwn}, ".codex/AGENTS.md": {Kind: HomeFileLinksGlobal}}); got.Kind != AccessNone || got.Why != WhyEarlier || got.Blocker != ".codex/AGENTS.override.md" {
		t.Fatalf("codex home override: %+v", got)
	}
	claudeHome := map[string]HomeFile{".claude/CLAUDE.md": {Kind: HomeFileImportsGlobal}}
	if got := HomeAccess(HarnessClaudeCode, claudeHome); got.Kind != AccessImport || got.Via != ".claude/CLAUDE.md" {
		t.Fatalf("claude home: %+v", got)
	}
	if got := HomeAccess(HarnessOpenCode, claudeHome); got.Kind != AccessNone || got.Why != WhyNoFiles {
		t.Fatalf("opencode home import: %+v", got)
	}
	if got := HomeAccess(HarnessGrok, map[string]HomeFile{".claude/CLAUDE.md": {Kind: HomeFileLinksGlobal}}); got.Kind != AccessLink || got.Via != ".claude/CLAUDE.md" {
		t.Fatalf("grok home link: %+v", got)
	}
}

func TestT3ValidationUnitSuite(t *testing.T) {
	for _, ok := range []string{"#fff", "#FFFF", "#1A6F82", "#3EC6E080", "#0a0a0c"} {
		if !IsValidHexColor(ok) {
			t.Fatalf("expected valid hex %q", ok)
		}
	}
	for _, bad := range []string{"", "1A6F82", "#12", "#12345", "#1234567", "#GGGGGG", "red"} {
		if IsValidHexColor(bad) {
			t.Fatalf("expected invalid hex %q", bad)
		}
	}

	for _, valid := range []string{
		`{"name":"Custom","appearance":"dark","canvas":"#0D0C10","accent":"#3EC6E0","colors":{"text":"#EDEAE4"}}`,
		`{"name":"Mixtape","appearance":"dark","canvas":"#0D0C10","accent":"#3EC6E0","colors":{"text":"#EDEAE4"},"variants":{"light":{"canvas":"#F5F2EB","accent":"#1A6F82","colors":{"text":"#17171A"},"css":":root { color-scheme: light; }"}},"css":":root { --mixtape-radius: 6px; }"}`,
	} {
		if err := ValidateThemeJSON(valid); err != nil {
			t.Fatalf("expected valid theme: %v", err)
		}
	}
	for _, bad := range []string{
		"[]",
		"{broken",
		`{"name":"X","appearance":"sepia","canvas":"#000","accent":"#fff","colors":{}}`,
		`{"name":"X","appearance":"light","canvas":"#000","accent":"#fff","colors":[]}`,
		`{"name":"X","appearance":"light","canvas":"#000","accent":"#fff","colors":{"text":123}}`,
	} {
		if err := ValidateThemeJSON(bad); err == nil {
			t.Fatalf("expected invalid theme for %s", bad)
		}
	}
	for _, extra := range []string{
		`"css":42`,
		`"variants":[]`,
		`"variants":{"sepia":{}}`,
		`"variants":{"light":"bad"}`,
		`"variants":{"light":{"canvas":""}}`,
		`"variants":{"light":{"colors":{"text":false}}}`,
		`"variants":{"light":{"css":[]}}`,
	} {
		j := `{"name":"X","appearance":"dark","canvas":"#000","accent":"#fff","colors":{},` + extra + `}`
		if err := ValidateThemeJSON(j); err == nil {
			t.Fatalf("expected invalid theme for extra %s", extra)
		}
	}

	kbCases := []struct {
		json string
		ok   bool
	}{
		{"[]", true},
		{`[{"key":"mod+k","command":"palette.open"}]`, true},
		{"{}", false},
		{`["bad"]`, false},
		{"[broken", false},
	}
	for _, tc := range kbCases {
		if err := ValidateKeybindingsJSON(tc.json); (err == nil) != tc.ok {
			t.Fatalf("ValidateKeybindingsJSON(%s): err=%v wantOk=%v", tc.json, err, tc.ok)
		}
	}
}

func TestProductionCodeHasZeroIOImports(t *testing.T) {
	forbidden := map[string]bool{
		"os":       true,
		"os/exec":  true,
		"net":      true,
		"net/http": true,
		"syscall":  true,
		"io/fs":    true,
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, errP := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if errP != nil {
			t.Fatalf("parse %s: %v", name, errP)
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if forbidden[p] {
				t.Fatalf("production file %s imports forbidden I/O package %q", name, p)
			}
		}
	}
}

func TestTOMLDepthCapAndSpaceDatetime(t *testing.T) {
	// Deeply nested arrays (>128) must return a clean parse error.
	deepArr := "a = " + strings.Repeat("[", maxTOMLDepth+5) + strings.Repeat("]", maxTOMLDepth+5) + "\n"
	if _, err := parseTOMLDoc(deepArr); err == nil {
		t.Fatalf("expected depth error for deeply nested TOML array")
	}

	// Deeply nested inline tables (>128) must return a clean parse error.
	deepTbl := "t = " + strings.Repeat("{a = ", maxTOMLDepth+5) + "1" + strings.Repeat("}", maxTOMLDepth+5) + "\n"
	if _, err := parseTOMLDoc(deepTbl); err == nil {
		t.Fatalf("expected depth error for deeply nested TOML inline table")
	}

	// Nesting within the cap must still parse cleanly.
	okArr := "a = " + strings.Repeat("[", 32) + "1" + strings.Repeat("]", 32) + "\n"
	if _, err := parseTOMLDoc(okArr); err != nil {
		t.Fatalf("unexpected error for moderately nested TOML array: %v", err)
	}

	// Space-separated RFC 3339 TOML datetimes.
	src := strings.Join([]string{
		"dt1 = 1979-05-27 07:32:00Z",
		"dt2 = 1979-05-27 00:32:00.999999-07:00 # comment",
		"d = 1979-05-27 # date only",
		"arr = [1979-05-27 07:32:00Z, 1979-05-28 12:00:00+02:00]",
		"",
	}, "\n")
	doc, err := parseTOMLDoc(src)
	if err != nil {
		t.Fatalf("parseTOMLDoc space-separated datetime failed: %v", err)
	}
	if v, ok := doc.rootGet("dt1"); !ok || v.kind != tomlDatetime || v.raw != "1979-05-27 07:32:00Z" {
		t.Fatalf("dt1 = %+v (ok=%v)", v, ok)
	}
	if v, ok := doc.rootGet("dt2"); !ok || v.kind != tomlDatetime || v.raw != "1979-05-27 00:32:00.999999-07:00" {
		t.Fatalf("dt2 = %+v (ok=%v)", v, ok)
	}
	if v, ok := doc.rootGet("d"); !ok || v.kind != tomlDatetime || v.raw != "1979-05-27" {
		t.Fatalf("d = %+v (ok=%v)", v, ok)
	}
	arrVal, ok := doc.rootGet("arr")
	if !ok {
		t.Fatalf("missing arr")
	}
	elems, ok := arrVal.asArray()
	if !ok || len(elems) != 2 || elems[0].raw != "1979-05-27 07:32:00Z" || elems[1].raw != "1979-05-28 12:00:00+02:00" {
		t.Fatalf("arr = %+v", elems)
	}

	// Double-space or trailing non-time token after a date must still be rejected.
	for _, bad := range []string{
		"dt = 1979-05-27  07:32:00Z\n",
		"dt = 1979-05-27 foo\n",
	} {
		if _, err := parseTOMLDoc(bad); err == nil {
			t.Fatalf("expected parse error for %q", bad)
		}
	}
}

func TestYAMLDepthCapAndFlowQuotedHash(t *testing.T) {
	// Deeply nested block mappings (>128).
	var blockMap strings.Builder
	for i := range maxYAMLDepth + 5 {
		blockMap.WriteString(strings.Repeat("  ", i))
		blockMap.WriteString("k:\n")
	}
	if _, err := parseYAMLMapping(blockMap.String()); err == nil {
		t.Fatalf("expected depth error for deeply nested YAML block mapping")
	}

	// Deeply nested block sequences (>128).
	var blockSeq strings.Builder
	blockSeq.WriteString("items:\n")
	for i := range maxYAMLDepth + 5 {
		blockSeq.WriteString(strings.Repeat("  ", i+1))
		blockSeq.WriteString("-\n")
	}
	if _, err := parseYAMLMapping(blockSeq.String()); err == nil {
		t.Fatalf("expected depth error for deeply nested YAML block sequence")
	}

	// Deeply nested flow sequence (>128).
	deepFlowSeq := "a: " + strings.Repeat("[", maxYAMLDepth+5) + strings.Repeat("]", maxYAMLDepth+5) + "\n"
	if _, err := parseYAMLMapping(deepFlowSeq); err == nil {
		t.Fatalf("expected depth error for deeply nested YAML flow sequence")
	}

	// Deeply nested flow mapping (>128).
	deepFlowMap := "a: " + strings.Repeat("{k: ", maxYAMLDepth+5) + "1" + strings.Repeat("}", maxYAMLDepth+5) + "\n"
	if _, err := parseYAMLMapping(deepFlowMap); err == nil {
		t.Fatalf("expected depth error for deeply nested YAML flow mapping")
	}

	// Quote-aware inline comment stripping in flow sequences and mappings.
	quoted := strings.Join([]string{
		`seq: ["foo # bar", 'it''s # fine', "a \" # b"] # trailing comment`,
		`map: {a: "foo # bar", b: 'baz # qux'} # trailing comment`,
	}, "\n")
	m, err := parseYAMLMapping(quoted)
	if err != nil {
		t.Fatalf("parseYAMLMapping flow quoted hash failed: %v", err)
	}
	seqVal, ok := m.vals["seq"]
	if !ok || seqVal.kind != yamlSeq || len(seqVal.seq) != 3 {
		t.Fatalf("seq = %+v (ok=%v)", seqVal, ok)
	}
	wantSeq := []string{"foo # bar", "it's # fine", `a " # b`}
	for i, want := range wantSeq {
		if seqVal.seq[i].kind != yamlString || seqVal.seq[i].str != want {
			t.Fatalf("seq[%d] = %+v, want %q", i, seqVal.seq[i], want)
		}
	}
	mapVal, ok := m.vals["map"]
	if !ok || mapVal.kind != yamlMap {
		t.Fatalf("map = %+v (ok=%v)", mapVal, ok)
	}
	if mapVal.vals["a"].str != "foo # bar" || mapVal.vals["b"].str != "baz # qux" {
		t.Fatalf("map vals = %+v", mapVal.vals)
	}
}
