package client

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/harness"
)

func TestHookMissingHereWordingAndSaidOnce(t *testing.T) {
	home := t.TempDir()
	knowledge := filepath.Join(home, "knowledge")
	hookDir := filepath.Join(knowledge, "hooks", "legacy")
	if err := os.MkdirAll(hookDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "hook.toml"), []byte("description = \"Legacy\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, "run.sh"), []byte("#!/bin/sh\nbash ~/.claude/hooks/legacy.sh\n"), 0o700); err != nil { //nolint:gosec // executable test hook script
		t.Fatal(err)
	}

	desired := ReadDesired(knowledge, "")
	skipped := desired.KeepWhatRunsHere(home, "laptop")
	want := "hook legacy skipped here: ~/.claude/hooks/legacy.sh is not on this machine"
	if len(skipped) != 1 || skipped[0] != want {
		t.Fatalf("got skipped=%v, want [%q]", skipped, want)
	}

	paths := NewPaths(home)
	out1 := &passOutcome{}
	saidOnce(paths, skipped, false, out1)
	if len(out1.lines) != 1 || out1.lines[0] != want {
		t.Fatalf("first pass should print skipped line, got %v", out1.lines)
	}
	if len(out1.standing) != 1 || out1.standing[0] != want {
		t.Fatalf("first pass should keep standing line, got %v", out1.standing)
	}

	out2 := &passOutcome{}
	saidOnce(paths, skipped, false, out2)
	if len(out2.lines) != 0 {
		t.Fatalf("second idle pass should stay quiet, got %v", out2.lines)
	}
	if len(out2.standing) != 1 || out2.standing[0] != want {
		t.Fatalf("second pass should still report standing line, got %v", out2.standing)
	}

	outDry := &passOutcome{}
	saidOnce(paths, skipped, true, outDry)
	if len(outDry.lines) != 1 || outDry.lines[0] != want {
		t.Fatalf("dry run should always show skipped line, got %v", outDry.lines)
	}
}

func TestReadDesiredReportsExternalSymlinkSkillSkip(t *testing.T) {
	knowledge := t.TempDir()
	if err := os.WriteFile(filepath.Join(knowledge, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dotenvDir := filepath.Join(knowledge, "skills", "dotenv")
	if err := os.MkdirAll(dotenvDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../.env", filepath.Join(dotenvDir, "SKILL.md")); err != nil {
		t.Fatal(err)
	}

	desired := ReadDesired(knowledge, "")
	found := false
	for _, p := range desired.Problems {
		if strings.Contains(p, "skill dotenv skipped: SKILL.md (external symlink)") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected dotenv external symlink skip in Problems, got %v", desired.Problems)
	}
	if len(desired.Skills) != 0 {
		t.Fatalf("expected dotenv not to be installed, got %v", desired.Skills)
	}
}

func TestFormatVerifyReleaseErrorMatchesRustWording(t *testing.T) {
	manifestBytes, err := json.Marshal(map[string]any{"number": 1})
	if err != nil {
		t.Fatal(err)
	}
	signed := crypto.SignedRelease{
		Number:   3,
		Manifest: crypto.EncodeBase64URL(manifestBytes),
	}

	sigErr := formatVerifyReleaseError(signed, State{}, crypto.ErrWrongChallenge)
	if got := sigErr.Error(); got != "its signature was refused: the assertion was made for a different challenge" {
		t.Fatalf("unexpected signature error: %q", got)
	}

	labelErr := formatVerifyReleaseError(signed, State{}, crypto.ErrLabelMismatch)
	if got := labelErr.Error(); got != "it is labelled 3 but its manifest says 1" {
		t.Fatalf("unexpected label mismatch error: %q", got)
	}
}

func TestPlanProjectCheckoutsLinksOwnSkillsAndExcludesFromGit(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o750); err != nil {
		t.Fatal(err)
	}
	shop := filepath.Join(home, "Projects", "shop")
	if err := os.MkdirAll(filepath.Join(shop, ".git", "info"), 0o750); err != nil {
		t.Fatal(err)
	}
	stockDir := filepath.Join(shop, ".agents", "skills", "stock")
	if err := os.MkdirAll(stockDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stockDir, "SKILL.md"), []byte("---\nname: stock\ndescription: Stock\n---\n# stock\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	plan := PlanMachine(home, Desired{}, []string{filepath.Join(home, ".local", "share", "mixtape", "sources")}, []Checkout{
		{Name: "shop", Dir: shop},
	}, filepath.Join(home, ".local", "state", "mixtape-client"))

	res := ApplyPlan(plan, NewKeeper(filepath.Join(home, ".local", "state", "mixtape-client", "replaced"), home, 1700000000))
	if res.Failed {
		t.Fatalf("ApplyPlan failed: %v", res.Problems)
	}

	linkTarget, err := os.Readlink(filepath.Join(shop, ".claude", "skills", "stock"))
	if err != nil {
		t.Fatalf("expected .claude/skills/stock symlink: %v", err)
	}
	if linkTarget != "../../.agents/skills/stock" {
		t.Fatalf("got symlink target %q, want ../../.agents/skills/stock", linkTarget)
	}
	excludeRaw, err := os.ReadFile(filepath.Join(shop, ".git", "info", "exclude")) //nolint:gosec // test path inside TempDir
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(excludeRaw), "/.claude/skills/stock") {
		t.Fatalf("expected /.claude/skills/stock in exclude, got:\n%s", string(excludeRaw))
	}
}

func TestBuildReportAndQueueNewInstructionsParity(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	knowledge := filepath.Join(paths.Sources, "knowledge")
	if err := os.MkdirAll(knowledge, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(knowledge, "AGENTS.md"), []byte("# Global\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "AGENTS.md"), []byte("# Codex\nPrefer small commits.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	strayMemDir := filepath.Join(home, ".claude", "projects", "-tmp-remote", "memory")
	if err := os.MkdirAll(strayMemDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(strayMemDir, "deploy.md"), []byte("# Deploy\nTag releases.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeSecret := "ghp_" + strings.Repeat("0", 36)
	if err := os.WriteFile(filepath.Join(strayMemDir, "secret.md"), []byte("TOKEN="+fakeSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	reports := BuildHarnessReports(home, paths.Sources, []string{paths.Sources}, MCPNotes{})
	var cursorInst string
	for _, r := range reports {
		if r.Kind == kernel.HarnessCursor {
			cursorInst = r.Instructions
		}
	}
	if cursorInst != "none" {
		t.Fatalf("expected cursor instructions=\"none\", got %q", cursorInst)
	}

	applied := uint64(1)
	state := State{LastApplied: &applied}
	cfg := Config{Machine: "laptop"}
	memOut := BuildOutsideMemorySummaries(paths, cfg, state)
	var sawDeploy, sawSecretBlocked bool
	for _, m := range memOut {
		if m.File == "deploy.md" && !m.HasSecret {
			sawDeploy = true
		}
		if m.File == "secret.md" && m.HasSecret && m.Blocked != nil {
			sawSecretBlocked = true
		}
	}
	if !sawDeploy || !sawSecretBlocked {
		t.Fatalf("unexpected MemoryOutside: %+v", memOut)
	}
	rawJSON, err := json.Marshal(memOut)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), fakeSecret) {
		t.Fatalf("secret leaked into MemoryOutside JSON")
	}

	instRes := QueueNewInstructions(paths, cfg, state, 1700000000)
	if len(instRes.Queued) != 1 || instRes.Queued[0] != "codex" {
		t.Fatalf("expected codex instruction queued, got %+v", instRes)
	}
	// Second pass is idempotent via ledger.
	instRes2 := QueueNewInstructions(paths, cfg, state, 1700000001)
	if len(instRes2.Queued) != 0 {
		t.Fatalf("expected second pass to queue nothing, got %+v", instRes2)
	}
}

func TestCookiesEnableAndStatusJSONOutput(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	cfg := Config{
		Hub:      "http://127.0.0.1:1",
		ClientID: "c1",
		Token:    NewSecretString("tok"),
		Machine:  "box",
	}
	if err := cfg.Save(paths.Config); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := runLocalCookiesCLI(context.Background(), paths, []string{"enable", "--source", "--browser", "firefox"}, &out); err != nil {
		t.Fatalf("cookies enable failed: %v", err)
	}
	if !strings.Contains(out.String(), "may now send its browser's cookies") {
		t.Fatalf("unexpected enable output: %q", out.String())
	}

	out.Reset()
	if err := runLocalCookiesCLI(context.Background(), paths, []string{"status", "--json"}, &out); err != nil {
		t.Fatalf("cookies status --json failed: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatalf("status --json invalid JSON: %v\n%s", err, out.String())
	}
	if _, ok := payload["consent"]; !ok {
		t.Fatalf("missing consent in status JSON: %v", payload)
	}
	if _, ok := payload["sink"]; !ok {
		t.Fatalf("missing sink in status JSON: %v", payload)
	}
	if _, ok := payload["hub"]; !ok {
		t.Fatalf("missing hub in status JSON: %v", payload)
	}

	// Ensure ProblemBuildRolledBack marshals to "build-rolled-back".
	rawProb, err := json.Marshal(catalog.ReportedProblem{Kind: catalog.ProblemBuildRolledBack{}, Text: "rolled back"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawProb), `"build-rolled-back"`) {
		t.Fatalf("unexpected ProblemBuildRolledBack JSON: %s", string(rawProb))
	}
}

func TestCookiesEnableRejectsUnknownFlags(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	cfg := Config{
		Hub:      "http://127.0.0.1:1",
		ClientID: "c1",
		Token:    NewSecretString("tok"),
		Machine:  "box",
	}
	if err := cfg.Save(paths.Config); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := runLocalCookiesCLI(context.Background(), paths, []string{"enable", "--source", "--bogus-flag"}, &out)
	if err == nil {
		t.Fatal("expected error for unrecognized flag in cookies enable")
	}
	if !strings.Contains(err.Error(), "--bogus-flag") {
		t.Fatalf("expected error to mention --bogus-flag, got %v", err)
	}
	loaded, lErr := LoadConfig(paths.Config)
	if lErr != nil {
		t.Fatal(lErr)
	}
	if loaded.Cookies.Source {
		t.Fatal("expected config not to be modified when unknown flag is rejected")
	}
}

func TestPlanProjectCheckoutsRemovesEmptyExcludeBlockOnLastSkillRemoval(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o750); err != nil {
		t.Fatal(err)
	}
	shop := filepath.Join(home, "Projects", "shop")
	excludePath := filepath.Join(shop, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(excludePath, []byte("# user\n*.tmp\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stockDir := filepath.Join(shop, ".agents", "skills", "stock")
	if err := os.MkdirAll(stockDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stockDir, "SKILL.md"), []byte("---\nname: stock\ndescription: Stock\n---\n# stock\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	sources := []string{filepath.Join(home, ".local", "share", "mixtape", "sources")}
	stateDir := filepath.Join(home, ".local", "state", "mixtape-client")
	checkouts := []Checkout{{Name: "shop", Dir: shop}}

	// Pass 1: link stock skill and add managed exclude block.
	plan1 := PlanMachine(home, Desired{}, sources, checkouts, stateDir)
	res1 := ApplyPlan(plan1, NewKeeper(filepath.Join(stateDir, "replaced"), home, 1700000000))
	if res1.Failed {
		t.Fatalf("pass 1 ApplyPlan failed: %v", res1.Problems)
	}
	afterAdd, err := os.ReadFile(excludePath) //nolint:gosec // test path inside TempDir
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(afterAdd), "/.claude/skills/stock") {
		t.Fatalf("expected /.claude/skills/stock in exclude after pass 1, got:\n%s", string(afterAdd))
	}

	// Remove the last Mixtape-managed project skill.
	if rmErr := os.RemoveAll(stockDir); rmErr != nil {
		t.Fatal(rmErr)
	}

	// Pass 2: remove stale link AND clean up the now-empty managed block in .git/info/exclude.
	plan2 := PlanMachine(home, Desired{}, sources, checkouts, stateDir)
	res2 := ApplyPlan(plan2, NewKeeper(filepath.Join(stateDir, "replaced"), home, 1700000001))
	if res2.Failed {
		t.Fatalf("pass 2 ApplyPlan failed: %v", res2.Problems)
	}
	if _, lErr := os.Lstat(filepath.Join(shop, ".claude", "skills", "stock")); !os.IsNotExist(lErr) {
		t.Fatalf("expected stale skill symlink to be removed, err=%v", lErr)
	}
	afterRemove, err := os.ReadFile(excludePath) //nolint:gosec // test path inside TempDir
	if err != nil {
		t.Fatal(err)
	}
	if string(afterRemove) != "# user\n*.tmp\n" {
		t.Fatalf("expected empty managed block to be removed, got:\n%q", string(afterRemove))
	}
}

func TestPlanProjectCheckoutsOnlyProjectsManagedSymlinksThreePass(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o750); err != nil {
		t.Fatal(err)
	}
	skillSrc := filepath.Join(paths.Sources, "knowledge", "skills", "scoped-skill")
	if err := os.MkdirAll(skillSrc, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillSrc, "SKILL.md"), []byte("---\nname: scoped-skill\ndescription: Scoped\n---\n# scoped\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	acme := filepath.Join(home, "Projects", "acme")
	if err := os.MkdirAll(filepath.Join(acme, ".git", "info"), 0o750); err != nil {
		t.Fatal(err)
	}

	managedRoots := []string{paths.Sources, paths.BuiltinSkills, paths.BuiltinT3Themes}
	stateDir := filepath.Dir(paths.State)
	checkouts := []Checkout{{Name: "acme", Dir: acme}}
	onlyAcme := []kernel.Slug{"acme"}
	desired := Desired{
		Skills: []DesiredSkill{{
			Name:      "scoped-skill",
			SourceDir: skillSrc,
			Placement: catalog.Placement{OnlyProjects: &onlyAcme},
		}},
	}

	// Pass 1: places .agents/skills/scoped-skill and .claude/skills/scoped-skill.
	plan1 := PlanMachine(home, desired, managedRoots, checkouts, stateDir)
	if len(plan1.Conflicts) != 0 || len(plan1.Typed) != 0 {
		t.Fatalf("pass 1 unexpected conflicts=%v typed=%+v", plan1.Conflicts, plan1.Typed)
	}
	res1 := ApplyPlan(plan1, NewKeeper(paths.Replaced, home, 1700000010))
	if res1.Failed {
		t.Fatalf("pass 1 ApplyPlan failed: %v", res1.Problems)
	}
	for _, rel := range []string{".agents/skills/scoped-skill", ".claude/skills/scoped-skill"} {
		got, err := os.Readlink(filepath.Join(acme, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("pass 1 expected symlink %s: %v", rel, err)
		}
		if got != skillSrc {
			t.Fatalf("pass 1 %s -> %q, want %q", rel, got, skillSrc)
		}
	}

	// Pass 2: idempotent — zero Conflicts / Typed (no external symlink) and both links stay.
	plan2 := PlanMachine(home, desired, managedRoots, checkouts, stateDir)
	if len(plan2.Conflicts) != 0 || len(plan2.Typed) != 0 {
		t.Fatalf("pass 2 unexpected conflicts=%v typed=%+v", plan2.Conflicts, plan2.Typed)
	}
	res2 := ApplyPlan(plan2, NewKeeper(paths.Replaced, home, 1700000011))
	if res2.Failed {
		t.Fatalf("pass 2 ApplyPlan failed: %v", res2.Problems)
	}
	for _, rel := range []string{".agents/skills/scoped-skill", ".claude/skills/scoped-skill"} {
		got, err := os.Readlink(filepath.Join(acme, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("pass 2 expected symlink %s preserved: %v", rel, err)
		}
		if got != skillSrc {
			t.Fatalf("pass 2 %s -> %q, want %q", rel, got, skillSrc)
		}
	}

	// Pass 3: remove project from only-projects — cleanly unlinks both without conflicts.
	emptyOnly := []kernel.Slug{}
	desired.Skills[0].Placement.OnlyProjects = &emptyOnly
	plan3 := PlanMachine(home, desired, managedRoots, checkouts, stateDir)
	if len(plan3.Conflicts) != 0 || len(plan3.Typed) != 0 {
		t.Fatalf("pass 3 unexpected conflicts=%v typed=%+v", plan3.Conflicts, plan3.Typed)
	}
	res3 := ApplyPlan(plan3, NewKeeper(paths.Replaced, home, 1700000012))
	if res3.Failed {
		t.Fatalf("pass 3 ApplyPlan failed: %v", res3.Problems)
	}
	for _, rel := range []string{".agents/skills/scoped-skill", ".claude/skills/scoped-skill"} {
		if _, err := os.Lstat(filepath.Join(acme, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("pass 3 expected %s unlinked, err=%v", rel, err)
		}
	}
}

func TestPlanProjectCheckoutsRejectsAdversarialSymlinksInAgentsSkills(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o750); err != nil {
		t.Fatal(err)
	}

	// Seed real target dirs so any symlink follow would otherwise look valid.
	foreignTarget := filepath.Join(t.TempDir(), "foreign-sk")
	otherSkill := filepath.Join(paths.Sources, "knowledge", "skills", "other-sk")
	evilTarget := filepath.Join(paths.Sources, "knowledge", "evil")
	for _, d := range []string{foreignTarget, otherSkill, evilTarget} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "SKILL.md"), []byte("---\nname: test\ndescription: Test\n---\n# test\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	acme := filepath.Join(home, "Projects", "acme")
	skillsDir := filepath.Join(acme, ".agents", "skills")
	if err := os.MkdirAll(skillsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(acme, ".git", "info"), 0o750); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		target string
	}{
		{"foreign-sk", foreignTarget},
		{"mismatched-sk", otherSkill},
		{"traversal-sk", filepath.Join(paths.Sources, "knowledge", "skills") + "/../evil"},
	}
	for _, tc := range cases {
		if err := os.Symlink(tc.target, filepath.Join(skillsDir, tc.name)); err != nil {
			t.Fatalf("symlink %s: %v", tc.name, err)
		}
	}

	plan := PlanMachine(home, Desired{}, []string{paths.Sources, paths.BuiltinSkills}, []Checkout{{
		Name: "acme",
		Dir:  acme,
		Tracked: []string{
			".agents/skills/foreign-sk",
			".agents/skills/mismatched-sk",
			".agents/skills/traversal-sk",
		},
	}}, filepath.Dir(paths.State))
	for _, tc := range cases {
		wantSubstr := "skill " + tc.name + " skipped: external symlink"
		foundConflict := false
		for _, c := range plan.Conflicts {
			if strings.Contains(c, wantSubstr) {
				foundConflict = true
				break
			}
		}
		if !foundConflict {
			t.Errorf("expected conflict containing %q, got conflicts=%v", wantSubstr, plan.Conflicts)
		}
		foundTyped := false
		for _, tp := range plan.Typed {
			if sk, ok := tp.Kind.(catalog.ProblemSkillSkipped); ok && sk.Name == tc.name && strings.Contains(tp.Text, "external symlink") {
				foundTyped = true
				break
			}
		}
		if !foundTyped {
			t.Errorf("expected typed ProblemSkillSkipped(%q) with external symlink, got %+v", tc.name, plan.Typed)
		}
	}
}

func TestPlanProjectCheckoutsIgnoresUntrackedExternalSymlinksAndPreservesThem(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o750); err != nil {
		t.Fatal(err)
	}

	siblingTarget := filepath.Join(t.TempDir(), "sibling-repo", ".agents", "skills", "ext-skill")
	if err := os.MkdirAll(siblingTarget, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siblingTarget, "SKILL.md"), []byte("---\nname: ext-skill\ndescription: External\n---\n# ext\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	acme := filepath.Join(home, "Projects", "acme")
	if err := os.MkdirAll(filepath.Join(acme, ".git", "info"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".agents/skills", ".claude/skills"} {
		dir := filepath.Join(acme, filepath.FromSlash(rel))
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(siblingTarget, filepath.Join(dir, "ext-skill")); err != nil {
			t.Fatal(err)
		}
	}

	// Untracked external symlinks in both .agents/skills/ and .claude/skills/ produce
	// 0 conflicts / 0 ProblemSkillSkipped and stay untouched on disk.
	plan := PlanMachine(
		home,
		Desired{},
		[]string{paths.Sources, paths.BuiltinSkills},
		[]Checkout{{Name: "acme", Dir: acme, Tracked: []string{"README.md"}}},
		filepath.Dir(paths.State),
	)
	if len(plan.Conflicts) != 0 || len(plan.Typed) != 0 {
		t.Fatalf("expected 0 conflicts/typed for untracked external symlinks, got conflicts=%v typed=%+v", plan.Conflicts, plan.Typed)
	}
	res := ApplyPlan(plan, NewKeeper(paths.Replaced, home, 1700000020))
	if res.Failed {
		t.Fatalf("ApplyPlan failed: %v", res.Problems)
	}
	for _, rel := range []string{".agents/skills/ext-skill", ".claude/skills/ext-skill"} {
		got, err := os.Readlink(filepath.Join(acme, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("expected external symlink %s preserved: %v", rel, err)
		}
		if got != siblingTarget {
			t.Fatalf("%s -> %q, want %q", rel, got, siblingTarget)
		}
	}
}

func TestPlanProjectCheckoutsCleansDanglingManagedOnlyProjectsSymlinksOnDelete(t *testing.T) {
	home := t.TempDir()
	paths := NewPaths(home)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o750); err != nil {
		t.Fatal(err)
	}

	skillSrc := filepath.Join(paths.Sources, "knowledge", "skills", "retired-skill")
	if err := os.MkdirAll(skillSrc, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillSrc, "SKILL.md"), []byte("---\nname: retired-skill\ndescription: Scoped\n---\n# retired\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	acme := filepath.Join(home, "Projects", "acme")
	if err := os.MkdirAll(filepath.Join(acme, ".git", "info"), 0o750); err != nil {
		t.Fatal(err)
	}

	managedRoots := []string{paths.Sources, paths.BuiltinSkills, paths.BuiltinT3Themes}
	stateDir := filepath.Dir(paths.State)
	checkouts := []Checkout{{Name: "acme", Dir: acme}}
	onlyAcme := []kernel.Slug{"acme"}
	desired := Desired{
		Skills: []DesiredSkill{{
			Name:      "retired-skill",
			SourceDir: skillSrc,
			Placement: catalog.Placement{OnlyProjects: &onlyAcme},
		}},
	}

	// Pass 1: place managed only_projects symlinks and .git/info/exclude entries.
	plan1 := PlanMachine(home, desired, managedRoots, checkouts, stateDir)
	if len(plan1.Conflicts) != 0 || len(plan1.Typed) != 0 {
		t.Fatalf("pass 1 unexpected conflicts=%v typed=%+v", plan1.Conflicts, plan1.Typed)
	}
	if res1 := ApplyPlan(plan1, NewKeeper(paths.Replaced, home, 1700000030)); res1.Failed {
		t.Fatalf("pass 1 ApplyPlan failed: %v", res1.Problems)
	}

	// Delete the source skill directory so both project symlinks become dangling.
	if err := os.RemoveAll(skillSrc); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".agents/skills/retired-skill", ".claude/skills/retired-skill"} {
		full := filepath.Join(acme, filepath.FromSlash(rel))
		if _, err := os.Lstat(full); err != nil {
			t.Fatalf("expected dangling symlink %s before cleanup: %v", rel, err)
		}
		if _, err := os.Stat(full); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be dangling, stat err=%v", rel, err)
		}
	}

	// Pass 2: skill is gone from Desired — cleanly unlinks both dangling symlinks
	// and removes the managed .git/info/exclude block with 0 conflicts / 0 typed problems.
	plan2 := PlanMachine(home, Desired{}, managedRoots, checkouts, stateDir)
	if len(plan2.Conflicts) != 0 || len(plan2.Typed) != 0 {
		t.Fatalf("pass 2 unexpected conflicts=%v typed=%+v", plan2.Conflicts, plan2.Typed)
	}
	if res2 := ApplyPlan(plan2, NewKeeper(paths.Replaced, home, 1700000031)); res2.Failed {
		t.Fatalf("pass 2 ApplyPlan failed: %v", res2.Problems)
	}
	for _, rel := range []string{".agents/skills/retired-skill", ".claude/skills/retired-skill"} {
		if _, err := os.Lstat(filepath.Join(acme, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("expected dangling symlink %s removed, lstat err=%v", rel, err)
		}
	}
	excludeRaw, err := os.ReadFile(filepath.Join(acme, ".git", "info", "exclude")) //nolint:gosec // test temp path
	if err != nil {
		t.Fatalf("read exclude: %v", err)
	}
	if strings.Contains(string(excludeRaw), "retired-skill") || strings.Contains(string(excludeRaw), harness.ExcludeBegin) {
		t.Fatalf("expected exclude cleaned of retired-skill and empty managed block, got:\n%q", string(excludeRaw))
	}
}
