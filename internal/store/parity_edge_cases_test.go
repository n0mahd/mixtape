package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
)

func TestCatalogRequiresSkipAndInvalidPlacementsResilience(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	knowledge := filepath.Join(home, "Knowledge")

	mustWriteTestFile(t, filepath.Join(knowledge, "mixtape", "placements.toml"), "this is = [not valid toml")
	mustWriteTestFile(t, filepath.Join(knowledge, "skills", "needs-bin", "SKILL.md"),
		"---\nname: needs-bin\ndescription: Needs nonexistent tool\nmetadata:\n  openclaw:\n    requires:\n      bins:\n        - mixtape-nonexistent-binary-xyz-9999\n---\n\nBody.\n")

	cat := LoadCatalog(Sources{Home: home, Knowledge: knowledge})
	if cat.PlacementsError == nil {
		t.Fatalf("expected invalid placements.toml to record PlacementsError without crashing")
	}
	if len(cat.Skills) != 1 {
		t.Fatalf("expected 1 skill loaded despite bad placements.toml, got %d", len(cat.Skills))
	}
	AnnotateSkillSkips(&cat, func(string) bool { return false })
	if cat.Skills[0].Skipped == nil {
		t.Fatalf("expected AnnotateSkillSkips to flag missing binary requirement")
	}
}

func TestHookCarryBundlesSafeScriptAndRefusesKeyPlacesAndSecrets(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")

	// 1. Safe standalone script inside ~/.claude/hooks/ -> carried and command rewritten.
	safeScript := filepath.Join(home, ".claude", "hooks", "check.py")
	mustWriteTestFile(t, safeScript, "#!/usr/bin/env python3\nprint('ok')\n")
	carried := CarryHook(home, "python3 ~/.claude/hooks/check.py --strict")
	if carried.File == nil || carried.MachineOnly != nil {
		t.Fatalf("expected safe script to be carried, got %+v", carried)
	}
	if !strings.Contains(carried.Command, catalog.OwnFolder) {
		t.Fatalf("expected rewritten command to reference OwnFolder, got %q", carried.Command)
	}

	// 2. Script inside ~/.ssh/ (key place) MUST be refused and marked MachineOnly.
	sshScript := filepath.Join(home, ".ssh", "hook.sh")
	mustWriteTestFile(t, sshScript, "#!/bin/sh\necho hi\n")
	sshCarry := CarryHook(home, "sh ~/.ssh/hook.sh")
	if sshCarry.File != nil || sshCarry.MachineOnly == nil {
		t.Fatalf("expected ~/.ssh script to be refused from carrying, got %+v", sshCarry)
	}

	// 3. Script holding a secret MUST NOT be carried into git.
	fakeKey := strings.Join([]string{"sk", "proj", "AbCdEfGhIjKlMnOpQrStUvWxYz1234567890AbCdEfGh"}, "-")
	secretScript := filepath.Join(home, ".claude", "hooks", "leaky.sh")
	mustWriteTestFile(t, secretScript, "#!/bin/sh\nexport OPENAI_API_KEY="+fakeKey+"\n")
	secCarry := CarryHook(home, "sh ~/.claude/hooks/leaky.sh")
	if secCarry.File != nil || secCarry.MachineOnly == nil {
		t.Fatalf("expected secret-bearing script to be refused from carrying, got %+v", secCarry)
	}
}

func TestSubagentsListReadAndOutsideDiscovery(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	knowledge := filepath.Join(home, "Knowledge")

	mustWriteTestFile(t, filepath.Join(knowledge, "agents", "reviewer.md"),
		"---\nname: reviewer\ndescription: Reviews code carefully\n---\n\nCheck edge cases.\n")
	mustWriteTestFile(t, filepath.Join(home, ".claude", "agents", "local-helper.md"),
		"---\nname: local-helper\ndescription: Local outside subagent\n---\n\nAssist locally.\n")

	stored := ListSubagents(knowledge)
	if len(stored) != 1 || stored[0].Name != "reviewer" {
		t.Fatalf("ListSubagents = %+v", stored)
	}
	if !SubagentExists(knowledge, "reviewer") {
		t.Fatalf("SubagentExists(reviewer) = false")
	}
	content, err := ReadSubagent(knowledge, "reviewer")
	if err != nil || !strings.Contains(content, "Check edge cases.") {
		t.Fatalf("ReadSubagent = (%q, %v)", content, err)
	}

	outside := OutsideSubagentsForMachine(home, knowledge, catalog.Keep{}, "box-1")
	if len(outside) != 1 || outside[0].Name != "local-helper" {
		t.Fatalf("OutsideSubagentsForMachine = %+v", outside)
	}
}

func TestArtifactMirrorCleansStaleSealedStagingAndRefusesSymlinkSlot(t *testing.T) {
	tmp := t.TempDir()
	mirrorRoot := filepath.Join(tmp, "mirror")
	t.Cleanup(func() { removeSealedQuiet(mirrorRoot) })

	// Create a stale sealed staging directory before OpenArtifactMirror.
	stale := filepath.Join(mirrorRoot, "demo", ".v1.tmp.99999")
	mustWriteTestFile(t, filepath.Join(stale, "index.html"), "stale")
	if err := safefs.SealReadOnly(stale); err != nil {
		t.Fatalf("SealReadOnly stale: %v", err)
	}

	m, err := OpenArtifactMirror(mirrorRoot)
	if err != nil {
		t.Fatalf("OpenArtifactMirror: %v", err)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("expected OpenArtifactMirror to clean stale sealed staging dir, stat err=%v", err)
	}
	if err := m.SetEtag(`"etag-42"`); err != nil {
		t.Fatalf("SetEtag: %v", err)
	}
	if got := MirrorEtagAt(mirrorRoot); got != `"etag-42"` {
		t.Fatalf("MirrorEtagAt = %q", got)
	}
}

func TestBoardStorePreviewCapSymlinkRefusalAndWorktreeBridgeSafety(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")
	bs, err := OpenFSBoardStore(stateDir)
	if err != nil {
		t.Fatalf("OpenFSBoardStore: %v", err)
	}

	// Store 66 previews for one machine; cap must prune down to 64!
	for i := range 66 {
		data := []byte(fmt.Sprintf("img-%03d", i))
		sum := sha256.Sum256(data)
		name := fmt.Sprintf("preview-%03d.png", i)
		if spErr := bs.StorePreview("host-cap", name, data, hex.EncodeToString(sum[:])); spErr != nil {
			t.Fatalf("StorePreview %d: %v", i, spErr)
		}
	}
	entries, err := os.ReadDir(filepath.Join(stateDir, "board", "previews", "host-cap"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > maxBoardPreviewsPerHost {
		t.Fatalf("expected preview count <= %d, got %d", maxBoardPreviewsPerHost, len(entries))
	}

	// Symlinked preview file must be refused by ReadPreview.
	outside := filepath.Join(tmp, "outside.png")
	mustWriteTestFile(t, outside, "secret-img")
	if err := os.Symlink(outside, filepath.Join(stateDir, "board", "previews", "host-cap", "evil.png")); err != nil {
		t.Fatal(err)
	}
	if _, err := bs.ReadPreview("host-cap", "evil.png"); err == nil {
		t.Fatalf("expected ReadPreview to refuse symlink")
	}

	// RemoveMachine cleans up previews directory too.
	if !bs.RemoveMachine("host-cap") {
		t.Fatalf("expected RemoveMachine(host-cap) = true")
	}
	if _, err := os.Lstat(filepath.Join(stateDir, "board", "previews", "host-cap")); !os.IsNotExist(err) {
		t.Fatalf("expected host-cap previews dir removed")
	}

	// Worktree commondir symlink refusal for SyncProjectInstructionBridges.
	fakeWorktree := filepath.Join(tmp, "wt")
	realGitDir := filepath.Join(tmp, "real-gitdir")
	realCommon := filepath.Join(tmp, "real-common")
	if err := os.MkdirAll(fakeWorktree, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(realGitDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(realCommon, 0o750); err != nil {
		t.Fatal(err)
	}
	symCommon := filepath.Join(tmp, "sym-common")
	if err := os.Symlink(realCommon, symCommon); err != nil {
		t.Fatal(err)
	}
	mustWriteTestFile(t, filepath.Join(fakeWorktree, ".git"), "gitdir: "+realGitDir+"\n")
	mustWriteTestFile(t, filepath.Join(realGitDir, "commondir"), symCommon+"\n")
	mustWriteTestFile(t, filepath.Join(fakeWorktree, "AGENTS.md"), "# WT\n")

	if _, err := SyncProjectInstructionBridges(fakeWorktree, []BridgeSpec{
		{Name: "CLAUDE.md", Target: "AGENTS.md", Kind: catalog.BridgeClaudeImport{}},
	}); err == nil {
		t.Fatalf("expected SyncProjectInstructionBridges to refuse symlinked commondir")
	}

	// Verify kernel.NewSlug still works with DiscoverProjects.
	projectsRoot := filepath.Join(tmp, "Projects")
	projRepo := filepath.Join(projectsRoot, "my-app")
	initTestRepo(t, projRepo)
	mustWriteTestFile(t, filepath.Join(projRepo, "AGENTS.md"), "# My App\n")
	discovered, _ := DiscoverProjects(projectsRoot)
	if len(discovered) != 1 || discovered[0].Name != kernel.Slug("my-app") {
		t.Fatalf("DiscoverProjects = %+v", discovered)
	}
}

func TestLinkProjectSkillAndInstructionBridgesCreateMissingLeafDirs(t *testing.T) {
	tmp := t.TempDir()

	// Scenario 1: repo/.claude exists without .claude/skills/ -> LinkProjectSkillForClaude succeeds.
	repo1 := filepath.Join(tmp, "repo-claude")
	initTestRepo(t, repo1)
	if err := os.MkdirAll(filepath.Join(repo1, ".claude"), 0o750); err != nil {
		t.Fatal(err)
	}
	mustWriteTestFile(t, filepath.Join(repo1, ".agents", "skills", "demo-skill", "SKILL.md"), "---\nname: demo-skill\n---\n")

	slug, err := kernel.NewSlug("demo-skill")
	if err != nil {
		t.Fatal(err)
	}
	linked, err := LinkProjectSkillForClaude(repo1, slug)
	if err != nil || !linked {
		t.Fatalf("LinkProjectSkillForClaude with existing .claude/ and missing skills/ = (%v, %v)", linked, err)
	}
	if state := ProjectClaudeLinkState(repo1, slug); state != ClaudeLinkLinked {
		t.Fatalf("ProjectClaudeLinkState = %v, want ClaudeLinkLinked", state)
	}

	// Symlinked .claude/ must still be refused.
	repoSym := filepath.Join(tmp, "repo-sym")
	initTestRepo(t, repoSym)
	outsideDir := filepath.Join(tmp, "outside-claude")
	if mkErr := os.MkdirAll(outsideDir, 0o750); mkErr != nil {
		t.Fatal(mkErr)
	}
	if linkErr := os.Symlink(outsideDir, filepath.Join(repoSym, ".claude")); linkErr != nil {
		t.Fatal(linkErr)
	}
	if _, symErr := LinkProjectSkillForClaude(repoSym, slug); symErr == nil {
		t.Fatalf("expected LinkProjectSkillForClaude to refuse symlinked .claude/")
	}

	// Scenario 2: commonDir (.git) exists without info/ -> SyncProjectInstructionBridges succeeds.
	repo2 := filepath.Join(tmp, "repo-no-info")
	initTestRepo(t, repo2)
	if rmErr := os.RemoveAll(filepath.Join(repo2, ".git", "info")); rmErr != nil {
		t.Fatal(rmErr)
	}
	mustWriteTestFile(t, filepath.Join(repo2, "AGENTS.md"), "# Rules\n")

	res, err := SyncProjectInstructionBridges(repo2, []BridgeSpec{
		{Name: "CLAUDE.md", Target: "AGENTS.md", Kind: catalog.BridgeClaudeImport{}},
	})
	if err != nil {
		t.Fatalf("SyncProjectInstructionBridges with missing .git/info/ failed: %v", err)
	}
	if len(res.Created) != 1 || res.Created[0] != "CLAUDE.md" {
		t.Fatalf("unexpected BridgeSyncResult: %+v", res)
	}
	if _, statErr := os.Lstat(filepath.Join(repo2, ".git", "info", "exclude")); statErr != nil {
		t.Fatalf("expected .git/info/exclude to be created: %v", statErr)
	}
}

func TestParseTOMLRefusesDeepDottedKeyPath(t *testing.T) {
	deepKey := strings.Repeat("a.", maxTOMLDepth) + "leaf"
	if _, err := parseTOML(deepKey + " = 1\n"); err == nil {
		t.Fatalf("expected parseTOML to reject dotted key with %d segments", maxTOMLDepth+1)
	}
	if _, err := parseTOML("[" + deepKey + "]\nk = 1\n"); err == nil {
		t.Fatalf("expected parseTOML to reject table header with %d segments", maxTOMLDepth+1)
	}

	okKey := strings.Repeat("a.", maxTOMLDepth-1) + "leaf"
	if _, err := parseTOML(okKey + " = 1\n"); err != nil {
		t.Fatalf("expected parseTOML to accept dotted key with %d segments: %v", maxTOMLDepth, err)
	}
}

func TestReadSkillViewFileAllowsDotFolderRelAndRefusesTraversalAndSymlinks(t *testing.T) {
	root := t.TempDir()
	mustWriteTestFile(t, filepath.Join(root, "memory", "deploy-notes.md"), "# Deploy\nRun the tests first.\n")
	mustWriteTestFile(t, filepath.Join(root, ".env"), "SECRET=1\n")
	if err := os.Symlink(filepath.Join(root, ".env"), filepath.Join(root, "memory", "leak.md")); err != nil {
		t.Fatal(err)
	}

	got, err := ReadSkillViewFile(root, ".", "memory/deploy-notes.md", 1<<20)
	if err != nil {
		t.Fatalf("ReadSkillViewFile with dot folderRel failed: %v", err)
	}
	if !strings.Contains(string(got), "Run the tests first.") {
		t.Fatalf("unexpected content: %q", string(got))
	}

	for _, bad := range []string{"../etc/passwd", ".git/config", "memory/leak.md", "", "."} {
		if _, bErr := ReadSkillViewFile(root, ".", bad, 1<<20); bErr == nil {
			t.Fatalf("expected ReadSkillViewFile(., %q) to fail", bad)
		}
	}
}
