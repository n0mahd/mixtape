//go:build unix

package git_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/safefs"
)

func TestTrailersAndOIDValidation(t *testing.T) {
	if got := git.WithMixtapeTrailer("Edit a\n\n"); got != "Edit a\n\nMixtape-Change: hub" {
		t.Fatalf("WithMixtapeTrailer = %q", got)
	}
	// Idempotent when any Mixtape-Change trailer is already present.
	existing := "Edit a\n\nMixtape-Change: mcp"
	if got := git.WithMixtapeTrailer(existing); got != existing {
		t.Fatalf("WithMixtapeTrailer idempotent = %q", got)
	}
	if got := git.WithAutoUpdateTrailer("Update skill"); got != "Update skill\n\nMixtape-Change: auto-update" {
		t.Fatalf("WithAutoUpdateTrailer = %q", got)
	}
	if got := git.WithProposalTrailer("Import note"); got != "Import note\n\nMixtape-Change: proposal" {
		t.Fatalf("WithProposalTrailer = %q", got)
	}
	if got := git.WithCLITrailer("CLI edit", "tok_123-abc!@#"); got != "CLI edit\n\nMixtape-Change: cli\nMixtape-Cli-Token: tok123abc" {
		t.Fatalf("WithCLITrailer = %q", got)
	}
	if got := git.WithCLITrailer("CLI edit", "!!!"); got != "CLI edit\n\nMixtape-Change: cli" {
		t.Fatalf("WithCLITrailer empty sanitized = %q", got)
	}
	if got := git.WithMCPTrailer("MCP edit", "  dev\x00\nbox  "); got != "MCP edit\n\nMixtape-Change: mcp\nMixtape-Machine: devbox" {
		t.Fatalf("WithMCPTrailer = %q", got)
	}
	if got := git.WithMCPTrailer("MCP edit", "\x00\x01"); got != "MCP edit\n\nMixtape-Change: mcp" {
		t.Fatalf("WithMCPTrailer empty sanitized = %q", got)
	}
	if git.ChangeAgentSync != "agent-sync" || git.TrailerAgent != "Mixtape-Agent" {
		t.Fatalf("agent sync trailer constants = (%q, %q)", git.ChangeAgentSync, git.TrailerAgent)
	}
	if got := git.WithAgentSyncTrailer("Sync workspace", "  openbot\x00\n-main  "); got != "Sync workspace\n\nMixtape-Change: agent-sync\nMixtape-Agent: openbot-main" {
		t.Fatalf("WithAgentSyncTrailer = %q", got)
	}
	if got := git.WithAgentSyncTrailer("Sync workspace", "UPPER_bot-1!@# space"); got != "Sync workspace\n\nMixtape-Change: agent-sync\nMixtape-Agent: bot-1space" {
		t.Fatalf("WithAgentSyncTrailer slug filter = %q", got)
	}
	if got := git.WithAgentSyncTrailer("Sync workspace", "\x00\nUPPER_!@#"); got != "Sync workspace\n\nMixtape-Change: agent-sync" {
		t.Fatalf("WithAgentSyncTrailer empty sanitized = %q", got)
	}
	if got := git.WithAgentSyncTrailer("Sync workspace", strings.Repeat("a", 80)); got != "Sync workspace\n\nMixtape-Change: agent-sync\nMixtape-Agent: "+strings.Repeat("a", 64) {
		t.Fatalf("WithAgentSyncTrailer length cap = %q", got)
	}
	if got := git.WithAgentSyncTrailer(existing, "openbot-main"); got != existing {
		t.Fatalf("WithAgentSyncTrailer idempotent = %q", got)
	}

	if err := git.CheckOID(strings.Repeat("a", 40)); err != nil {
		t.Fatalf("40-char OID rejected: %v", err)
	}
	if err := git.CheckOID(strings.Repeat("0123456789abcdef", 4)); err != nil {
		t.Fatalf("64-char OID rejected: %v", err)
	}
	for _, bad := range []string{"", "HEAD", "--all", strings.Repeat("A", 40), strings.Repeat("a", 39), strings.Repeat("g", 40)} {
		if err := git.CheckOID(bad); !errors.Is(err, git.ErrInvalidPath) {
			t.Fatalf("CheckOID(%q) = %v, want ErrInvalidPath", bad, err)
		}
	}
}

func TestInitStarterAndRefusesNonEmptyDir(t *testing.T) {
	tmp := t.TempDir()
	starterDir := filepath.Join(tmp, "knowledge")
	repo, err := git.InitStarter(starterDir)
	if err != nil {
		t.Fatalf("InitStarter: %v", err)
	}
	branch, err := repo.CurrentBranch()
	if err != nil || branch != "main" {
		t.Fatalf("CurrentBranch = (%q, %v), want main", branch, err)
	}
	for _, rel := range []string{"AGENTS.md", "skills/.gitkeep", "memory/.gitkeep", "hooks/.gitkeep", "agents/.gitkeep"} {
		if _, statErr := os.Stat(filepath.Join(starterDir, rel)); statErr != nil {
			t.Fatalf("expected %s to exist: %v", rel, statErr)
		}
	}
	// Refuses non-empty directory.
	if _, err := git.InitStarter(starterDir); !errors.Is(err, git.ErrNotARepo) {
		t.Fatalf("InitStarter on non-empty dir = %v, want ErrNotARepo", err)
	}
}

func TestInitStarterRefusesSymlinkedAncestor(t *testing.T) {
	tmp := t.TempDir()
	realDir := filepath.Join(tmp, "real")
	if err := os.Mkdir(realDir, 0o750); err != nil {
		t.Fatalf("mkdir real: %v", err)
	}
	linkDir := filepath.Join(tmp, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("symlink link: %v", err)
	}
	if _, err := git.InitStarter(filepath.Join(linkDir, "sub")); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("InitStarter through symlinked ancestor = %v, want safefs.ErrSymlink", err)
	}
	if _, statErr := os.Lstat(filepath.Join(realDir, "sub")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("InitStarter created directory through symlink target: statErr = %v", statErr)
	}
}

func TestAppliedTreeAndCorruptPackRejectionAndDropPack(t *testing.T) {
	tmp := t.TempDir()
	registerUnsealCleanup(t, tmp)
	src := fixture(t)
	tree := shTrim(t, src, "rev-parse", "HEAD^{tree}")

	hub, err := git.Open(src)
	if err != nil {
		t.Fatalf("Open hub: %v", err)
	}
	tp, err := hub.PackTree(tree, git.MaxPackBytes)
	if err != nil {
		t.Fatalf("PackTree: %v", err)
	}
	pack := readPackAll(t, tp)

	copyDir := filepath.Join(tmp, "copy")
	copyRepo, err := git.InitOrOpen(copyDir)
	if err != nil {
		t.Fatalf("InitOrOpen: %v", err)
	}
	if _, ok, aErr := copyRepo.AppliedTree(); aErr != nil || ok {
		t.Fatalf("initial AppliedTree = (%v, %v), want false", ok, aErr)
	}

	// Corrupt pack is rejected cleanly by ImportVerifiedPack without polluting copyRepo.
	corrupt := append([]byte(nil), pack...)
	corrupt[len(corrupt)-1] ^= 0xff
	if vErr := copyRepo.ImportVerifiedPack(bytes.NewReader(corrupt), tree, 1<<20, git.DefaultTreeLimits); vErr == nil {
		t.Fatal("expected corrupt pack to fail ImportVerifiedPack")
	}
	// Also verify direct ImportPack rejects corrupt packs (in a separate scratch repo).
	corruptRepo, err := git.InitOrOpen(filepath.Join(tmp, "corrupt-copy"))
	if err != nil {
		t.Fatalf("InitOrOpen corrupt-copy: %v", err)
	}
	if _, cErr := corruptRepo.ImportPack(bytes.NewReader(corrupt), 1<<20); cErr == nil {
		t.Fatal("expected corrupt pack to fail ImportPack")
	}

	// Named import + DropPack removes all pack files cleanly.
	name, err := copyRepo.ImportVerifiedPackNamed(bytes.NewReader(pack), tree, 1<<20, git.DefaultTreeLimits)
	if err != nil {
		t.Fatalf("ImportVerifiedPackNamed: %v", err)
	}
	if dropErr := copyRepo.DropPack(name); dropErr != nil {
		t.Fatalf("DropPack: %v", dropErr)
	}
	packEntries, err := os.ReadDir(filepath.Join(copyDir, ".git", "objects", "pack"))
	if err != nil {
		t.Fatalf("readdir pack: %v", err)
	}
	if len(packEntries) != 0 {
		var names []string
		for _, e := range packEntries {
			names = append(names, e.Name())
		}
		t.Fatalf("expected 0 pack files after DropPack, got %v", names)
	}

	// Re-import, commit for tree, checkout detached, verify refs/mixtape/applied and AppliedTree.
	if impErr := copyRepo.ImportVerifiedPack(bytes.NewReader(pack), tree, 1<<20, git.DefaultTreeLimits); impErr != nil {
		t.Fatalf("re-import: %v", impErr)
	}
	commit, err := copyRepo.CommitForTree(tree)
	if err != nil {
		t.Fatalf("CommitForTree: %v", err)
	}
	if coErr := copyRepo.CheckoutDetached(commit, func([]git.LocalChange) error { return nil }); coErr != nil {
		t.Fatalf("CheckoutDetached: %v", coErr)
	}
	if gotRef := shTrim(t, copyDir, "rev-parse", git.AppliedRef); gotRef != commit {
		t.Fatalf("%s = %q, want %q", git.AppliedRef, gotRef, commit)
	}
	gotTree, ok, err := copyRepo.AppliedTree()
	if err != nil || !ok || gotTree != tree {
		t.Fatalf("AppliedTree = (%q, %v, %v), want %q", gotTree, ok, err, tree)
	}
}

func TestExtractTreeSafeWorkingTreeExtractionAndRefusals(t *testing.T) {
	// 1. Valid tree with regular and executable files extracts cleanly via safefs.
	src := fixture(t)
	script := filepath.Join(src, "hooks", "run.sh")
	writeFile(t, script, "#!/bin/sh\necho ok\n")
	//nolint:gosec // G302: executable test script to verify 0755 extraction.
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatalf("chmod run.sh: %v", err)
	}
	sh(t, src, "add", "-A")
	sh(t, src, "commit", "-q", "-m", "add script")
	tree := shTrim(t, src, "rev-parse", "HEAD^{tree}")

	repo, err := git.Open(src)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	dest := filepath.Join(t.TempDir(), "extracted")
	if extErr := repo.ExtractTree(tree, dest, git.DefaultTreeLimits); extErr != nil {
		t.Fatalf("ExtractTree: %v", extErr)
	}
	if got := readFileStr(t, filepath.Join(dest, "a.md")); got != "a.md v1\n" {
		t.Fatalf("extracted a.md = %q", got)
	}
	info, err := os.Stat(filepath.Join(dest, "hooks", "run.sh"))
	if err != nil {
		t.Fatalf("stat run.sh: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected run.sh to remain executable, mode=%o", info.Mode().Perm())
	}

	// 2. Refuses any symlink (even an intra-tree relative symlink).
	symSrc, symTree := committedTree(t, func(root string) {
		if sErr := os.Symlink("a.md", filepath.Join(root, "alias.md")); sErr != nil {
			t.Fatalf("symlink: %v", sErr)
		}
	})
	symRepo, err := git.Open(symSrc)
	if err != nil {
		t.Fatalf("Open symSrc: %v", err)
	}
	symDest := filepath.Join(t.TempDir(), "sym-out")
	if extErr := symRepo.ExtractTree(symTree, symDest, git.DefaultTreeLimits); !errors.Is(extErr, git.ErrUnsafeTree) {
		t.Fatalf("ExtractTree with symlink = %v, want ErrUnsafeTree", extErr)
	}
	if _, statErr := os.Lstat(symDest); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("ExtractTree created destination despite symlink refusal: statErr = %v", statErr)
	}

	// 3. Refuses symlinked destination ancestor via internal/safefs.
	tmp := t.TempDir()
	realDir := filepath.Join(tmp, "real")
	if err := os.Mkdir(realDir, 0o750); err != nil {
		t.Fatalf("mkdir real: %v", err)
	}
	linkDir := filepath.Join(tmp, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("symlink link: %v", err)
	}
	if extErr := repo.ExtractTree(tree, filepath.Join(linkDir, "sub"), git.DefaultTreeLimits); !errors.Is(extErr, safefs.ErrSymlink) {
		t.Fatalf("ExtractTree through symlinked ancestor = %v, want safefs.ErrSymlink", extErr)
	}
}

func TestRecoverHandlesLeftUnkeptAndInterruptedCheckout(t *testing.T) {
	tmp := t.TempDir()
	registerUnsealCleanup(t, tmp)
	copyDir, _, first, second := copyAtFirst(t, tmp)

	// Simulate an interrupted checkout: copyDir has .git with index.mixtape-old + mixtape-undo,
	// pointing to an aside directory that holds the old tree without .git.
	asideName := ".src.mixtape-999-0"
	asidePath := filepath.Join(filepath.Dir(copyDir), asideName)
	if err := os.MkdirAll(asidePath, 0o750); err != nil {
		t.Fatalf("mkdir aside: %v", err)
	}
	writeFile(t, filepath.Join(asidePath, "a"), "old-tree-content")

	liveGit := filepath.Join(copyDir, ".git")
	indexData := readFileStr(t, filepath.Join(liveGit, "index"))
	writeFile(t, filepath.Join(liveGit, "index.mixtape-old"), indexData)
	writeFile(t, filepath.Join(liveGit, "mixtape-undo"), "head="+first+"\napplied="+first+"\ntree="+asideName+"\n")

	// Also place a Left aside and an Unkept aside beside copyDir.
	leftAside := filepath.Join(filepath.Dir(copyDir), ".src.mixtape-999-1")
	unkeptAside := filepath.Join(filepath.Dir(copyDir), ".src.mixtape-unkept-999-2")
	if err := os.MkdirAll(leftAside, 0o750); err != nil {
		t.Fatalf("mkdir left: %v", err)
	}
	if err := os.MkdirAll(unkeptAside, 0o750); err != nil {
		t.Fatalf("mkdir unkept: %v", err)
	}
	_ = second

	recovered := git.Recover(copyDir, func([]git.LocalChange) error { return nil })
	if len(recovered) != 3 {
		t.Fatalf("Recover = %+v, want 3 outcomes", recovered)
	}
	if u, ok := recovered[0].(git.RecoveredUndone); !ok || u.Path != asidePath {
		t.Fatalf("recovered[0] = %+v, want RecoveredUndone(%s)", recovered[0], asidePath)
	}
	if l, ok := recovered[1].(git.RecoveredLeft); !ok || l.Path != leftAside {
		t.Fatalf("recovered[1] = %+v, want RecoveredLeft(%s)", recovered[1], leftAside)
	}
	if u, ok := recovered[2].(git.RecoveredUnkept); !ok || u.Path != unkeptAside {
		t.Fatalf("recovered[2] = %+v, want RecoveredUnkept(%s)", recovered[2], unkeptAside)
	}
	if got := readFileStr(t, filepath.Join(copyDir, "a")); got != "old-tree-content" {
		t.Fatalf("restored tree content = %q, want old-tree-content", got)
	}
}

func TestUnpushedTouchingAndIsPushedWith(t *testing.T) {
	dir := fixture(t)
	remote := t.TempDir()
	sh(t, remote, "init", "--quiet", "--bare")
	sh(t, dir, "remote", "add", "origin", remote)
	sh(t, dir, "push", "-q", "-u", "origin", "main")

	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	writeFile(t, filepath.Join(dir, "a.md"), "a v2\n")
	c1, err := repo.CommitFile("a.md", "Touch a", "")
	if err != nil {
		t.Fatalf("CommitFile c1: %v", err)
	}
	writeFile(t, filepath.Join(dir, "b.md"), "b v2\n")
	c2, err := repo.CommitFile("b.md", "Touch b", "")
	if err != nil {
		t.Fatalf("CommitFile c2: %v", err)
	}

	touchA, err := repo.UnpushedTouchingTo(c2, "a.md")
	if err != nil || len(touchA) != 1 || touchA[0] != c1 {
		t.Fatalf("UnpushedTouchingTo(a.md) = (%+v, %v), want [%s]", touchA, err, c1)
	}
	info, err := repo.RemoteInfo()
	if err != nil {
		t.Fatalf("RemoteInfo: %v", err)
	}
	touchAWith, err := repo.UnpushedTouchingWith(&info, c2, "a.md")
	if err != nil || len(touchAWith) != 1 || touchAWith[0] != c1 {
		t.Fatalf("UnpushedTouchingWith(a.md) = (%+v, %v), want [%s]", touchAWith, err, c1)
	}
	if pushed, ok, pErr := repo.IsPushedWith(&info, c2); pErr != nil || !ok || pushed {
		t.Fatalf("IsPushedWith(c2) = (%v, %v, %v), want (false, true, nil)", pushed, ok, pErr)
	}
	if info.Upstream == nil {
		t.Fatal("expected Upstream in RemoteInfo")
	}
	if pushed, ok, pErr := repo.IsPushedWith(&info, info.Upstream.Commit); pErr != nil || !ok || !pushed {
		t.Fatalf("IsPushedWith(upstream) = (%v, %v, %v), want (true, true, nil)", pushed, ok, pErr)
	}
}
