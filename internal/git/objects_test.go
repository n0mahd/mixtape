//go:build unix

package git_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/git"
)

func objectsFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	sh(t, dir, "init", "--quiet", "--initial-branch=main")
	sh(t, dir, "config", "user.name", "Test")
	sh(t, dir, "config", "user.email", "test@example.invalid")
	sh(t, dir, "config", "commit.gpgsign", "false")
	writeFile(t, filepath.Join(dir, "skills", "notes", "SKILL.md"), "notes v1\n")
	writeFile(t, filepath.Join(dir, "AGENTS.md"), "# Rules\n")
	writeFile(t, filepath.Join(dir, "big.md"), strings.Repeat("x", 5000))
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "--quiet", "-m", "init")
	return dir
}

func commitEdit(t *testing.T, dir, msg string, edit func(string)) string {
	t.Helper()
	edit(dir)
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "--quiet", "-m", msg)
	return shTrim(t, dir, "rev-parse", "HEAD")
}

func TestAHandleWithASessionReadsExactlyWhatOneWithoutDoes(t *testing.T) {
	dir := objectsFixture(t)
	base := shTrim(t, dir, "rev-parse", "HEAD")
	head := commitEdit(t, dir, "second\n\nMixtape-Change: hub", func(p string) {
		writeFile(t, filepath.Join(p, "skills", "notes", "SKILL.md"), "notes v2\n")
		if err := os.Remove(filepath.Join(p, "AGENTS.md")); err != nil {
			t.Fatalf("remove AGENTS.md: %v", err)
		}
		writeFile(t, filepath.Join(p, "hooks", "guard", "run.sh"), "echo hi\n")
	})

	plain, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	batched := plain.WithObjects()
	defer func() {
		if cErr := batched.Close(); cErr != nil {
			t.Errorf("Close: %v", cErr)
		}
	}()

	missing := strings.Repeat("0", 40)
	wantTree := shTrim(t, dir, "rev-parse", "HEAD^{tree}")
	bigBlob := shTrim(t, dir, "rev-parse", "HEAD:big.md")

	for idx, repo := range []*git.Repo{plain, batched} {
		label := "plain"
		if idx == 1 {
			label = "batched"
		}
		if !repo.HasCommit(base) || !repo.HasCommit(head) {
			t.Fatalf("[%s] expected base and head commits", label)
		}
		if repo.HasCommit(missing) {
			t.Fatalf("[%s] expected missing commit to be false", label)
		}
		gotTree, treeErr := repo.TreeOf(head)
		if treeErr != nil || gotTree != wantTree {
			t.Fatalf("[%s] TreeOf = (%q, %v), want %q", label, gotTree, treeErr, wantTree)
		}
		if _, missErr := repo.TreeOf(missing); missErr == nil {
			t.Fatalf("[%s] expected TreeOf(missing) error", label)
		}
		data, found, fileErr := repo.FileAt(head, "skills/notes/SKILL.md", 1024)
		if fileErr != nil || !found || string(data) != "notes v2\n" {
			t.Fatalf("[%s] FileAt notes = (%q, %v, %v)", label, string(data), found, fileErr)
		}
		for _, absent := range []string{"AGENTS.md", "skills", "nope/deeper.md"} {
			_, ok, aErr := repo.FileAt(head, absent, 1024)
			if aErr != nil || ok {
				t.Fatalf("[%s] FileAt(%q) = (%v, %v), want (false, nil)", label, absent, ok, aErr)
			}
		}
		if _, _, bigErr := repo.FileAt(head, "big.md", 100); !errors.Is(bigErr, git.ErrTooLarge) {
			t.Fatalf("[%s] FileAt(big.md, 100) err = %v, want ErrTooLarge", label, bigErr)
		}
		if _, _, missFileErr := repo.FileAt(missing, "AGENTS.md", 1024); missFileErr == nil {
			t.Fatalf("[%s] expected FileAt(missing) error", label)
		}
		blobData, bErr := repo.ReadBlob(bigBlob, 1<<20)
		if bErr != nil || len(blobData) != 5000 {
			t.Fatalf("[%s] ReadBlob = (%d, %v), want 5000", label, len(blobData), bErr)
		}
		if _, smallErr := repo.ReadBlob(bigBlob, 10); !errors.Is(smallErr, git.ErrTooLarge) {
			t.Fatalf("[%s] ReadBlob(10) err = %v, want ErrTooLarge", label, smallErr)
		}
		// After a TooLarge refusal, the session must still be in step.
		baseData, baseFound, baseErr := repo.FileAt(base, "AGENTS.md", 1024)
		if baseErr != nil || !baseFound || string(baseData) != "# Rules\n" {
			t.Fatalf("[%s] FileAt after refusal = (%q, %v, %v)", label, string(baseData), baseFound, baseErr)
		}

		changed, chErr := repo.ChangedPaths(base, head)
		if chErr != nil {
			t.Fatalf("[%s] ChangedPaths: %v", label, chErr)
		}
		sort.Slice(changed, func(i, j int) bool { return changed[i].Path < changed[j].Path })
		wantChanged := []git.ChangedPath{
			{Change: git.ChangeDeleted, Path: "AGENTS.md"},
			{Change: git.ChangeAdded, Path: "hooks/guard/run.sh"},
			{Change: git.ChangeModified, Path: "skills/notes/SKILL.md"},
		}
		if len(changed) != len(wantChanged) {
			t.Fatalf("[%s] ChangedPaths = %+v, want %+v", label, changed, wantChanged)
		}
		for i := range wantChanged {
			if changed[i] != wantChanged[i] {
				t.Fatalf("[%s] ChangedPaths[%d] = %+v, want %+v", label, i, changed[i], wantChanged[i])
			}
		}

		readRes, fErr := repo.FilesAt(head, []string{"big.md", "hooks/guard/run.sh"}, 1024, 1<<20)
		if fErr != nil {
			t.Fatalf("[%s] FilesAt: %v", label, fErr)
		}
		if len(readRes.Files) != 1 || len(readRes.Skipped) != 1 || readRes.Skipped[0] != "big.md" {
			t.Fatalf("[%s] FilesAt = %+v", label, readRes)
		}
		commits, cErr := repo.CommitsBetween(base, head)
		if cErr != nil || len(commits) != 1 {
			t.Fatalf("[%s] CommitsBetween = (%+v, %v)", label, commits, cErr)
		}
	}
}

func TestAListedBlobThatCantBeReadIsAnErrorNotAnAbsentFile(t *testing.T) {
	dir := objectsFixture(t)
	head := shTrim(t, dir, "rev-parse", "HEAD")
	blob := shTrim(t, dir, "rev-parse", "HEAD:AGENTS.md")
	if err := os.Remove(filepath.Join(dir, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatalf("remove loose blob: %v", err)
	}
	plain, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	repo := plain.WithObjects()
	defer func() {
		if cErr := repo.Close(); cErr != nil {
			t.Errorf("Close: %v", cErr)
		}
	}()

	if _, _, fErr := repo.FileAt(head, "AGENTS.md", 1024); !errors.Is(fErr, git.ErrCommand) {
		t.Fatalf("FileAt(AGENTS.md) err = %v, want ErrCommand", fErr)
	}
	_, found, aErr := repo.FileAt(head, "absent.md", 1024)
	if aErr != nil || found {
		t.Fatalf("FileAt(absent.md) = (%v, %v), want (false, nil)", found, aErr)
	}
}

func TestDiffTreeGivesEachSideOfEveryChangedEntry(t *testing.T) {
	dir := objectsFixture(t)
	oldTree := shTrim(t, dir, "rev-parse", "HEAD^{tree}")
	commitEdit(t, dir, "x", func(p string) {
		writeFile(t, filepath.Join(p, "AGENTS.md"), "# More\n")
		if err := os.Remove(filepath.Join(p, "big.md")); err != nil {
			t.Fatalf("remove big.md: %v", err)
		}
		writeFile(t, filepath.Join(p, "big.md", "inside.md"), "a folder now\n")
	})
	newTree := shTrim(t, dir, "rev-parse", "HEAD^{tree}")
	plain, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	repo := plain.WithObjects()
	defer func() {
		if cErr := repo.Close(); cErr != nil {
			t.Errorf("Close: %v", cErr)
		}
	}()

	diff, err := repo.DiffTree(oldTree, newTree)
	if err != nil {
		t.Fatalf("DiffTree: %v", err)
	}
	if len(diff) != 3 {
		t.Fatalf("len(diff) = %d, got %+v", len(diff), diff)
	}
	if diff[0].Change != git.ChangeModified || diff[0].Path != "AGENTS.md" || diff[0].Old == nil || diff[0].New == nil || diff[0].New.Mode != "100644" {
		t.Fatalf("diff[0] = %+v", diff[0])
	}
	if diff[1].Change != git.ChangeDeleted || diff[1].Path != "big.md" || diff[1].Old == nil || diff[1].New != nil {
		t.Fatalf("diff[1] = %+v", diff[1])
	}
	if diff[2].Change != git.ChangeAdded || diff[2].Path != "big.md/inside.md" || diff[2].Old != nil || diff[2].New == nil {
		t.Fatalf("diff[2] = %+v", diff[2])
	}
	empty, err := repo.DiffTree(oldTree, oldTree)
	if err != nil || len(empty) != 0 {
		t.Fatalf("DiffTree(old, old) = (%+v, %v)", empty, err)
	}
}

func TestRemoteInfoReadsWhatItsSinglePartsDo(t *testing.T) {
	tmp := t.TempDir()
	dir := objectsFixture(t)
	bare := filepath.Join(tmp, "remote.git")
	sh(t, tmp, "init", "-q", "--bare", bare)

	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	info, err := repo.RemoteInfo()
	if err != nil {
		t.Fatalf("RemoteInfo: %v", err)
	}
	headCT, err := repo.Head()
	if err != nil {
		t.Fatalf("Head: %v", err)
	}
	if info.Branch != "main" || info.URL != "" || info.Upstream != nil || info.Ahead != nil || info.Head == nil || *info.Head != headCT {
		t.Fatalf("unexpected initial RemoteInfo: %+v", info)
	}

	sh(t, dir, "remote", "add", "origin", bare)
	sh(t, dir, "push", "-q", "-u", "origin", "main")
	commitEdit(t, dir, "ahead", func(p string) {
		writeFile(t, filepath.Join(p, "AGENTS.md"), "# 2\n")
	})

	info, err = repo.RemoteInfo()
	if err != nil {
		t.Fatalf("RemoteInfo after push: %v", err)
	}
	url, err := repo.RemoteURL()
	if err != nil || info.URL != url || info.URL != bare {
		t.Fatalf("URL mismatch: info=%q remoteURL=%q bare=%q err=%v", info.URL, url, bare, err)
	}
	up, upOK, err := repo.UpstreamHead()
	if err != nil || !upOK || info.Upstream == nil || *info.Upstream != up {
		t.Fatalf("Upstream mismatch: info=%+v up=(%+v, %v, %v)", info.Upstream, up, upOK, err)
	}
	ahead, aheadOK, err := repo.Unpushed()
	if err != nil || !aheadOK || info.Ahead == nil || *info.Ahead != ahead || *info.Ahead != 1 {
		t.Fatalf("Ahead mismatch: info=%+v unpushed=(%d, %v, %v)", info.Ahead, ahead, aheadOK, err)
	}
	if info.Remote != "origin" || info.Merge != "refs/heads/main" || info.Head == nil {
		t.Fatalf("unexpected remote/merge/head: %+v", info)
	}

	headOID := info.Head.Commit
	if pushErr := repo.PushCommitWith(&info, headOID); pushErr != nil {
		t.Fatalf("PushCommitWith: %v", pushErr)
	}
	if got := shTrim(t, bare, "rev-parse", "refs/heads/main"); got != headOID {
		t.Fatalf("remote ref = %q, want %q", got, headOID)
	}

	sh(t, dir, "checkout", "-q", "--detach")
	detached, err := repo.RemoteInfo()
	if err != nil {
		t.Fatalf("RemoteInfo detached: %v", err)
	}
	headNow, err := repo.Head()
	if err != nil {
		t.Fatalf("Head detached: %v", err)
	}
	if detached.Branch != "" || detached.Head == nil || *detached.Head != headNow {
		t.Fatalf("unexpected detached RemoteInfo: %+v", detached)
	}
	if pushErr := repo.PushCommitWith(&detached, headOID); !errors.Is(pushErr, git.ErrNoUpstream) {
		t.Fatalf("PushCommitWith detached err = %v, want ErrNoUpstream", pushErr)
	}
}

func TestOneStatusSaysWhichOfManyPathsChanged(t *testing.T) {
	dir := objectsFixture(t)
	writeFile(t, filepath.Join(dir, "AGENTS.md"), "edited\n")
	writeFile(t, filepath.Join(dir, "memory", "new.md"), "new\n")

	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	paths := []string{
		"AGENTS.md",
		"skills/notes",
		"memory",
		"mixtape/placements.toml",
		"AGENTS",
	}
	dirty, err := repo.DirtyPaths(paths)
	if err != nil {
		t.Fatalf("DirtyPaths: %v", err)
	}
	want := []bool{true, false, true, false, false}
	for i := range want {
		if dirty[i] != want[i] {
			t.Fatalf("dirty[%d] (%s) = %v, want %v", i, paths[i], dirty[i], want[i])
		}
		clean, cleanErr := repo.IsClean(paths[i])
		if cleanErr != nil || !clean != dirty[i] {
			t.Fatalf("IsClean(%s) = (%v, %v), dirty = %v", paths[i], clean, cleanErr, dirty[i])
		}
	}
	if _, badErr := repo.DirtyPaths([]string{"../x"}); !errors.Is(badErr, git.ErrInvalidPath) {
		t.Fatalf("DirtyPaths(../x) err = %v, want ErrInvalidPath", badErr)
	}
}

func TestAPackSinceATreeTheCopyHoldsCarriesOnlyTheDifference(t *testing.T) {
	dir := objectsFixture(t)
	for i := range 200 {
		writeFile(
			t,
			filepath.Join(dir, fmt.Sprintf("skills/notes/page-%03d.md", i)),
			fmt.Sprintf("page %d %s\n", i, strings.Repeat("words ", 40)),
		)
	}
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "-q", "-m", "pages")
	oldTree := shTrim(t, dir, "rev-parse", "HEAD^{tree}")

	commitEdit(t, dir, "one line", func(p string) {
		writeFile(t, filepath.Join(p, "AGENTS.md"), "# Rules\nOne more line.\n")
	})
	newTree := shTrim(t, dir, "rev-parse", "HEAD^{tree}")

	hub, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open hub: %v", err)
	}
	fullTP, err := hub.PackTree(newTree, git.MaxPackBytes)
	if err != nil {
		t.Fatalf("PackTree: %v", err)
	}
	full := readPackAll(t, fullTP)

	deltaTP, err := hub.PackTreeSince(newTree, oldTree, git.MaxPackBytes)
	if err != nil {
		t.Fatalf("PackTreeSince: %v", err)
	}
	delta := readPackAll(t, deltaTP)

	if len(delta)*10 >= len(full) {
		t.Fatalf("expected delta (%d) * 10 < full (%d)", len(delta), len(full))
	}
	if len(delta) >= 2048 {
		t.Fatalf("expected tiny delta for one-line change, got %d bytes", len(delta))
	}
	if _, badErr := hub.PackTreeSince(newTree, "HEAD", 1<<20); !errors.Is(badErr, git.ErrInvalidPath) {
		t.Fatalf("PackTreeSince(HEAD) err = %v, want ErrInvalidPath", badErr)
	}

	tmp := t.TempDir()
	copyRepo, err := git.InitOrOpen(filepath.Join(tmp, "copy"))
	if err != nil {
		t.Fatalf("InitOrOpen copy: %v", err)
	}
	oldTP, err := hub.PackTree(oldTree, git.MaxPackBytes)
	if err != nil {
		t.Fatalf("PackTree old: %v", err)
	}
	oldPack := readPackAll(t, oldTP)

	if impErr := copyRepo.ImportVerifiedPack(bytes.NewReader(oldPack), oldTree, 1<<24, git.DefaultTreeLimits); impErr != nil {
		t.Fatalf("ImportVerifiedPack old: %v", impErr)
	}
	if _, ontoErr := copyRepo.ImportVerifiedPackOnto(bytes.NewReader(delta), newTree, 1<<24, git.DefaultTreeLimits); ontoErr != nil {
		t.Fatalf("ImportVerifiedPackOnto delta: %v", ontoErr)
	}
	if !copyRepo.HasTree(newTree) {
		t.Fatal("copy should have complete newTree after delta import")
	}

	// Limits still judge the complete tree, not just the delta pack.
	tight := git.DefaultTreeLimits
	tight.MaxFiles = 10
	otherRepo, err := git.InitOrOpen(filepath.Join(tmp, "other"))
	if err != nil {
		t.Fatalf("InitOrOpen other: %v", err)
	}
	if impErr := otherRepo.ImportVerifiedPack(bytes.NewReader(oldPack), oldTree, 1<<24, git.DefaultTreeLimits); impErr != nil {
		t.Fatalf("ImportVerifiedPack other: %v", impErr)
	}
	if _, tightErr := otherRepo.ImportVerifiedPackOnto(bytes.NewReader(delta), newTree, 1<<24, tight); !errors.Is(tightErr, git.ErrUnsafeTree) {
		t.Fatalf("ImportVerifiedPackOnto tight err = %v, want ErrUnsafeTree", tightErr)
	}

	// A copy without oldTree cannot complete newTree from the delta pack alone.
	emptyDir := filepath.Join(tmp, "empty")
	emptyRepo, err := git.InitOrOpen(emptyDir)
	if err != nil {
		t.Fatalf("InitOrOpen empty: %v", err)
	}
	if _, emptyErr := emptyRepo.ImportVerifiedPackOnto(bytes.NewReader(delta), newTree, 1<<24, git.DefaultTreeLimits); emptyErr == nil {
		t.Fatal("expected delta import onto empty repo to fail")
	}
	if emptyRepo.HasTree(newTree) {
		t.Fatal("empty repo must not have newTree")
	}
	packEntries, err := os.ReadDir(filepath.Join(emptyDir, ".git", "objects", "pack"))
	if err != nil {
		t.Fatalf("readdir pack: %v", err)
	}
	if len(packEntries) != 0 {
		t.Fatalf("expected 0 packs moved in, got %d", len(packEntries))
	}

	// Plain ImportVerifiedPack never borrows the copy's objects.
	for _, r := range []*git.Repo{copyRepo, emptyRepo} {
		if plainErr := r.ImportVerifiedPack(bytes.NewReader(delta), newTree, 1<<24, git.DefaultTreeLimits); plainErr == nil {
			t.Fatal("expected plain ImportVerifiedPack of delta pack to fail")
		}
	}
}

func TestObjectSessionLifecycleBatchCheckAndZeroGoroutineLeaks(t *testing.T) {
	dir := objectsFixture(t)
	head := shTrim(t, dir, "rev-parse", "HEAD")
	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	beforeG := runtime.NumGoroutine()

	// --batch-check session returns metadata with HasData == false.
	checkSess, err := git.StartObjectSession(repo, false, 10*time.Second)
	if err != nil {
		t.Fatalf("StartObjectSession(check): %v", err)
	}
	obj, err := checkSess.Get(head+":AGENTS.md", 1024)
	if err != nil {
		t.Fatalf("checkSess.Get: %v", err)
	}
	found, ok := obj.(git.FoundObject)
	if !ok || found.Kind != "blob" || found.HasData || found.Size != uint64(len("# Rules\n")) {
		t.Fatalf("unexpected batch-check result: %+v", obj)
	}
	miss, err := checkSess.Get(head+":does-not-exist", 1024)
	if err != nil {
		t.Fatalf("checkSess.Get missing: %v", err)
	}
	if _, isMiss := miss.(git.MissingObject); !isMiss {
		t.Fatalf("expected MissingObject, got %+v", miss)
	}
	for _, bad := range []string{"", "a\nb", "a\rb", "a\x00b", " lead", "trail "} {
		if _, invErr := checkSess.Get(bad, 1024); !errors.Is(invErr, git.ErrInvalidPath) {
			t.Fatalf("Get(%q) err = %v, want ErrInvalidPath", bad, invErr)
		}
	}
	if err := checkSess.Close(); err != nil {
		t.Fatalf("checkSess.Close: %v", err)
	}
	// Idempotent Close and refusal after Close.
	if err := checkSess.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, afterErr := checkSess.Get(head+":AGENTS.md", 1024); afterErr == nil {
		t.Fatal("expected error after Close")
	}

	// Give runtime a moment to settle closed goroutines, then verify no leaks.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= beforeG {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if afterG := runtime.NumGoroutine(); afterG > beforeG {
		t.Fatalf("goroutine leak detected: before=%d after=%d", beforeG, afterG)
	}
}
