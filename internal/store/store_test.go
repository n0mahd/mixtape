package store

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
)

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...) // #nosec G204 -- test helper invoking git
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=n0mahd",
		"GIT_AUTHOR_EMAIL=n0mahd@example.invalid",
		"GIT_COMMITTER_NAME=n0mahd",
		"GIT_COMMITTER_EMAIL=n0mahd@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initTestRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	mustGit(t, dir, "init", "-q", "-b", "main")
	mustGit(t, dir, "config", "user.name", "n0mahd")
	mustGit(t, dir, "config", "user.email", "n0mahd@example.invalid")
}

func mustWriteTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir parent of %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil { // #nosec G703 -- test helper writes inside TempDir
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestLoadCatalogThreeHomesAndSymlinkSafety(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	knowledge := filepath.Join(home, "Knowledge")
	pub := filepath.Join(home, "Skills")
	proj := filepath.Join(home, "Projects", "shop")

	if err := os.MkdirAll(knowledge, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pub, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(proj, 0o750); err != nil {
		t.Fatal(err)
	}

	// Global instructions, private skill, memory note, hook, mcp.toml, placements.
	mustWriteTestFile(t, filepath.Join(knowledge, "AGENTS.md"), "# Global Rules\nBe careful.\n")
	mustWriteTestFile(t, filepath.Join(knowledge, "skills", "deploy", "SKILL.md"),
		"---\nname: deploy\ndescription: Ship safely\n---\n\nRun checks first.\n")
	mustWriteTestFile(t, filepath.Join(knowledge, "memory", "index.md"),
		"---\ndescription: Memory index\n---\n\nSee [[deploy-notes]].\n")
	mustWriteTestFile(t, filepath.Join(knowledge, "memory", "deploy-notes.md"),
		"---\ndescription: Deploy notes\n---\n\nAlways tag releases.\n")
	mustWriteTestFile(t, filepath.Join(knowledge, "hooks", "guard", "hook.toml"),
		"description = \"Guard\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\n")
	mustWriteTestFile(t, filepath.Join(knowledge, "hooks", "guard", "run.sh"),
		"#!/bin/sh\nexit 0\n")
	mustWriteTestFile(t, filepath.Join(knowledge, "mcp.toml"),
		"[servers.notes]\ncommand = \"npx\"\nargs = [\"-y\", \"@example/notes-mcp\"]\n")
	mustWriteTestFile(t, filepath.Join(knowledge, "mixtape", "placements.toml"),
		"[global.deploy]\noff = [\"codex\"]\n")

	// Public skill.
	mustWriteTestFile(t, filepath.Join(pub, "tdd", "SKILL.md"),
		"---\nname: tdd\ndescription: Red green refactor\n---\n\nWrite tests first.\n")

	// Project skill & instructions.
	mustWriteTestFile(t, filepath.Join(proj, "AGENTS.md"), "# Shop Rules\n")
	mustWriteTestFile(t, filepath.Join(proj, ".agents", "skills", "checkout", "SKILL.md"),
		"---\nname: checkout\ndescription: Checkout flow\n---\n\nKeep cart consistent.\n")

	// Symlink escape attempt inside Knowledge: must be skipped, never read!
	secretOutside := filepath.Join(tmp, "outside-secret.md")
	mustWriteTestFile(t, secretOutside, "TOP_SECRET_OUTSIDE_CONTENT")
	if err := os.Symlink(secretOutside, filepath.Join(knowledge, "memory", "leak.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(knowledge, "skills", "sneaky"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretOutside, filepath.Join(knowledge, "skills", "sneaky", "SKILL.md")); err != nil {
		t.Fatal(err)
	}

	projSlug, err := kernel.NewSlug("shop")
	if err != nil {
		t.Fatal(err)
	}
	srcs := Sources{
		Home:         home,
		Knowledge:    knowledge,
		PublicSkills: pub,
		Projects:     []Project{{Name: projSlug, Root: proj}},
	}

	cache := NewReadCache()
	cat := LoadCatalogWith(srcs, cache)

	// Verify all three skill homes loaded and sneaky symlinked skill was NOT loaded.
	gotSkills := make(map[string]catalog.SkillHomeKind)
	for _, s := range cat.Skills {
		gotSkills[s.Name.String()] = s.Home.Kind
	}
	if gotSkills["deploy"] != catalog.SkillHomePrivate {
		t.Fatalf("expected deploy as private skill, got %+v", gotSkills)
	}
	if gotSkills["tdd"] != catalog.SkillHomePublic {
		t.Fatalf("expected tdd as public skill, got %+v", gotSkills)
	}
	if gotSkills["checkout"] != catalog.SkillHomeProject {
		t.Fatalf("expected checkout as project skill, got %+v", gotSkills)
	}
	if _, leaked := gotSkills["sneaky"]; leaked {
		t.Fatalf("symlinked skill sneaky must not be loaded")
	}

	// Verify symlinked memory file did not leak.
	for _, m := range cat.Memory {
		if strings.Contains(string(m.Body.Raw()), "TOP_SECRET_OUTSIDE_CONTENT") || strings.Contains(m.Path, "leak.md") {
			t.Fatalf("symlinked memory note leaked into catalog: %+v", m)
		}
	}
	if len(cat.Memory) != 1 {
		t.Fatalf("expected 1 memory note, got %d", len(cat.Memory))
	}
	if len(cat.Hooks) != 1 || cat.Hooks[0].Name.String() != "guard" {
		t.Fatalf("expected guard hook, got %+v", cat.Hooks)
	}
	if len(cat.MCPServers) != 1 || cat.MCPServers[0].Name.String() != "notes" {
		t.Fatalf("expected notes MCP server, got %+v", cat.MCPServers)
	}
	if len(cat.Instructions) < 2 {
		t.Fatalf("expected global + project instructions, got %d", len(cat.Instructions))
	}

	// Second load with the same ReadCache must return identical catalog.
	cat2 := LoadCatalogWith(srcs, cache)
	if len(cat2.Skills) != len(cat.Skills) || len(cat2.Memory) != len(cat.Memory) {
		t.Fatalf("cached LoadCatalogWith mismatch: %d vs %d", len(cat2.Skills), len(cat.Skills))
	}
	counts := cache.Counts()
	if counts.Scanned == 0 && counts.TreesRead == 0 {
		t.Fatalf("expected ReadCache to record activity: %+v", counts)
	}
}

func TestSkillFilesAndEditOptimisticLocking(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	knowledge := filepath.Join(home, "Knowledge")
	skillDir := filepath.Join(knowledge, "skills", "helper")
	mustWriteTestFile(t, filepath.Join(skillDir, "SKILL.md"), "---\ndescription: Helper\n---\n\nInitial.\n")

	srcs := Sources{Home: home, Knowledge: knowledge}
	slug, err := kernel.NewSlug("helper")
	if err != nil {
		t.Fatal(err)
	}

	// Add, read, save, rename, delete a bundled skill file.
	skillFolder := "skills/helper"
	if addErr := AddSkillFile(knowledge, skillFolder, "references/guide.md", "Guide v1\n"); addErr != nil {
		t.Fatalf("AddSkillFile: %v", addErr)
	}
	opened, err := ReadSkillFileText(knowledge, skillFolder, "references/guide.md")
	if err != nil || opened.Text != "Guide v1\n" {
		t.Fatalf("ReadSkillFileText = (%+v, %v)", opened, err)
	}
	if saveErr := SaveSkillFile(knowledge, skillFolder, "references/guide.md", "Guide v2\n", opened.Hash); saveErr != nil {
		t.Fatalf("SaveSkillFile: %v", saveErr)
	}
	if renErr := RenameSkillFile(knowledge, skillFolder, "references/guide.md", "references/handbook.md"); renErr != nil {
		t.Fatalf("RenameSkillFile: %v", renErr)
	}
	if delErr := DeleteSkillFile(knowledge, skillFolder, "references/handbook.md"); delErr != nil {
		t.Fatalf("DeleteSkillFile: %v", delErr)
	}

	// Traversal must be rejected.
	if chkErr := CheckSkillFilePath("../escape.md"); chkErr == nil {
		t.Fatalf("expected traversal path to be rejected")
	}

	// Edit optimistic hash check.
	loc, ok := LocateEdit(srcs, catalog.EditSkill{Home: catalog.PrivateHome(), Name: slug})
	if !ok {
		t.Fatalf("LocateEdit returned false")
	}
	raw, err := ReadEditRaw(loc)
	if err != nil {
		t.Fatalf("ReadEditRaw: %v", err)
	}
	oldHash := ContentHash(raw)
	if err := WriteEditIfUnchanged(loc, oldHash, "---\ndescription: Helper\n---\n\nUpdated.\n"); err != nil {
		t.Fatalf("WriteEditIfUnchanged with matching hash failed: %v", err)
	}
	// Stale hash must fail with conflict.
	if err := WriteEditIfUnchanged(loc, oldHash, "---\ndescription: Helper\n---\n\nStale.\n"); err == nil {
		t.Fatalf("expected WriteEditIfUnchanged to reject stale hash")
	}
}

func TestLockFileHashesMatchCLIAndGit(t *testing.T) {
	skillFile := "---\nname: db-migrations\ndescription: Plan and run database migrations.\n---\n\n# Migrations\n"
	files := []LockFileInput{
		{Path: "SKILL.md", Bytes: []byte(skillFile)},
		{Path: "references/x.md", Bytes: []byte("Read this first.\n")},
		{Path: "scripts/run.sh", Bytes: []byte("#!/bin/sh\necho migrate\n")},
	}
	gotHash := ComputedHash(files)
	wantHash := "a7f77818fb1962dfbb40da69550e2c9c0c035e97a11012946465db99bad816c0"
	if gotHash != wantHash {
		t.Fatalf("ComputedHash = %s, want %s", gotHash, wantHash)
	}
	withIgnored := append(append([]LockFileInput(nil), files...), LockFileInput{
		Path:  "node_modules/ignored.js",
		Bytes: []byte("ignored\n"),
	})
	if ComputedHash(withIgnored) != wantHash {
		t.Fatalf("ComputedHash did not ignore node_modules")
	}

	items := []TreeItem{
		{Path: "SKILL.md", Mode: "100644", SHA: GitBlobSHA([]byte(skillFile))},
		{Path: "references/x.md", Mode: "100644", SHA: GitBlobSHA([]byte("Read this first.\n"))},
		{Path: "scripts/run.sh", Mode: "100755", SHA: GitBlobSHA([]byte("#!/bin/sh\necho migrate\n"))},
	}
	if gotTree := GitTreeSHA(items); gotTree != "18071366eef226103eef569e462d6a3e8e11fac7" {
		t.Fatalf("GitTreeSHA = %s, want 18071366eef226103eef569e462d6a3e8e11fac7", gotTree)
	}
	if gotEmpty := GitBlobSHA(nil); gotEmpty != "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391" {
		t.Fatalf("GitBlobSHA(empty) = %s", gotEmpty)
	}

	// Symlinked global lock must be refused by WriteGlobalLock.
	tmp := t.TempDir()
	target := filepath.Join(tmp, "target.json")
	mustWriteTestFile(t, target, "{}")
	linkLock := filepath.Join(tmp, "link.json")
	if err := os.Symlink(target, linkLock); err != nil {
		t.Fatal(err)
	}
	if err := WriteGlobalLock(linkLock, `{"version":3,"skills":{}}`); err == nil {
		t.Fatalf("expected WriteGlobalLock to refuse symlink target")
	}
}

func TestLegacyRetiredGeminiTOMLCompat(t *testing.T) {
	// 1. Legacy hook.toml listing "gemini" alongside active harnesses loads cleanly.
	hk, err := ParseHookManifest(`
description = "Guard rm"
event = "pre-tool-use"
run = "run.sh"
harnesses = ["claude-code", "gemini", "antigravity"]
`)
	if err != nil {
		t.Fatalf("ParseHookManifest with retired gemini: %v", err)
	}
	wantHookHarnesses := []kernel.HarnessKind{kernel.HarnessClaudeCode, kernel.HarnessAntigravity}
	if !slices.Equal(hk.Harnesses, wantHookHarnesses) || !hk.Enabled {
		t.Fatalf("hook manifest = (%v, enabled=%v), want (%v, true)", hk.Harnesses, hk.Enabled, wantHookHarnesses)
	}

	// Hook restricted exclusively to retired "gemini" loads cleanly and disables itself
	// instead of silently widening to every active harness.
	hkOnlyGem, err := ParseHookManifest(`
description = "Old Gemini only hook"
event = "pre-tool-use"
run = "run.sh"
harnesses = ["gemini"]
`)
	if err != nil {
		t.Fatalf("ParseHookManifest gemini-only: %v", err)
	}
	if hkOnlyGem.Enabled || len(hkOnlyGem.Harnesses) != 0 {
		t.Fatalf("gemini-only hook = (harnesses=%v, enabled=%v), want ([], false)", hkOnlyGem.Harnesses, hkOnlyGem.Enabled)
	}

	// Retired-only harnesses must stay disabled regardless of explicit `enabled = true` key order.
	for _, tc := range []struct {
		name string
		toml string
	}{
		{
			name: "harnesses_gemini_then_enabled_true",
			toml: `
description = "Old Gemini only hook"
event = "pre-tool-use"
run = "run.sh"
harnesses = ["gemini"]
enabled = true
`,
		},
		{
			name: "harnesses_gemini_and_alias_then_enabled_true",
			toml: `
description = "Old Gemini alias hook"
event = "pre-tool-use"
run = "run.sh"
harnesses = ["gemini", "gemini-cli"]
enabled = true
`,
		},
		{
			name: "enabled_true_then_harnesses_gemini",
			toml: `
description = "Old Gemini only hook enabled first"
event = "pre-tool-use"
run = "run.sh"
enabled = true
harnesses = ["gemini"]
`,
		},
	} {
		got, gotErr := ParseHookManifest(tc.toml)
		if gotErr != nil {
			t.Fatalf("ParseHookManifest(%s): %v", tc.name, gotErr)
		}
		if got.Enabled || len(got.Harnesses) != 0 {
			t.Fatalf("%s = (harnesses=%v, enabled=%v), want ([], false)", tc.name, got.Harnesses, got.Enabled)
		}
	}

	// Truly unknown harness in hook.toml must still fail.
	if _, badErr := ParseHookManifest(`
description = "Bad harness"
event = "pre-tool-use"
run = "run.sh"
harnesses = ["claude-code", "vim"]
`); badErr == nil {
		t.Fatal("ParseHookManifest accepted unknown harness vim")
	}

	// 2. Legacy mcp.toml listing "gemini" in harnesses array, only, and except loads cleanly.
	mcpList := ParseMCP(`
[servers.list-srv]
command = "my-mcp"
harnesses = ["claude-code", "gemini", "antigravity"]

[servers.only-srv]
command = "my-mcp"
harnesses = { only = ["gemini", "antigravity"] }

[servers.except-srv]
command = "my-mcp"
harnesses = { except = ["gemini", "codex"] }

[servers.gemini-only]
command = "my-mcp"
harnesses = ["gemini"]
`)
	if len(mcpList.Unparsed) != 0 {
		t.Fatalf("ParseMCP with retired gemini had unparsed errors: %+v", mcpList.Unparsed)
	}
	if len(mcpList.Servers) != 4 {
		t.Fatalf("ParseMCP servers = %d, want 4", len(mcpList.Servers))
	}
	byName := make(map[string]catalog.LocalServer, len(mcpList.Servers))
	for _, s := range mcpList.Servers {
		byName[s.Name.String()] = s
	}
	if !byName["list-srv"].Wants(kernel.HarnessClaudeCode) || !byName["list-srv"].Wants(kernel.HarnessAntigravity) || byName["list-srv"].Wants(kernel.HarnessCodex) {
		t.Fatalf("list-srv filter mismatch: %+v", byName["list-srv"].Harnesses)
	}
	if !byName["only-srv"].Wants(kernel.HarnessAntigravity) || byName["only-srv"].Wants(kernel.HarnessClaudeCode) {
		t.Fatalf("only-srv filter mismatch: %+v", byName["only-srv"].Harnesses)
	}
	if !byName["except-srv"].Wants(kernel.HarnessAntigravity) || byName["except-srv"].Wants(kernel.HarnessCodex) {
		t.Fatalf("except-srv filter mismatch: %+v", byName["except-srv"].Harnesses)
	}
	if byName["gemini-only"].Wants(kernel.HarnessClaudeCode) || byName["gemini-only"].Wants(kernel.HarnessAntigravity) {
		t.Fatalf("gemini-only filter should not match active harnesses: %+v", byName["gemini-only"].Harnesses)
	}

	// Truly unknown harness in mcp.toml must still be recorded as unparsed.
	badMCP := ParseMCP(`
[servers.bad]
command = "my-mcp"
harnesses = ["claude-code", "vim"]
`)
	if len(badMCP.Unparsed) != 1 {
		t.Fatalf("expected 1 unparsed error for unknown harness vim, got %+v", badMCP.Unparsed)
	}

	// 3. Legacy placements.toml with retired "gemini" loads cleanly while rejecting unknown "vim".
	pl, err := ParsePlacements(`
[global.pdf-tools]
off = ["gemini", "copilot"]

[instructions]
global-off = ["gemini", "codex"]

[instructions.project.shop."CLAUDE.md"]
off = ["gemini"]
bridge = ["codex", "gemini"]
`)
	if err != nil {
		t.Fatalf("ParsePlacements with retired gemini: %v", err)
	}
	if !slices.Equal(pl.Global[kernel.Slug("pdf-tools")].Off, []kernel.HarnessKind{kernel.HarnessCopilot}) {
		t.Fatalf("pdf-tools off = %v, want [copilot]", pl.Global[kernel.Slug("pdf-tools")].Off)
	}
	if !slices.Equal(pl.Instructions.GlobalOff, []kernel.HarnessKind{kernel.HarnessCodex}) {
		t.Fatalf("instructions global-off = %v, want [codex]", pl.Instructions.GlobalOff)
	}
	rule := pl.Instructions.Project["shop"]["CLAUDE.md"]
	if len(rule.Off) != 0 || !slices.Equal(rule.Bridge, []kernel.HarnessKind{kernel.HarnessCodex}) {
		t.Fatalf("project rule = %+v, want off=[] bridge=[codex]", rule)
	}
	if _, badPlErr := ParsePlacements("[global.pdf-tools]\noff = [\"vim\"]\n"); badPlErr == nil {
		t.Fatal("ParsePlacements accepted unknown harness vim")
	}

	// 4. Legacy placements.toml with retired [agent.*]/[agents.*] tables and subagent:*/agent:* keep entries
	// loads cleanly and strips them on RenderPlacements.
	subPl, err := ParsePlacements(`
[global.pdf-tools]
off = ["copilot"]

[agent.reviewer]
off = ["codex"]

[agents.scout]
off = ["claude-code"]

[keep]
items = [
  "subagent:~/.claude/agents/reviewer.md",
  "agent:~/.codex/agents/scout.toml",
  "skill:~/.claude/skills/local-keep",
]
`)
	if err != nil {
		t.Fatalf("ParsePlacements with retired subagent sections/keep: %v", err)
	}
	if !slices.Equal(subPl.Keep.Items, []string{"skill:~/.claude/skills/local-keep"}) {
		t.Fatalf("Keep.Items = %v, want only skill:~/.claude/skills/local-keep", subPl.Keep.Items)
	}
	rendered, err := RenderPlacements(subPl)
	if err != nil {
		t.Fatalf("RenderPlacements: %v", err)
	}
	for _, forbid := range []string{"[agent.", "[agents.", "subagent:", "agent:~/.codex"} {
		if strings.Contains(rendered, forbid) {
			t.Fatalf("RenderPlacements still contains retired %q:\n%s", forbid, rendered)
		}
	}
}

func TestLoadCatalogProjectManagedSymlinksAllowedAndAdversarialRejected(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	knowledge := filepath.Join(home, "Knowledge")
	pub := filepath.Join(home, "Skills")
	proj := filepath.Join(home, "Projects", "acme")
	mxtpSources := filepath.Join(home, ".local", "share", "mixtape", "sources")

	privSkill := filepath.Join(mxtpSources, "knowledge", "skills", "priv-only")
	pubSkill := filepath.Join(mxtpSources, "public-skills", "pub-only")
	otherSkill := filepath.Join(mxtpSources, "knowledge", "skills", "other-sk")
	evilSkill := filepath.Join(mxtpSources, "knowledge", "evil")
	foreignSkill := filepath.Join(tmp, "foreign-sk")
	for _, dir := range []string{privSkill, pubSkill, otherSkill, evilSkill, foreignSkill} {
		mustWriteTestFile(t, filepath.Join(dir, "SKILL.md"), "---\nname: sample\ndescription: Sample\n---\n# sample\n")
	}

	mustWriteTestFile(t, filepath.Join(knowledge, "AGENTS.md"), "# Global\n")
	if err := os.MkdirAll(pub, 0o750); err != nil {
		t.Fatal(err)
	}
	mustWriteTestFile(t, filepath.Join(proj, ".agents", "skills", "own-skill", "SKILL.md"),
		"---\nname: own-skill\ndescription: Own skill\n---\n# own\n")

	// Positive: Mixtape-managed symlinks in project .agents/skills/ to both
	// sources/knowledge/skills/<name> and sources/public-skills/<name>.
	if err := os.Symlink(privSkill, filepath.Join(proj, ".agents", "skills", "priv-only")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(pubSkill, filepath.Join(proj, ".agents", "skills", "pub-only")); err != nil {
		t.Fatal(err)
	}

	srcs := Sources{
		Home:         home,
		Knowledge:    knowledge,
		PublicSkills: pub,
		Projects:     []Project{{Name: "acme", Root: proj}},
	}
	cat := LoadCatalog(srcs)
	if len(cat.Problems) != 0 {
		t.Fatalf("expected 0 problems for Mixtape-managed project symlinks, got %+v", cat.Problems)
	}
	var projSkillNames []string
	for _, sk := range cat.Skills {
		if sk.Home.Kind == catalog.SkillHomeProject {
			projSkillNames = append(projSkillNames, sk.Name.String())
		}
	}
	if !slices.Equal(projSkillNames, []string{"own-skill"}) {
		t.Fatalf("project skills = %v, want [own-skill] (managed symlinks must not be loaded as project skills)", projSkillNames)
	}

	// Negative: symlinks in Knowledge store and foreign/mismatched/traversal symlinks in project .agents/skills/
	// must all still emit "is a symlink; Mixtape doesn't follow links in the store".
	if err := os.MkdirAll(filepath.Join(knowledge, "skills"), 0o750); err != nil {
		t.Fatal(err)
	}
	negLinks := []struct {
		link   string
		target string
		label  string
	}{
		{filepath.Join(knowledge, "skills", "kn-link"), privSkill, "Knowledge store symlink"},
		{filepath.Join(proj, ".agents", "skills", "foreign-sk"), foreignSkill, "foreign project symlink"},
		{filepath.Join(proj, ".agents", "skills", "mismatched-sk"), otherSkill, "mismatched-slug project symlink"},
		{filepath.Join(proj, ".agents", "skills", "traversal-sk"), filepath.Join(mxtpSources, "knowledge", "skills") + "/../evil", "traversal project symlink"},
	}
	for _, tc := range negLinks {
		if err := os.Symlink(tc.target, tc.link); err != nil {
			t.Fatalf("symlink %s: %v", tc.label, err)
		}
	}

	catNeg := LoadCatalog(srcs)
	const wantMsg = "is a symlink; Mixtape doesn't follow links in the store"
	for _, tc := range negLinks {
		wantPath := srcs.Display(tc.link)
		found := false
		for _, p := range catNeg.Problems {
			if p.Path == wantPath && p.Message == wantMsg {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s: expected problem (%q, %q), got %+v", tc.label, wantPath, wantMsg, catNeg.Problems)
		}
	}
	for _, sk := range catNeg.Skills {
		switch sk.Name.String() {
		case "priv-only", "pub-only", "kn-link", "foreign-sk", "mismatched-sk", "traversal-sk":
			t.Errorf("symlink %q must never be loaded into catalog.Skills", sk.Name)
		}
	}
}
