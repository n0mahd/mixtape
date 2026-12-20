package harness

import (
	"slices"
	"strings"
	"testing"
)

const (
	testSkillFolder = "/u/.claude/skills"
	testStoreRoot   = "/srv/knowledge"
	testAgentsFile  = "/srv/knowledge/AGENTS.md"
	testGlobalText  = "# Global\nBe brief.\n"
)

func testRoots() []string {
	return []string{"/srv/knowledge/skills", "/srv/skills"}
}

func TestLinksSkillPlanning(t *testing.T) {
	// Creates, replaces, and removes only managed links.
	out := PlanSkillLinks(
		testSkillFolder,
		map[string]SkillEntry{
			"kept":      {Kind: SkillEntryLink, Target: "/srv/knowledge/skills/kept"},
			"moved":     {Kind: SkillEntryLink, Target: "/srv/knowledge/skills/moved"},
			"retired":   {Kind: SkillEntryBrokenLink, Target: "/srv/skills/retired"},
			"hand-made": {Kind: SkillEntryDir},
			"vendor":    {Kind: SkillEntryLink, Target: "/usr/share/vendor/skills/vendor"},
		},
		map[string]string{
			"kept":  "/srv/knowledge/skills/kept",
			"moved": "/srv/skills/moved",
			"new":   "/srv/skills/new",
		},
		testRoots(),
	)
	wantOps := []SkillOp{
		{Kind: SkillOpReplaceLink, Name: "moved", From: "/srv/knowledge/skills/moved", To: "/srv/skills/moved"},
		{Kind: SkillOpRemoveLink, Name: "retired", Target: "/srv/skills/retired"},
		{Kind: SkillOpCreateLink, Name: "new", Target: "/srv/skills/new"},
	}
	if !slices.Equal(out.Ops, wantOps) || len(out.Conflicts) != 0 {
		t.Fatalf("ops=%+v conflicts=%+v", out.Ops, out.Conflicts)
	}

	// Applying leaves nothing to do.
	p1 := PlanSkillLinks(
		testSkillFolder,
		map[string]SkillEntry{"old": {Kind: SkillEntryLink, Target: "/srv/skills/old"}},
		map[string]string{"a": "/srv/skills/a", "b": "/srv/knowledge/skills/b"},
		testRoots(),
	)
	if len(p1.Ops) != 3 {
		t.Fatalf("expected 3 ops, got %d", len(p1.Ops))
	}
	p2 := PlanSkillLinks(
		testSkillFolder,
		map[string]SkillEntry{
			"a": {Kind: SkillEntryLink, Target: "/srv/skills/a"},
			"b": {Kind: SkillEntryLink, Target: "/srv/knowledge/skills/b"},
		},
		map[string]string{"a": "/srv/skills/a", "b": "/srv/knowledge/skills/b"},
		testRoots(),
	)
	if len(p2.Ops) != 0 || len(p2.Conflicts) != 0 {
		t.Fatalf("expected empty plan, got %+v", p2)
	}

	// Relative links resolve against folder.
	pRel := PlanSkillLinks(
		testSkillFolder,
		map[string]SkillEntry{"rel": {Kind: SkillEntryLink, Target: "../../../srv/skills/rel"}},
		map[string]string{"rel": "/srv/skills/rel"},
		testRoots(),
	)
	if len(pRel.Ops) != 0 || len(pRel.Conflicts) != 0 {
		t.Fatalf("relative link failed: %+v", pRel)
	}

	// Real folders, files, and foreign links are conflicts.
	pConf := PlanSkillLinks(
		testSkillFolder,
		map[string]SkillEntry{
			"dir":       {Kind: SkillEntryDir},
			"file":      {Kind: SkillEntryFile},
			"theirs":    {Kind: SkillEntryLink, Target: "/opt/other/theirs"},
			"lookalike": {Kind: SkillEntryLink, Target: "/srv/skills-old/lookalike"},
		},
		map[string]string{
			"dir":       "/srv/skills/dir",
			"file":      "/srv/skills/file",
			"theirs":    "/srv/skills/theirs",
			"lookalike": "/srv/skills/lookalike",
			"stray":     "/tmp/stray",
		},
		testRoots(),
	)
	wantConflicts := []SkillConflict{
		{Kind: SkillConflictNotALink, Name: "dir"},
		{Kind: SkillConflictNotALink, Name: "file"},
		{Kind: SkillConflictForeignLink, Name: "lookalike", Target: "/srv/skills-old/lookalike"},
		{Kind: SkillConflictForeignLink, Name: "theirs", Target: "/opt/other/theirs"},
		{Kind: SkillConflictSourceOutsideRoots, Name: "stray", Source: "/tmp/stray"},
	}
	if len(pConf.Ops) != 0 || !slices.Equal(pConf.Conflicts, wantConflicts) {
		t.Fatalf("conflicts=%+v want=%+v", pConf.Conflicts, wantConflicts)
	}

	// Unmanaged entries without desired skill are ignored.
	pIgn := PlanSkillLinks(
		testSkillFolder,
		map[string]SkillEntry{
			"dir":    {Kind: SkillEntryDir},
			"theirs": {Kind: SkillEntryBrokenLink, Target: "/opt/gone/theirs"},
		},
		map[string]string{},
		testRoots(),
	)
	if len(pIgn.Ops) != 0 || len(pIgn.Conflicts) != 0 {
		t.Fatalf("expected empty plan for unmanaged, got %+v", pIgn)
	}
}

func TestLinksAdoptExactCopyDir(t *testing.T) {
	current := map[string]SkillEntry{
		"copy":      {Kind: SkillEntryDirDigest, Digest: "d-copy"},
		"edited":    {Kind: SkillEntryDirDigest, Digest: "d-edited"},
		"unchecked": {Kind: SkillEntryDir},
		"stray":     {Kind: SkillEntryDirDigest, Digest: "d-stray"},
		"unwanted":  {Kind: SkillEntryDirDigest, Digest: "d-unwanted"},
	}
	desired := map[string]string{
		"copy":      "/srv/skills/copy",
		"edited":    "/srv/skills/edited",
		"unchecked": "/srv/skills/unchecked",
		"stray":     "/tmp/stray",
	}
	digests := map[string]string{
		"copy":      "d-copy",
		"edited":    "d-source",
		"unchecked": "d-unchecked",
		"stray":     "d-stray",
	}
	out := PlanSkillLinksAdopting(testSkillFolder, current, desired, digests, testRoots())
	wantOps := []SkillOp{{Kind: SkillOpAdoptDir, Name: "copy", Target: "/srv/skills/copy", Digest: "d-copy"}}
	wantConflicts := []SkillConflict{
		{Kind: SkillConflictNotALink, Name: "edited"},
		{Kind: SkillConflictNotALink, Name: "stray"},
		{Kind: SkillConflictNotALink, Name: "unchecked"},
		{Kind: SkillConflictSourceOutsideRoots, Name: "stray", Source: "/tmp/stray"},
	}
	if !slices.Equal(out.Ops, wantOps) || !slices.Equal(out.Conflicts, wantConflicts) {
		t.Fatalf("adopt: ops=%+v conflicts=%+v", out.Ops, out.Conflicts)
	}
	if len(PlanSkillLinks(testSkillFolder, current, desired, testRoots()).Ops) != 0 {
		t.Fatalf("expected no adopt without digests")
	}
}

func TestLinksInstructionsAndClaudeMDGolden(t *testing.T) {
	linkPlan := func(cur InstructionFile) InstructionAction {
		return PlanInstructionLink("/u/.codex/AGENTS.md", cur, testAgentsFile, testGlobalText, []string{testStoreRoot})
	}
	if got := linkPlan(InstructionFile{Kind: InstructionMissing}); got.Kind != InstructionCreateLink || got.Target != testAgentsFile {
		t.Fatalf("missing: %+v", got)
	}
	if got := linkPlan(InstructionFile{Kind: InstructionLink, Target: testAgentsFile}); got.Kind != InstructionKeep {
		t.Fatalf("same link: %+v", got)
	}
	if got := linkPlan(InstructionFile{Kind: InstructionLink, Target: "/srv/knowledge/old/AGENTS.md"}); got.Kind != InstructionReplaceLink || got.From != "/srv/knowledge/old/AGENTS.md" || got.To != testAgentsFile {
		t.Fatalf("replace link: %+v", got)
	}
	if got := linkPlan(InstructionFile{Kind: InstructionRegular, Text: "my rules\n"}); got.Kind != InstructionActionConflict || got.Conflict != InstructionConflictUserFile {
		t.Fatalf("user file: %+v", got)
	}
	if got := linkPlan(InstructionFile{Kind: InstructionLink, Target: "/opt/dotfiles/AGENTS.md"}); got.Kind != InstructionActionConflict || got.Conflict != InstructionConflictForeignLink || got.Target != "/opt/dotfiles/AGENTS.md" {
		t.Fatalf("foreign link: %+v", got)
	}

	// CLAUDE.md golden.
	claudePlan := func(cur InstructionFile) InstructionAction {
		return PlanClaudeMD("/u/.claude/CLAUDE.md", cur, testAgentsFile, testGlobalText, nil, "/u")
	}
	before := readFixtureString(t, "claude/CLAUDE.before.md")
	act := claudePlan(InstructionFile{Kind: InstructionRegular, Text: before})
	if act.Kind != InstructionWrite {
		t.Fatalf("expected Write, got %+v", act)
	}
	assertGolden(t, "claude/CLAUDE.after.md", act.Bytes)
	outStr := string(act.Bytes)
	if !strings.HasPrefix(outStr, before) {
		t.Fatalf("output did not preserve before")
	}
	if again := claudePlan(InstructionFile{Kind: InstructionRegular, Text: outStr}); again.Kind != InstructionKeep {
		t.Fatalf("not idempotent: %+v", again)
	}

	// Other CLAUDE.md cases.
	if got := claudePlan(InstructionFile{Kind: InstructionMissing}); got.Kind != InstructionWrite || string(got.Bytes) != "@"+testAgentsFile+"\n" {
		t.Fatalf("missing: %+v", got)
	}
	if got := claudePlan(InstructionFile{Kind: InstructionRegular, Text: "notes\n  @" + testAgentsFile + "  \nmore\n"}); got.Kind != InstructionKeep {
		t.Fatalf("existing import: %+v", got)
	}
	if got := claudePlan(InstructionFile{Kind: InstructionLink, Target: testAgentsFile}); got.Kind != InstructionKeep {
		t.Fatalf("link to store: %+v", got)
	}
	if got := claudePlan(InstructionFile{Kind: InstructionLink, Target: "/opt/dotfiles/CLAUDE.md"}); got.Kind != InstructionActionConflict || got.Conflict != InstructionConflictForeignLink {
		t.Fatalf("foreign link: %+v", got)
	}
	if got := PlanClaudeMD("/u/.claude/CLAUDE.md", InstructionFile{Kind: InstructionMissing}, "/srv/my knowledge/AGENTS.md", testGlobalText, nil, "/u"); got.Kind != InstructionActionConflict || got.Conflict != InstructionConflictUnimportablePath {
		t.Fatalf("unimportable path: %+v", got)
	}

	// Repoints adopted folder import.
	repoint := func(txt string) InstructionAction {
		return PlanClaudeMD("/u/.claude/CLAUDE.md", InstructionFile{Kind: InstructionRegular, Text: txt}, testAgentsFile, testGlobalText, []string{"/u/Knowledge"}, "/u")
	}
	actR := repoint("# Mine\n@~/Notes/AGENTS.md\n@~/Knowledge/AGENTS.md\ntail\n")
	if actR.Kind != InstructionWrite || string(actR.Bytes) != "# Mine\n@~/Notes/AGENTS.md\n@"+testAgentsFile+"\ntail\n" {
		t.Fatalf("repoint: %+v %q", actR.Kind, string(actR.Bytes))
	}
	if again := repoint(string(actR.Bytes)); again.Kind != InstructionKeep {
		t.Fatalf("repoint not idempotent")
	}
	actOwn := repoint("@~/Knowledge/AGENTS.md\n@~/Knowledge/memory/me.md\n@/u/Knowledge/skills/x/AGENTS.md\n")
	if actOwn.Kind != InstructionWrite || string(actOwn.Bytes) != "@"+testAgentsFile+"\n@~/Knowledge/memory/me.md\n@/u/Knowledge/skills/x/AGENTS.md\n" {
		t.Fatalf("own imports: %q", string(actOwn.Bytes))
	}
	actDup := repoint("@" + testAgentsFile + "\nx\n@" + testAgentsFile + "\n")
	if actDup.Kind != InstructionWrite || string(actDup.Bytes) != "@"+testAgentsFile+"\nx\n" {
		t.Fatalf("dedup imports: %q", string(actDup.Bytes))
	}
}

func TestSkillsUnitHelpers(t *testing.T) {
	if got := normalizePath("/a/b/./../c"); got != "/a/c" {
		t.Fatalf("normalizePath = %q", got)
	}
	for _, p := range [][]string{
		{".claude-plugin", "plugin.json"},
		{".Claude-Plugin"},
		{".mcp.json"},
		{".MCP.json"},
		{"hooks", "hooks.json"},
		{"Hooks", "HOOKS.json"},
	} {
		if !StartsByItself(p) {
			t.Fatalf("expected StartsByItself(%v) = true", p)
		}
	}
	for _, p := range [][]string{
		{"SKILL.md"},
		{"scripts", ".mcp.json"},
		{"hooks", "x.sh"},
		{"mcp.json"},
	} {
		if StartsByItself(p) {
			t.Fatalf("expected StartsByItself(%v) = false", p)
		}
	}
}
