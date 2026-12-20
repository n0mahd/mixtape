package harness

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
)

func switchSkills(names ...string) []SwitchOff {
	out := make([]SwitchOff, len(names))
	for i, n := range names {
		out[i] = SwitchOffAt(n, "/home/u/.agents/skills/"+n+"/SKILL.md")
	}
	return out
}

func switchByName(names ...string) []SwitchOff {
	out := make([]SwitchOff, len(names))
	for i, n := range names {
		out[i] = SwitchOffNamed(n)
	}
	return out
}

type switchCase struct {
	kind   Kind
	before string
	after  string
}

var switchMainCases = []switchCase{
	{HarnessClaudeCode, "switches/claude/settings.before.json", "switches/claude/settings.after.json"},
	{HarnessCodex, "switches/codex/config.before.toml", "switches/codex/config.after.toml"},
	{HarnessOpenCode, "switches/opencode/opencode.before.jsonc", "switches/opencode/opencode.after.jsonc"},
	{HarnessPi, "switches/pi/settings.before.json", "switches/pi/settings.after.json"},
}

var switchMainOff = []string{"deploy", "legacy-context", "pdf-tools", "release-notes"}

func TestSwitchesGoldenRoundTripAndOwnerPreservation(t *testing.T) {
	for _, tc := range switchMainCases {
		before := readFixtureBytes(t, tc.before)
		ch, err := RenderSwitches(tc.kind, ReachHome, before, switchSkills(switchMainOff...))
		if err != nil {
			t.Fatalf("%v add err: %v", tc.kind, err)
		}
		got := requireWrite(t, ch)
		assertGolden(t, tc.after, got)

		after := readFixtureBytes(t, tc.after)
		if idle, errI := RenderSwitches(tc.kind, ReachHome, after, switchSkills(switchMainOff...)); errI != nil || idle.Kind != ChangeUnchanged {
			t.Fatalf("%v idempotent failed: %v %v", tc.kind, idle.Kind, errI)
		}

		// Restoring all switches restores owner file byte-for-byte.
		restored, err := RenderSwitches(tc.kind, ReachHome, after, nil)
		if err != nil {
			t.Fatalf("%v restore err: %v", tc.kind, err)
		}
		if !bytes.Equal(requireWrite(t, restored), before) {
			t.Fatalf("%v restore mismatch:\n--- WANT ---\n%s\n--- GOT ---\n%s", tc.kind, string(before), string(restored.Bytes))
		}

		// Turning one back on removes only its entry, then turning all off restores before.
		oneCh, err := RenderSwitches(tc.kind, ReachHome, after, switchSkills("release-notes"))
		if err != nil {
			t.Fatalf("%v one err: %v", tc.kind, err)
		}
		one := requireWrite(t, oneCh)
		s := string(one)
		if strings.Contains(s, "pdf-tools") || !strings.Contains(s, "release-notes") || !strings.Contains(s, "deploy") || !strings.Contains(s, "legacy-context") {
			t.Fatalf("%v turn one back on:\n%s", tc.kind, s)
		}
		restored2, err := RenderSwitches(tc.kind, ReachHome, one, nil)
		if err != nil || !bytes.Equal(requireWrite(t, restored2), before) {
			t.Fatalf("%v restore from one mismatch", tc.kind)
		}

		// Owner's own switches are never taken over.
		if ownCh, errO := RenderSwitches(tc.kind, ReachHome, before, switchSkills("deploy", "legacy-context")); errO != nil || ownCh.Kind != ChangeUnchanged {
			t.Fatalf("%v owner switches changed: %v %v", tc.kind, ownCh.Kind, errO)
		}
	}
}

func TestSwitchesCreateRemoveAndOwnerEdits(t *testing.T) {
	reaches := []struct {
		kind  Kind
		reach Reach
	}{
		{HarnessClaudeCode, ReachHome},
		{HarnessClaudeCode, ReachProject},
		{HarnessCodex, ReachHome},
		{HarnessCodex, ReachProject},
		{HarnessOpenCode, ReachHome},
		{HarnessPi, ReachHome},
	}
	for _, tc := range reaches {
		if ch, err := RenderSwitches(tc.kind, tc.reach, nil, nil); err != nil || ch.Kind != ChangeUnchanged {
			t.Fatalf("%v/%v empty: %v %v", tc.kind, tc.reach, ch.Kind, err)
		}
		ch, err := RenderSwitches(tc.kind, tc.reach, nil, switchSkills("pdf-tools"))
		if err != nil {
			t.Fatalf("%v/%v create err: %v", tc.kind, tc.reach, err)
		}
		made := requireWrite(t, ch)
		if !strings.Contains(string(made), "pdf-tools") {
			t.Fatalf("%v/%v missing pdf-tools", tc.kind, tc.reach)
		}
		if idle, errI := RenderSwitches(tc.kind, tc.reach, made, switchSkills("pdf-tools")); errI != nil || idle.Kind != ChangeUnchanged {
			t.Fatalf("%v/%v idempotent failed", tc.kind, tc.reach)
		}
		if rm, errR := RenderSwitches(tc.kind, tc.reach, made, nil); errR != nil || rm.Kind != ChangeRemove {
			t.Fatalf("%v/%v remove failed: %v %v (%s)", tc.kind, tc.reach, rm.Kind, errR, string(made))
		}
	}

	// Created file exact formatting.
	claude := requireWrite(t, mustSwitch(t, HarnessClaudeCode, ReachProject, nil, switchSkills("pdf-tools")))
	if string(claude) != "{\n  \"skillOverrides\": {\n    \"pdf-tools\": \"off\"\n  },\n  \"mixtape:skillOverrides\": [\n    \"pdf-tools\"\n  ]\n}\n" {
		t.Fatalf("claude created:\n%s", string(claude))
	}
	codex := requireWrite(t, mustSwitch(t, HarnessCodex, ReachHome, nil, switchSkills("pdf-tools")))
	if string(codex) != "[[skills.config]] # mixtape:pdf-tools\npath = \"/home/u/.agents/skills/pdf-tools/SKILL.md\"\nenabled = false\n" {
		t.Fatalf("codex created:\n%s", string(codex))
	}
	opencode := requireWrite(t, mustSwitch(t, HarnessOpenCode, ReachHome, nil, switchSkills("a", "b")))
	wantOC := "// Mixtape made this file to switch skills off for OpenCode, and deletes it once nothing else is in it.\n{\n  \"$schema\": \"https://opencode.ai/config.json\",\n  \"permission\": {\n    \"skill\": {\n      \"a\": \"deny\", // mixtape:a\n      \"b\": \"deny\" // mixtape:b\n    }\n  }\n}\n"
	if string(opencode) != wantOC {
		t.Fatalf("opencode created:\n%s", string(opencode))
	}
	pi := requireWrite(t, mustSwitch(t, HarnessPi, ReachHome, nil, switchSkills("pdf-tools")))
	if string(pi) != "{\n  \"skills\": [\n    \"-skills/pdf-tools/SKILL.md\"\n  ],\n  \"mixtape:skills\": [\n    \"pdf-tools\"\n  ]\n}\n" {
		t.Fatalf("pi created:\n%s", string(pi))
	}

	// An entry the owner changed becomes theirs.
	claudeEd := []byte(`{"skillOverrides": {"pdf-tools": "name-only"}, "mixtape:skillOverrides": ["pdf-tools"]}`)
	if got := string(requireWrite(t, mustSwitch(t, HarnessClaudeCode, ReachProject, claudeEd, nil))); got != "{\n  \"skillOverrides\": {\n    \"pdf-tools\": \"name-only\"\n  }\n}\n" {
		t.Fatalf("claude owner edit:\n%s", got)
	}
	codexEd := []byte("[[skills.config]] # mixtape:pdf-tools\nname = \"pdf-tools\"\nenabled = true\n")
	if mustSwitch(t, HarnessCodex, ReachHome, codexEd, switchSkills("pdf-tools")).Kind != ChangeUnchanged {
		t.Fatalf("codex owner edit should stay unchanged")
	}
	if mustSwitch(t, HarnessCodex, ReachHome, codexEd, nil).Kind != ChangeUnchanged {
		t.Fatalf("codex owner edit remove should stay unchanged")
	}
	ocEd := []byte("{\"permission\": {\"skill\": {\n  \"pdf-tools\": \"ask\" // mixtape:pdf-tools\n}}}")
	if mustSwitch(t, HarnessOpenCode, ReachHome, ocEd, nil).Kind != ChangeUnchanged {
		t.Fatalf("opencode owner edit should stay unchanged")
	}
	piEd := []byte(`{"skills": [], "mixtape:skills": ["pdf-tools"]}`)
	if got := string(requireWrite(t, mustSwitch(t, HarnessPi, ReachHome, piEd, nil))); got != "{\n  \"skills\": []\n}\n" {
		t.Fatalf("pi owner edit:\n%s", got)
	}
}

func mustSwitch(t *testing.T, kind Kind, reach Reach, cur []byte, off []SwitchOff) Change {
	t.Helper()
	ch, err := RenderSwitches(kind, reach, cur, off)
	if err != nil {
		t.Fatalf("RenderSwitches(%v, %v): %v", kind, reach, err)
	}
	return ch
}

func TestSwitchesCodexAndOpenCodeDetails(t *testing.T) {
	// Codex follows folder move, named entries, project no-path hold.
	first := requireWrite(t, mustSwitch(t, HarnessCodex, ReachHome, nil, switchSkills("pdf-tools")))
	moved := requireWrite(t, mustSwitch(t, HarnessCodex, ReachHome, first, []SwitchOff{SwitchOffAt("pdf-tools", "/home/u/.codex/skills/pdf-tools/SKILL.md")}))
	if string(moved) != "[[skills.config]] # mixtape:pdf-tools\npath = \"/home/u/.codex/skills/pdf-tools/SKILL.md\"\nenabled = false\n" {
		t.Fatalf("codex moved:\n%s", string(moved))
	}
	pdfNamed := switchByName("pdf-tools")
	named := requireWrite(t, mustSwitch(t, HarnessCodex, ReachHome, nil, pdfNamed))
	if string(named) != "[[skills.config]] # mixtape:pdf-tools\nname = \"pdf-tools\"\nenabled = false\n" {
		t.Fatalf("codex named:\n%s", string(named))
	}
	if mustSwitch(t, HarnessCodex, ReachProject, nil, pdfNamed).Kind != ChangeUnchanged {
		t.Fatalf("codex project named should be unchanged")
	}
	if mustSwitch(t, HarnessCodex, ReachProject, first, pdfNamed).Kind != ChangeUnchanged {
		t.Fatalf("codex project named existing should be unchanged")
	}

	// Codex owner entry for one path leaves same-named global alone.
	owner := []byte("[[skills.config]]\npath = \"/home/u/Projects/a/.agents/skills/deploy/SKILL.md\"\nenabled = false\n")
	gotOwn := string(requireWrite(t, mustSwitch(t, HarnessCodex, ReachHome, owner, switchSkills("deploy"))))
	if !strings.HasSuffix(gotOwn, "[[skills.config]] # mixtape:deploy\npath = \"/home/u/.agents/skills/deploy/SKILL.md\"\nenabled = false\n") {
		t.Fatalf("codex same-named:\n%s", gotOwn)
	}

	// Codex same-named skills one by one + dedup.
	global := SwitchOffAt("deploy", "/home/u/.agents/skills/deploy/SKILL.md")
	projA := SwitchOffAt("deploy", "/home/u/Projects/a/.agents/skills/deploy/SKILL.md")
	projB := SwitchOffAt("deploy", "/home/u/Projects/b/.agents/skills/deploy/SKILL.md")
	tbl := func(s SwitchOff) string {
		return "[[skills.config]] # mixtape:deploy\npath = \"" + s.Path + "\"\nenabled = false\n"
	}
	all := []SwitchOff{global, projA, projB}
	made := requireWrite(t, mustSwitch(t, HarnessCodex, ReachHome, nil, all))
	wantAll := tbl(global) + "\n" + tbl(projA) + "\n" + tbl(projB)
	if string(made) != wantAll {
		t.Fatalf("codex multi:\nGOT:\n%s\nWANT:\n%s", string(made), wantAll)
	}
	if mustSwitch(t, HarnessCodex, ReachHome, made, all).Kind != ChangeUnchanged {
		t.Fatalf("codex multi not idempotent")
	}
	withoutA := requireWrite(t, mustSwitch(t, HarnessCodex, ReachHome, made, []SwitchOff{global, projB}))
	if string(withoutA) != tbl(global)+"\n"+tbl(projB) {
		t.Fatalf("codex withoutA:\n%s", string(withoutA))
	}
	doubled := string(made) + "\n" + tbl(projB)
	if string(requireWrite(t, mustSwitch(t, HarnessCodex, ReachHome, []byte(doubled), all))) != wantAll {
		t.Fatalf("codex dedup mismatch")
	}
	if mustSwitch(t, HarnessCodex, ReachHome, made, nil).Kind != ChangeRemove {
		t.Fatalf("codex multi remove failed")
	}

	// Codex keeps owner comments above a removed table.
	pdfTbl := "[[skills.config]] # mixtape:pdf-tools\npath = \"/home/u/.agents/skills/pdf-tools/SKILL.md\"\nenabled = false\n"
	beforeC := "model = \"x\"\n\n# Switched off while I try another PDF skill.\n" + pdfTbl + "\n[mcp_servers.docs]\ncommand = \"docs\"\n"
	afterC := string(requireWrite(t, mustSwitch(t, HarnessCodex, ReachHome, []byte(beforeC), nil)))
	wantC := "model = \"x\"\n\n# Switched off while I try another PDF skill.\n\n[mcp_servers.docs]\ncommand = \"docs\"\n"
	if afterC != wantC {
		t.Fatalf("codex orphan comments:\nGOT:  %q\nWANT: %q", afterC, wantC)
	}
	lastC := "model = \"x\"\n\n# Mine.\n" + pdfTbl
	afterLast := string(requireWrite(t, mustSwitch(t, HarnessCodex, ReachHome, []byte(lastC), nil)))
	if !strings.Contains(afterLast, "# Mine.") || strings.Contains(afterLast, "pdf-tools") {
		t.Fatalf("codex trailing comment:\n%s", afterLast)
	}

	// OpenCode comments and nested object creation.
	ocBefore := readFixtureBytes(t, "switches/opencode/opencode.before.jsonc")
	ocAfter := readFixtureBytes(t, "switches/opencode/opencode.after.jsonc")
	for _, c := range []string{
		"// Keep the model pinned; the default changes too often.",
		"/* ask before every edit */",
		"// Never in OpenCode.",
	} {
		if !strings.Contains(string(ocAfter), c) {
			t.Fatalf("opencode missing comment %q", c)
		}
	}
	if strings.Index(string(ocAfter), `"*": "allow"`) >= strings.Index(string(ocAfter), "// mixtape:pdf-tools") || bytes.Equal(ocBefore, ocAfter) {
		t.Fatalf("opencode order failed")
	}
	ocMakeCases := [][2]string{
		{
			"{\n  // mine\n  \"model\": \"x\"\n}\n",
			"{\n  // mine\n  \"model\": \"x\",\n  \"permission\": {\n    \"skill\": {\n      \"pdf\": \"deny\" // mixtape:pdf\n    }\n  }\n}\n",
		},
		{
			"{\n  \"permission\": {\n    \"bash\": \"ask\"\n  }\n}\n",
			"{\n  \"permission\": {\n    \"bash\": \"ask\",\n    \"skill\": {\n      \"pdf\": \"deny\" // mixtape:pdf\n    }\n  }\n}\n",
		},
		{
			`{"model": "x", "permission": {"skill": {}}}`,
			"{\"model\": \"x\", \"permission\": {\"skill\": {\n  \"pdf\": \"deny\" // mixtape:pdf\n}}}",
		},
	}
	for _, tc := range ocMakeCases {
		got := requireWrite(t, mustSwitch(t, HarnessOpenCode, ReachHome, []byte(tc[0]), switchSkills("pdf")))
		if string(got) != tc[1] {
			t.Fatalf("opencode make:\nGOT:  %q\nWANT: %q", string(got), tc[1])
		}
		back := requireWrite(t, mustSwitch(t, HarnessOpenCode, ReachHome, got, nil))
		expect := strings.ReplaceAll(tc[0], `, "permission": {"skill": {}}`, "")
		if string(back) != expect {
			t.Fatalf("opencode back:\nGOT:  %q\nWANT: %q", string(back), expect)
		}
	}

	// Name-keyed formats write one entry per name; Claude reaches share format; invalid slugs ignored.
	two := []SwitchOff{
		SwitchOffAt("deploy", "/home/u/.agents/skills/deploy/SKILL.md"),
		SwitchOffAt("deploy", "/home/u/Projects/a/.agents/skills/deploy/SKILL.md"),
	}
	for _, kind := range []Kind{HarnessClaudeCode, HarnessOpenCode, HarnessPi} {
		g1 := requireWrite(t, mustSwitch(t, kind, ReachHome, nil, two))
		g2 := requireWrite(t, mustSwitch(t, kind, ReachHome, nil, switchByName("deploy")))
		if !bytes.Equal(g1, g2) {
			t.Fatalf("%v name-keyed dedup mismatch", kind)
		}
	}
	clBefore := readFixtureBytes(t, "switches/claude/settings.before.json")
	clAfter := readFixtureBytes(t, "switches/claude/settings.after.json")
	for _, reach := range []Reach{ReachHome, ReachProject} {
		if !bytes.Equal(requireWrite(t, mustSwitch(t, HarnessClaudeCode, reach, clBefore, switchSkills(switchMainOff...))), clAfter) {
			t.Fatalf("claude reach %v mismatch", reach)
		}
	}
	for _, kind := range []Kind{HarnessClaudeCode, HarnessCodex, HarnessOpenCode, HarnessPi} {
		if mustSwitch(t, kind, ReachHome, nil, switchSkills("*", "two\nlines", "Caps", "")).Kind != ChangeUnchanged {
			t.Fatalf("%v invalid slug should be ignored", kind)
		}
	}
}

func TestSwitchesErrorsAndListedGolden(t *testing.T) {
	unparseable := []struct {
		kind  Kind
		bytes []byte
	}{
		{HarnessClaudeCode, []byte(`{"skillOverrides": {"a": "off"},}`)},
		{HarnessClaudeCode, []byte("// note\n{}")},
		{HarnessPi, []byte(`{"skills": ["a",]}`)},
		{HarnessCodex, []byte("[[skills.config]\npath = 1")},
		{HarnessCodex, []byte{0xff, 0xfe}},
		{HarnessOpenCode, []byte(`{"permission": {"skill": {"a": "deny" "b": 1}}}`)},
		{HarnessOpenCode, []byte(`{"model": 'x'}`)},
		{HarnessOpenCode, []byte("{ /* never closed")},
		{HarnessOpenCode, []byte{0xff, '{', '}'}},
		{HarnessOpenCode, []byte("[]")},
	}
	for _, tc := range unparseable {
		if _, err := RenderSwitches(tc.kind, ReachHome, tc.bytes, switchSkills("pdf")); err == nil {
			t.Fatalf("expected parse error for %v %q", tc.kind, string(tc.bytes))
		}
	}

	badShapes := []struct {
		kind  Kind
		bytes []byte
		at    string
	}{
		{HarnessClaudeCode, []byte(`{"skillOverrides": ["a"]}`), "skillOverrides"},
		{HarnessClaudeCode, []byte(`{"skillOverrides": {"a": false}}`), "skillOverrides.a"},
		{HarnessClaudeCode, []byte(`{"mixtape:skillOverrides": "a"}`), "mixtape:skillOverrides"},
		{HarnessPi, []byte(`{"skills": {"customDirectories": []}}`), "skills"},
		{HarnessCodex, []byte("skills = 1\n"), "skills"},
		{HarnessCodex, []byte("[skills]\nconfig = [{ name = \"a\", enabled = false }]\n"), "skills.config"},
		{HarnessOpenCode, []byte(`{"permission": "allow"}`), "permission"},
		{HarnessOpenCode, []byte(`{"permission": {"skill": "deny"}}`), "permission.skill"},
	}
	for _, tc := range badShapes {
		_, err := RenderSwitches(tc.kind, ReachHome, tc.bytes, switchSkills("pdf"))
		var fe *FormatError
		if !errors.As(err, &fe) || fe.Kind != FormatErrUnexpectedShape || fe.At != tc.at {
			t.Fatalf("%v expected shape error at %q, got %v", tc.kind, tc.at, err)
		}
	}

	// Gemini CLI and Copilot CLI listed golden fixtures.
	listedCases := []switchCase{
		{HarnessGemini, "switches/gemini/settings.before.json", "switches/gemini/settings.after.json"},
		{HarnessCopilot, "switches/copilot/settings.before.json", "switches/copilot/settings.after.json"},
	}
	listedOff := []string{"deploy", "pdf-tools", "release-notes"}
	for _, tc := range listedCases {
		before := readFixtureBytes(t, tc.before)
		got := requireWrite(t, mustSwitch(t, tc.kind, ReachHome, before, switchSkills(listedOff...)))
		assertGolden(t, tc.after, got)
		after := readFixtureBytes(t, tc.after)
		if mustSwitch(t, tc.kind, ReachHome, after, switchSkills(listedOff...)).Kind != ChangeUnchanged {
			t.Fatalf("%v listed idempotent failed", tc.kind)
		}
		one := requireWrite(t, mustSwitch(t, tc.kind, ReachHome, after, switchSkills("release-notes")))
		if strings.Contains(string(one), "pdf-tools") || !strings.Contains(string(one), "release-notes") {
			t.Fatalf("%v listed one:\n%s", tc.kind, string(one))
		}
		if !bytes.Equal(requireWrite(t, mustSwitch(t, tc.kind, ReachHome, one, nil)), before) {
			t.Fatalf("%v listed restore from one failed", tc.kind)
		}
		if !bytes.Equal(requireWrite(t, mustSwitch(t, tc.kind, ReachHome, after, nil)), before) {
			t.Fatalf("%v listed restore from after failed", tc.kind)
		}
	}

	// Listed comments/style + create/remove + unit cases.
	gmGot := string(requireWrite(t, mustSwitch(t, HarnessGemini, ReachHome, readFixtureBytes(t, "switches/gemini/settings.before.json"), switchSkills(listedOff...))))
	if !strings.Contains(gmGot, `"deploy", // runs against production; switched off by hand`) ||
		!strings.Contains(gmGot, "// read AGENTS.md as well") ||
		!strings.Contains(gmGot, `"mixtape:skills": ["pdf-tools", "release-notes"]`) {
		t.Fatalf("gemini listed style:\n%s", gmGot)
	}
	cpGot := string(requireWrite(t, mustSwitch(t, HarnessCopilot, ReachHome, readFixtureBytes(t, "switches/copilot/settings.before.json"), switchSkills(listedOff...))))
	if !strings.Contains(cpGot, `"mixtape:disabledSkills": ["pdf-tools", "release-notes"],`) || !strings.Contains(cpGot, "\"release-notes\",\n") {
		t.Fatalf("copilot listed style:\n%s", cpGot)
	}
	for _, kind := range []Kind{HarnessGemini, HarnessCopilot} {
		made := requireWrite(t, mustSwitch(t, kind, ReachHome, nil, switchSkills("pdf-tools")))
		if _, err := JSONCToValue(string(made)); err != nil {
			t.Fatalf("%v invalid jsonc: %v", kind, err)
		}
		if mustSwitch(t, kind, ReachHome, made, nil).Kind != ChangeRemove {
			t.Fatalf("%v listed remove failed", kind)
		}
		if mustSwitch(t, kind, ReachProject, nil, switchSkills("pdf-tools")).Kind != ChangeUnchanged {
			t.Fatalf("%v project should be unchanged", kind)
		}
	}
}

func TestSwitchesUnitHelpers(t *testing.T) {
	doc := mustReadHarnessesDoc(t)
	for _, kind := range AllKinds {
		for _, reach := range []Reach{ReachHome, ReachProject} {
			f, ok := SwitchFileFor(kind, reach)
			if !ok {
				continue
			}
			if !slices.Contains(f.Candidates, f.Create) {
				t.Fatalf("%v create not in candidates", kind)
			}
			for _, p := range f.Candidates {
				if strings.HasPrefix(p, "/") || slices.Contains(strings.Split(p, "/"), "..") {
					t.Fatalf("bad switch path %q", p)
				}
				if f.Base == BaseRepo && !strings.Contains(p, ".local.") {
					t.Fatalf("%q must be local-only", p)
				}
				if !strings.Contains(doc, "`"+p+"`") {
					t.Fatalf("HARNESSES.md lacks %q", p)
				}
			}
		}
	}
	if !CanSwitchOff(HarnessCodex, ReachProject) || CanSwitchOff(HarnessOpenCode, ReachProject) {
		t.Fatalf("switch reach capability mismatch")
	}
	ocFile, ok := SwitchFileFor(HarnessOpenCode, ReachHome)
	if !ok || !slices.Equal(ocFile.Candidates, []string{".config/opencode/opencode.jsonc", ".config/opencode/opencode.json"}) || ocFile.Create != ".config/opencode/opencode.jsonc" {
		t.Fatalf("opencode switch file mismatch: %+v", ocFile)
	}
	for _, tc := range []struct {
		kind  Kind
		reach Reach
	}{
		{HarnessGrok, ReachHome},
		{HarnessAntigravity, ReachHome},
		{HarnessOpenCode, ReachProject},
		{HarnessPi, ReachProject},
	} {
		if CanSwitchOff(tc.kind, tc.reach) || mustSwitch(t, tc.kind, tc.reach, []byte("{}"), switchByName("pdf")).Kind != ChangeUnchanged {
			t.Fatalf("%v/%v should be unsupported", tc.kind, tc.reach)
		}
	}

	// Listed unit checks.
	gmNew := requireWrite(t, mustSwitch(t, HarnessGemini, ReachHome, nil, switchByName("pdf")))
	if string(gmNew) != "{\n  \"skills\": {\n    \"disabled\": [\n      \"pdf\"\n    ]\n  },\n  \"mixtape:skills\": [\"pdf\"]\n}\n" {
		t.Fatalf("gemini new:\n%s", string(gmNew))
	}
	if mustSwitch(t, HarnessGemini, ReachHome, gmNew, nil).Kind != ChangeRemove {
		t.Fatalf("gemini remove failed")
	}
	if mustSwitch(t, HarnessCopilot, ReachHome, []byte("{\n  \"disabledSkills\": [\"PDF\"]\n}\n"), switchByName("pdf")).Kind != ChangeUnchanged {
		t.Fatalf("copilot case-insensitive owner")
	}
	if mustSwitch(t, HarnessGemini, ReachHome, []byte("{\n  \"skills\": {\"disabled\": [\"PDF\"]}\n}\n"), switchByName("pdf")).Kind != ChangeUnchanged {
		t.Fatalf("gemini case-insensitive owner")
	}
	if _, err := RenderSwitches(HarnessCopilot, ReachHome, []byte(`{"disabledSkills": "pdf"}`), switchByName("x")); err == nil {
		t.Fatalf("expected error for non-array disabledSkills")
	}

	// Pi names_skill unit checks.
	for _, e := range []string{
		"-skills/pdf",
		"-skills/pdf/SKILL.md",
		"-./skills/pdf/SKILL.md",
		"+skills/pdf",
		"-/home/u/.agents/skills/pdf",
		"-/home/u/.pi/agent/skills/pdf/SKILL.md",
	} {
		if !piNamesSkill(e, "pdf") {
			t.Fatalf("expected piNamesSkill(%q, pdf) = true", e)
		}
	}
	for _, e := range []string{"skills/pdf", "!skills/pdf", "-skills/pdf-tools", "-skills/x/pdf"} {
		if piNamesSkill(e, "pdf") {
			t.Fatalf("expected piNamesSkill(%q, pdf) = false", e)
		}
	}
}
