package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/harness"
)

func TestEnsurePrivateDirRefusesSymlinkParentAndLeaf(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o750); err != nil { //nolint:gosec // test non-0700 target mode
		t.Fatal(err)
	}

	parentLink := filepath.Join(base, "parent-link")
	if err := os.Symlink(target, parentLink); err != nil {
		t.Fatal(err)
	}
	childUnderLink := filepath.Join(parentLink, "nested")
	if err := ensurePrivateDir(childUnderLink); err == nil {
		t.Fatalf("expected ensurePrivateDir to refuse symlinked parent %s", childUnderLink)
	}
	if _, err := os.Lstat(filepath.Join(target, "nested")); !os.IsNotExist(err) {
		t.Fatalf("expected no directory created inside symlink target, got err=%v", err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("expected symlink target mode to remain 0750, got err=%v mode=%o", err, info.Mode().Perm())
	}

	leafLink := filepath.Join(base, "leaf-link")
	if err := os.Symlink(target, leafLink); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(leafLink); err == nil {
		t.Fatalf("expected ensurePrivateDir to refuse symlinked leaf %s", leafLink)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("expected symlink target mode to remain 0750 after leaf refusal, got err=%v mode=%o", err, info.Mode().Perm())
	}
}

func TestCheckoutPreviewSourcesRefusesSymlinkDirs(t *testing.T) {
	manifest := crypto.Manifest{
		Number: 1,
		Sources: []crypto.Source{
			{
				ID:     crypto.SourceID{Kind: "knowledge"},
				Commit: "0000000000000000000000000000000000000000",
				Tree:   "0000000000000000000000000000000000000000",
			},
		},
	}

	t.Run("symlinked preview root", func(t *testing.T) {
		base := t.TempDir()
		target := filepath.Join(base, "real-target")
		if err := os.MkdirAll(target, 0o750); err != nil {
			t.Fatal(err)
		}
		previewLink := filepath.Join(base, "preview-link")
		if err := os.Symlink(target, previewLink); err != nil {
			t.Fatal(err)
		}
		paths := Paths{
			Home:    base,
			Sources: filepath.Join(base, "sources"),
			Preview: previewLink,
		}
		if _, err := checkoutPreviewSources(context.Background(), paths, manifest, nil); err == nil {
			t.Fatal("expected symlinked paths.Preview to be refused")
		}
		entries, err := os.ReadDir(target)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected symlink target to remain untouched, found entries: %v", entries)
		}
	})

	t.Run("symlinked prevDir leaf", func(t *testing.T) {
		base := t.TempDir()
		target := filepath.Join(base, "real-target")
		if err := os.MkdirAll(target, 0o750); err != nil {
			t.Fatal(err)
		}
		previewDir := filepath.Join(base, "preview")
		if err := os.MkdirAll(previewDir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(previewDir, "knowledge")); err != nil {
			t.Fatal(err)
		}
		paths := Paths{
			Home:    base,
			Sources: filepath.Join(base, "sources"),
			Preview: previewDir,
		}
		if _, err := checkoutPreviewSources(context.Background(), paths, manifest, nil); err == nil {
			t.Fatal("expected symlinked prevDir to be refused")
		}
		entries, err := os.ReadDir(target)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected symlink target to remain untouched, found entries: %v", entries)
		}
	})

	t.Run("skips non-home source kinds", func(t *testing.T) {
		base := t.TempDir()
		nonHomeManifest := crypto.Manifest{
			Number: 1,
			Sources: []crypto.Source{
				{
					ID:     crypto.SourceID{Kind: "other-kind"},
					Commit: "0000000000000000000000000000000000000000",
					Tree:   "0000000000000000000000000000000000000000",
				},
			},
		}
		paths := Paths{
			Home:    base,
			Sources: filepath.Join(base, "sources"),
			Preview: filepath.Join(base, "preview"),
		}
		dirs, err := checkoutPreviewSources(context.Background(), paths, nonHomeManifest, nil)
		if err != nil {
			t.Fatalf("expected non-home source kind to be skipped without error, got %v", err)
		}
		if len(dirs) != 0 {
			t.Fatalf("expected no dirs checked out for non-home source kind, got %v", dirs)
		}
	})
}

func TestReadDesiredHooksFailClosed(t *testing.T) {
	base := t.TempDir()
	knowledgeDir := filepath.Join(base, "knowledge")
	outsideScript := filepath.Join(base, "outside.sh")
	if err := os.WriteFile(outsideScript, []byte("#!/bin/sh\necho hi\n"), 0o700); err != nil { //nolint:gosec // test executable script
		t.Fatal(err)
	}

	// 1. Oversized hook script (> 2 MiB) must fail closed.
	oversizedDir := filepath.Join(knowledgeDir, "hooks", "oversized-hook")
	if err := os.MkdirAll(oversizedDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oversizedDir, "hook.toml"), []byte("event = \"post-tool-use\"\nrun = \"run.sh\"\ndescription = \"oversized hook test\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	big := append([]byte("#!/bin/sh\n"), bytes.Repeat([]byte("a"), 2*1024*1024+16)...)
	if err := os.WriteFile(filepath.Join(oversizedDir, "run.sh"), big, 0o700); err != nil { //nolint:gosec // test executable script
		t.Fatal(err)
	}

	// 2. Symlinked hook script must fail closed.
	symlinkDir := filepath.Join(knowledgeDir, "hooks", "symlink-hook")
	if err := os.MkdirAll(symlinkDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(symlinkDir, "hook.toml"), []byte("event = \"post-tool-use\"\nrun = \"run.sh\"\ndescription = \"symlink hook test\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideScript, filepath.Join(symlinkDir, "run.sh")); err != nil {
		t.Fatal(err)
	}

	desired := ReadDesired(knowledgeDir, "")
	if len(desired.Hooks) != 0 {
		t.Fatalf("expected both oversized and symlinked hooks to be skipped, got %+v", desired.Hooks)
	}

	skipped := map[string]bool{}
	for _, tp := range desired.Typed {
		if hs, ok := tp.Kind.(catalog.ProblemHookSkipped); ok {
			skipped[hs.Name] = true
		}
	}
	if !skipped["oversized-hook"] {
		t.Fatalf("expected ProblemHookSkipped for oversized-hook, problems=%v", desired.Problems)
	}
	if !skipped["symlink-hook"] {
		t.Fatalf("expected ProblemHookSkipped for symlink-hook, problems=%v", desired.Problems)
	}
}

func TestPlanMCPRefusesSymlinkAndCaseVariantRepoRoots(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o750); err != nil {
		t.Fatal(err)
	}
	knowledgeDir := filepath.Join(home, "Knowledge")
	managedDir := filepath.Join(home, ".local", "share", "mixtape", "sources", "knowledge")
	for _, d := range []string{
		filepath.Join(knowledgeDir, "scripts"),
		filepath.Join(managedDir, "scripts"),
		filepath.Join(home, "bin"),
	} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}

	// Real script inside Knowledge + symlink from ~/bin pointing to it.
	kScript := filepath.Join(knowledgeDir, "scripts", "srv.sh")
	if err := os.WriteFile(kScript, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test executable script
		t.Fatal(err)
	}
	symToKnowledge := filepath.Join(home, "bin", "sneaky-knowledge")
	if err := os.Symlink(kScript, symToKnowledge); err != nil {
		t.Fatal(err)
	}

	// Symlinked parent dir pointing into managed root with a non-existent child.
	symParentToManaged := filepath.Join(home, "bin", "managed-alias")
	if err := os.Symlink(managedDir, symParentToManaged); err != nil {
		t.Fatal(err)
	}
	symChildInManaged := filepath.Join(symParentToManaged, "scripts", "not-yet-created.sh")

	// Case-variant path targeting Knowledge (e.g. macOS case-insensitive FS bypass).
	caseVariantKnowledge := filepath.Join(home, "KNOWLEDGE", "scripts", "srv.sh")
	// Case-variant path targeting managed root.
	caseVariantManaged := filepath.Join(home, ".local", "share", "MIXTAPE", "sources", "knowledge", "scripts", "srv.sh")

	makeSrv := func(name, cmd string) catalog.LocalServer {
		slug, err := kernel.NewSlug(name)
		if err != nil {
			t.Fatal(err)
		}
		return catalog.LocalServer{
			Name:    slug,
			Command: cmd,
		}
	}

	desired := Desired{
		MCP: &MCPDesired{
			Local: []catalog.LocalServer{
				makeSrv("sym-knowledge", symToKnowledge),
				makeSrv("sym-managed", symChildInManaged),
				makeSrv("case-knowledge", caseVariantKnowledge),
				makeSrv("case-managed", caseVariantManaged),
			},
		},
	}

	plan := PlanMachine(home, desired, []string{managedDir}, nil, filepath.Join(home, ".local", "state", "mixtape-client"))
	wantSkipped := []string{"sym-knowledge", "sym-managed", "case-knowledge", "case-managed"}
	for _, name := range wantSkipped {
		foundSkip := false
		for _, s := range plan.MCP.Skipped {
			if s == name {
				foundSkip = true
				break
			}
		}
		if !foundSkip {
			t.Fatalf("expected MCP server %q to be refused and skipped; skipped=%v conflicts=%v", name, plan.MCP.Skipped, plan.Conflicts)
		}
	}
}

func TestMCPSecretsSetRejectsFlagsAndValues(t *testing.T) {
	cases := [][]string{
		{"secrets", "set", "api-key", "--value=sk-secret"},
		{"secrets", "set", "api-key", "--secret"},
		{"secrets", "set", "api-key", "--file", "/tmp/secret"},
	}
	for _, args := range cases {
		err := RunAdminNoun(context.Background(), nil, "https://example.invalid", NewSecretString("tok"), "mcp", args, strings.NewReader("ignored\n"), &bytes.Buffer{}, &bytes.Buffer{})
		if err == nil {
			t.Fatalf("expected error for args %v", args)
		}
		if !strings.Contains(err.Error(), "never goes on the command line") {
			t.Fatalf("unexpected error for args %v: %v", args, err)
		}
	}
}

func TestConfigComposerDefersAfterOnFailureOrNoop(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "settings.json")
	if err := os.WriteFile(cfgPath, []byte(`{"a":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	called := false
	c := newConfigComposer()
	c.add(cfgPath, configStep{
		what:   "step1",
		wanted: true,
		render: func(_ []byte) (harness.Change, error) {
			return harness.Change{Kind: harness.ChangeWrite, Bytes: []byte(`{"a":2}`)}, nil
		},
		after: func(changed bool) {
			if changed {
				called = true
			}
		},
	})
	c.add(cfgPath, configStep{
		what:   "step2-reverts",
		wanted: true,
		render: func(_ []byte) (harness.Change, error) {
			return harness.Change{Kind: harness.ChangeWrite, Bytes: []byte(`{"a":1}`)}, nil
		},
	})

	var plan Plan
	c.applyToPlan(home, &plan)
	if len(plan.Actions) != 0 {
		t.Fatalf("expected no action when composed bytes equal original, got %+v", plan.Actions)
	}
	if called {
		t.Fatal("expected deferred after hook not to run when no action was appended")
	}
}

func TestQueueNewMemoryNotesHandlesStrayNotes(t *testing.T) {
	home := t.TempDir()
	knowledge := filepath.Join(home, "sources", "knowledge")
	if err := os.MkdirAll(filepath.Join(knowledge, "memory"), 0o750); err != nil {
		t.Fatal(err)
	}
	strayDir := filepath.Join(home, ".claude", "projects", "-tmp-unregistered-repo", "memory")
	if err := os.MkdirAll(strayDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(strayDir, "notes.md"), []byte("# Stray Note\nHelpful info.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	applied := uint64(1)
	paths := Paths{
		Home:    home,
		Sources: filepath.Join(home, "sources"),
		State:   filepath.Join(home, "state", "state.json"),
		Outbox:  filepath.Join(home, "state", "outbox"),
	}
	res := QueueNewMemoryNotes(paths, Config{Machine: "box"}, State{LastApplied: &applied}, 1700000000, nil)
	if len(res.Queued) != 1 || res.Queued[0] != "global/notes.md" {
		t.Fatalf("expected stray note queued as global/notes.md, got queued=%v held=%v", res.Queued, res.Held)
	}
}

func TestParseGitIndexV4VarintOverflowNoPanic(t *testing.T) {
	t.Run("first entry 12 continuation bytes", func(t *testing.T) {
		buf := []byte("DIRC")
		buf = binary.BigEndian.AppendUint32(buf, 4)
		buf = binary.BigEndian.AppendUint32(buf, 1)
		buf = append(buf, make([]byte, 40+20+2)...)
		buf = append(buf, bytes.Repeat([]byte{0xff}, 12)...)
		buf = append(buf, 0x00)
		buf = append(buf, "a\x00"...)

		if _, err := parseGitIndex(buf, 20); err == nil {
			t.Fatal("expected error for malformed v4 varint with 12 continuation bytes")
		}
	})

	t.Run("second entry 12 continuation bytes with non-empty prev", func(t *testing.T) {
		buf := []byte("DIRC")
		buf = binary.BigEndian.AppendUint32(buf, 4)
		buf = binary.BigEndian.AppendUint32(buf, 2)
		// Entry 1: drop=0, name="hello/world"
		buf = append(buf, make([]byte, 40+20+2)...)
		buf = append(buf, 0x00)
		buf = append(buf, "hello/world\x00"...)
		// Entry 2: 12 continuation bytes (0xff) then 0x00
		buf = append(buf, make([]byte, 40+20+2)...)
		buf = append(buf, bytes.Repeat([]byte{0xff}, 12)...)
		buf = append(buf, 0x00)
		buf = append(buf, "x\x00"...)

		if _, err := parseGitIndex(buf, 20); err == nil {
			t.Fatal("expected error for second entry v4 varint overflow")
		}
	})

	t.Run("huge entry count rejected before allocation", func(t *testing.T) {
		buf := []byte("DIRC")
		buf = binary.BigEndian.AppendUint32(buf, 4)
		buf = binary.BigEndian.AppendUint32(buf, 0xffffffff)

		if _, err := parseGitIndex(buf, 20); err == nil {
			t.Fatal("expected error for entry count exceeding buffer size")
		}
	})
}

func TestReadGitIndexPathsRefusesSymlinkAndNonDirGit(t *testing.T) {
	t.Run("symlinked .git dir without index", func(t *testing.T) {
		base := t.TempDir()
		realGit := filepath.Join(base, "real-git")
		if err := os.MkdirAll(realGit, 0o750); err != nil {
			t.Fatal(err)
		}
		repo := filepath.Join(base, "repo")
		if err := os.MkdirAll(repo, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realGit, filepath.Join(repo, ".git")); err != nil {
			t.Fatal(err)
		}
		if _, err := readGitIndexPaths(repo); err == nil {
			t.Fatal("expected error when .git is a symlink even if index is absent")
		}
	})

	t.Run("regular file .git", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: ../real\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readGitIndexPaths(repo); err == nil {
			t.Fatal("expected error when .git is a regular file")
		}
	})

	t.Run("dangling symlink .git/index", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(repo, "missing-index"), filepath.Join(repo, ".git", "index")); err != nil {
			t.Fatal(err)
		}
		if _, err := readGitIndexPaths(repo); err == nil {
			t.Fatal("expected error when .git/index is a dangling symlink")
		}
	})

	t.Run("real .git dir with no index returns nil", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o750); err != nil {
			t.Fatal(err)
		}
		paths, err := readGitIndexPaths(repo)
		if err != nil {
			t.Fatalf("unexpected error for empty real .git dir: %v", err)
		}
		if len(paths) != 0 {
			t.Fatalf("expected no tracked paths, got %v", paths)
		}
	})
}

func TestPlanProjectCheckoutsRefusesSymlinkAndOversizedExclude(t *testing.T) {
	setupCheckout := func(t *testing.T) (home, shop string) {
		t.Helper()
		home = t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o750); err != nil {
			t.Fatal(err)
		}
		shop = filepath.Join(home, "Projects", "shop")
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
		return home, shop
	}

	t.Run("symlinked .git/info/exclude", func(t *testing.T) {
		home, shop := setupCheckout(t)
		outside := filepath.Join(home, "outside-exclude")
		if err := os.WriteFile(outside, []byte("keep-me\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		excludePath := filepath.Join(shop, ".git", "info", "exclude")
		if err := os.Symlink(outside, excludePath); err != nil {
			t.Fatal(err)
		}

		plan := PlanMachine(home, Desired{}, []string{filepath.Join(home, ".local", "share", "mixtape", "sources")}, []Checkout{
			{Name: "shop", Dir: shop},
		}, filepath.Join(home, ".local", "state", "mixtape-client"))

		if len(plan.Conflicts) == 0 {
			t.Fatal("expected conflict for symlinked .git/info/exclude")
		}
		for _, act := range plan.Actions {
			if act.Path == excludePath {
				t.Fatalf("must not emit write action for symlinked exclude: %+v", act)
			}
			if strings.HasPrefix(act.Path, shop+string(os.PathSeparator)) {
				t.Fatalf("must not emit unexcluded project skill action: %+v", act)
			}
		}

		res := ApplyPlan(plan, NewKeeper(filepath.Join(home, ".local", "state", "mixtape-client", "replaced"), home, 1700000000))
		if res.Failed {
			t.Fatalf("ApplyPlan failed: %v", res.Problems)
		}
		info, err := os.Lstat(excludePath)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected symlinked exclude to remain untouched, err=%v mode=%v", err, info)
		}
		raw, err := os.ReadFile(outside) //nolint:gosec // test path inside TempDir
		if err != nil || string(raw) != "keep-me\n" {
			t.Fatalf("expected outside target to remain intact, got %q err=%v", string(raw), err)
		}
		if _, err := os.Lstat(filepath.Join(shop, ".claude", "skills", "stock")); !os.IsNotExist(err) {
			t.Fatalf("expected unexcluded skill link not to be created, err=%v", err)
		}
	})

	t.Run("oversized .git/info/exclude", func(t *testing.T) {
		home, shop := setupCheckout(t)
		excludePath := filepath.Join(shop, ".git", "info", "exclude")
		big := bytes.Repeat([]byte("x"), 1024*1024+64)
		if err := os.WriteFile(excludePath, big, 0o600); err != nil {
			t.Fatal(err)
		}

		plan := PlanMachine(home, Desired{}, []string{filepath.Join(home, ".local", "share", "mixtape", "sources")}, []Checkout{
			{Name: "shop", Dir: shop},
		}, filepath.Join(home, ".local", "state", "mixtape-client"))

		if len(plan.Conflicts) == 0 {
			t.Fatal("expected conflict for oversized .git/info/exclude")
		}
		for _, act := range plan.Actions {
			if act.Path == excludePath {
				t.Fatalf("must not emit write action for oversized exclude: %+v", act)
			}
			if strings.HasPrefix(act.Path, shop+string(os.PathSeparator)) {
				t.Fatalf("must not emit unexcluded project skill action: %+v", act)
			}
		}

		res := ApplyPlan(plan, NewKeeper(filepath.Join(home, ".local", "state", "mixtape-client", "replaced"), home, 1700000000))
		if res.Failed {
			t.Fatalf("ApplyPlan failed: %v", res.Problems)
		}
		info, err := os.Stat(excludePath)
		if err != nil || info.Size() != int64(len(big)) {
			t.Fatalf("expected oversized exclude not to be clobbered, err=%v size=%d", err, info.Size())
		}
		if _, err := os.Lstat(filepath.Join(shop, ".claude", "skills", "stock")); !os.IsNotExist(err) {
			t.Fatalf("expected unexcluded skill link not to be created, err=%v", err)
		}
	})

	t.Run("unreadable non-regular .git/info/exclude", func(t *testing.T) {
		home, shop := setupCheckout(t)
		excludePath := filepath.Join(shop, ".git", "info", "exclude")
		if err := os.MkdirAll(excludePath, 0o750); err != nil {
			t.Fatal(err)
		}

		plan := PlanMachine(home, Desired{}, []string{filepath.Join(home, ".local", "share", "mixtape", "sources")}, []Checkout{
			{Name: "shop", Dir: shop},
		}, filepath.Join(home, ".local", "state", "mixtape-client"))

		if len(plan.Conflicts) == 0 {
			t.Fatal("expected conflict for non-regular .git/info/exclude")
		}
		for _, act := range plan.Actions {
			if act.Path == excludePath {
				t.Fatalf("must not emit write action for non-regular exclude: %+v", act)
			}
		}
		info, err := os.Lstat(excludePath)
		if err != nil || !info.IsDir() {
			t.Fatalf("expected directory exclude to remain untouched, err=%v", err)
		}
	})
}
