//go:build unix

package git

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	oldIndexFile = "index.mixtape-old"
	undoFile     = "mixtape-undo"
	unkeptMarker = ".mixtape-unkept-"
)

var (
	asideSeq atomic.Uint32
	rawDiff  = []string{
		"--no-optional-locks",
		"-c", "diff.autoRefreshIndex=false",
		"diff", "--raw", "-z", "--no-renames", "--no-abbrev",
	}
)

type localStatus struct {
	head     string
	detached bool
	changes  int
}

type checkoutBefore struct {
	head    string
	applied string
}

type undoRecord struct {
	head    string
	applied string
	tree    string
}

func readUndoRecord(gitDir string) undoRecord {
	data, err := safefs.ReadBoundedRegular(filepath.Join(gitDir, undoFile), 64*1024)
	if err != nil {
		return undoRecord{}
	}
	get := func(key string) string {
		prefix := key + "="
		for _, line := range strings.Split(string(data), "\n") {
			if val, ok := strings.CutPrefix(line, prefix); ok {
				if v := strings.TrimSpace(val); v != "" {
					return v
				}
			}
		}
		return ""
	}
	return undoRecord{
		head:    get("head"),
		applied: get("applied"),
		tree:    get("tree"),
	}
}

// CheckoutDetached brings one of Mixtape's own copies to commit, detached,
// leaving every file and directory in the working tree read-only (preserving
// executable bits). The old tree is moved aside atomically so keep receives
// every LocalChange relative to AppliedRef before a fresh tree is checked out;
// on any failure the old tree is restored.
func (r *Repo) CheckoutDetached(commit string, keep func([]LocalChange) error) error {
	if err := CheckOID(commit); err != nil {
		return err
	}
	if err := safefs.CheckNoSymlinksAlong(r.root); err != nil {
		return err
	}
	if err := clearStaleLocks(filepath.Join(r.root, ".git")); err != nil {
		return err
	}
	status, err := r.localStatus()
	if err != nil {
		return err
	}
	applied, hasApplied, err := r.applied()
	if err != nil {
		return err
	}
	hidden, err := r.hasHiddenEntries()
	if err != nil {
		return err
	}
	atCommit := status.head == commit && status.detached && status.changes == 0 && !hidden
	if atCommit && hasApplied && applied == commit {
		return readOnly(r.root, true)
	}

	headState, err := r.headState()
	if err != nil {
		return err
	}
	aside, err := asideOf(r.root)
	if err != nil {
		return err
	}
	if wErr := setWritable(r.root, true); wErr != nil {
		return wErr
	}
	if renErr := os.Rename(r.root, aside); renErr != nil {
		return renErr
	}

	old := &Repo{root: aside}
	listed := listWorkingTree(aside)
	changes, chErr := old.LocalChanges(commit)
	if chErr != nil {
		return putBack(aside, r.root, chErr)
	}
	if keep != nil {
		if keepErr := keep(changes); keepErr != nil {
			return putBack(aside, r.root, &NotKeptError{Reason: keepErr.Error()})
		}
	}

	before := checkoutBefore{
		head:    headState,
		applied: applied,
	}
	if freshErr := r.freshCheckout(aside, commit, before, keep); freshErr != nil {
		return putBack(aside, r.root, freshErr)
	}
	if lockErr := readOnly(r.root, true); lockErr != nil {
		return lockErr
	}

	late := lateChanges(aside, listed)
	if len(late) > 0 && keep != nil {
		if keepErr := keep(late); keepErr != nil {
			return &NotKeptError{Reason: fmt.Sprintf("%s; the copy as it was is at %s", keepErr.Error(), aside)}
		}
	}
	if unlockErr := readOnly(aside, false); unlockErr != nil {
		return unlockErr
	}
	return os.RemoveAll(aside)
}

// ExtractTree safely extracts a validated tree object into destDir using
// internal/safefs capability-scoped containment: symlinks (mode 120000),
// '.git' entries, path traversal, case collisions, and oversized trees are all
// refused before any file is written.
func (r *Repo) ExtractTree(tree, destDir string, limits TreeLimits) error {
	if err := r.ValidateTree(tree, limits); err != nil {
		return err
	}
	if err := safefs.CheckNoSymlinksAlong(destDir); err != nil {
		return err
	}

	readerRepo := r
	if r.objects == nil {
		readerRepo = r.WithObjects()
		defer closeIgnored(readerRepo)
	}

	entries, err := readerRepo.ListTree(tree)
	if err != nil {
		return err
	}
	if len(entries) > limits.MaxFiles {
		return &UnsafeTreeError{Reason: fmt.Sprintf("tree has more than %d files", limits.MaxFiles)}
	}

	perms := make([]fs.FileMode, len(entries))
	for i, entry := range entries {
		if _, pathErr := validateTreePath([]byte(entry.Path)); pathErr != nil {
			return pathErr
		}
		switch entry.Mode {
		case "100644":
			perms[i] = 0o644
		case "100755":
			perms[i] = 0o755
		case "120000":
			return &UnsafeTreeError{Reason: fmt.Sprintf("symlinks are not allowed in extracted working tree: %s", entry.Path)}
		default:
			return &UnsafeTreeError{Reason: fmt.Sprintf("disallowed entry mode %s at %s", entry.Mode, entry.Path)}
		}
	}

	if mkErr := os.MkdirAll(destDir, 0o750); mkErr != nil {
		return mkErr
	}
	root, err := safefs.OpenRootNoSymlinkAncestors(destDir)
	if err != nil {
		return err
	}
	defer closeIgnored(root)

	var totalBytes uint64
	for i, entry := range entries {
		remaining := limits.MaxBytes - totalBytes
		data, readErr := readerRepo.ReadBlob(entry.OID, remaining)
		if readErr != nil {
			return readErr
		}
		totalBytes += uint64(len(data))
		if totalBytes > limits.MaxBytes {
			return &TooLargeError{Path: tree, Size: totalBytes}
		}

		if idx := strings.LastIndexByte(entry.Path, '/'); idx >= 0 {
			dirRel := entry.Path[:idx]
			if mkErr := root.MkdirAll(dirRel, 0o750); mkErr != nil {
				return mkErr
			}
		}
		if writeErr := root.WriteAtomic(entry.Path, data, perms[i]); writeErr != nil {
			return writeErr
		}
	}
	return nil
}

func (r *Repo) hasHiddenEntries() (bool, error) {
	entries, err := r.hiddenEntries()
	if err != nil {
		return false, err
	}
	return len(entries) > 0, nil
}

func (r *Repo) hiddenEntries() ([]string, error) {
	out, err := r.git([]string{"--no-optional-locks", "ls-files", "-v", "-z"}, localTimeout)
	if err != nil {
		return nil, err
	}
	var hidden []string
	for _, e := range bytes.Split(out.stdout, []byte{0}) {
		if len(e) < 3 || e[1] != ' ' {
			continue
		}
		tag := e[0]
		if (tag >= 'a' && tag <= 'z') || tag == 'S' {
			hidden = append(hidden, string(e[2:]))
		}
	}
	return hidden, nil
}

func (r *Repo) headState() (string, error) {
	branch, err := r.run([]string{"symbolic-ref", "-q", "HEAD"}, localTimeout)
	if err != nil {
		return "", err
	}
	if branch.success {
		return trimmed(branch.stdout), nil
	}
	hasHead, err := r.headExists()
	if err != nil || !hasHead {
		return "", err
	}
	h, err := r.Head()
	if err != nil {
		return "", err
	}
	return h.Commit, nil
}

func (r *Repo) freshCheckout(aside, commit string, before checkoutBefore, keep func([]LocalChange) error) error {
	asideGit := filepath.Join(aside, ".git")
	indexPath := filepath.Join(asideGit, "index")
	oldIndexPath := filepath.Join(asideGit, oldIndexFile)
	undoPath := filepath.Join(asideGit, undoFile)

	if err := os.Mkdir(r.root, 0o750); err != nil {
		return err
	}

	moveGit := func() error {
		treeName := filepath.Base(aside)
		undoBody := fmt.Sprintf("head=%s\napplied=%s\ntree=%s\n", before.head, before.applied, treeName)
		if err := safefs.WriteAtomicPath(undoPath, []byte(undoBody), 0o600); err != nil {
			return err
		}
		if _, statErr := os.Stat(indexPath); statErr == nil {
			if err := os.Rename(indexPath, oldIndexPath); err != nil {
				return err
			}
		} else {
			if err := safefs.WriteAtomicPath(oldIndexPath, nil, 0o600); err != nil {
				return err
			}
		}
		return os.Rename(asideGit, filepath.Join(r.root, ".git"))
	}

	if moveErr := moveGit(); moveErr != nil {
		if info, statErr := os.Stat(oldIndexPath); statErr == nil && info.Size() > 0 {
			if renErr := os.Rename(oldIndexPath, indexPath); renErr != nil {
				_ = renErr
			}
		}
		removeIgnored(oldIndexPath)
		removeIgnored(undoPath)
		removeIgnored(r.root)
		return moveErr
	}

	doneErr := r.NeutralAttributes()
	if doneErr == nil {
		_, doneErr = r.git([]string{
			"-c", "advice.detachedHead=false",
			"-c", "core.autocrlf=false",
			"-c", "filter.lfs.smudge=",
			"-c", "filter.lfs.process=",
			"-c", "filter.lfs.required=false",
			"-c", "core.attributesFile=/dev/null",
			"-c", "core.sparseCheckout=false",
			"-c", "core.sparseCheckoutCone=false",
			"checkout", "--quiet", "--force", "--detach", commit,
		}, localTimeout)
	}
	if doneErr == nil {
		_, doneErr = r.git([]string{"update-ref", AppliedRef, commit}, localTimeout)
	}

	liveGit := filepath.Join(r.root, ".git")
	if doneErr != nil {
		keptErr := r.keepFresh(commit, keep)
		undoCheckout(liveGit, before)
		if wErr := setWritable(r.root, true); wErr != nil {
			_ = wErr
		}
		if movedBackErr := os.Rename(liveGit, asideGit); movedBackErr != nil {
			return fmt.Errorf("%w; and its .git couldn't go back (%w), so the copy is at %s", doneErr, movedBackErr, r.root)
		}
		if keptErr == nil {
			if roErr := readOnly(r.root, false); roErr != nil {
				_ = roErr
			}
			if rmErr := os.RemoveAll(r.root); rmErr != nil {
				_ = rmErr
			}
			return doneErr
		}
		at, atErr := unkeptOf(r.root)
		movedTo := r.root
		if atErr == nil {
			if renErr := os.Rename(r.root, at); renErr == nil {
				movedTo = at
			}
		}
		return fmt.Errorf("%w; what was saved in the new tree couldn't be kept (%w), so it is at %s", doneErr, keptErr, movedTo)
	}

	removeIgnored(filepath.Join(liveGit, oldIndexFile))
	removeIgnored(filepath.Join(liveGit, undoFile))
	return nil
}

func (r *Repo) keepFresh(commit string, keep func([]LocalChange) error) error {
	if err := readOnly(r.root, true); err != nil {
		return err
	}
	listed := listWorkingTree(r.root)
	changes, err := r.freshChanges(commit)
	if err != nil {
		return err
	}
	if len(changes) > 0 && keep != nil {
		if keepErr := keep(changes); keepErr != nil {
			return keepErr
		}
	}
	keptSet := make(map[string]struct{}, len(changes))
	for _, c := range changes {
		keptSet[c.Path] = struct{}{}
	}
	rawLate := lateChanges(r.root, listed)
	var late []LocalChange
	for _, c := range rawLate {
		if _, seen := keptSet[c.Path]; !seen {
			late = append(late, c)
		}
	}
	if len(late) > 0 && keep != nil {
		if keepErr := keep(late); keepErr != nil {
			return keepErr
		}
	}
	return nil
}

func (r *Repo) freshChanges(commit string) ([]LocalChange, error) {
	if err := CheckOID(commit); err != nil {
		return nil, err
	}
	out, err := r.git([]string{"ls-tree", "-r", "-z", "--full-tree", commit}, localTimeout)
	if err != nil {
		return nil, err
	}
	tree := make(map[string]string)
	for _, entry := range bytes.Split(out.stdout, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		tab := bytes.IndexByte(entry, '\t')
		if tab < 0 {
			continue
		}
		fields := strings.Fields(string(entry[:tab]))
		if len(fields) == 0 {
			continue
		}
		tree[string(entry[tab+1:])] = fields[len(fields)-1]
	}

	listed := listWorkingTree(r.root)
	rels := make([]string, 0, len(listed))
	for rel := range listed {
		rels = append(rels, rel)
	}
	sort.Strings(rels)

	var differ []string
	var toHash []string
	for _, rel := range rels {
		at := filepath.Join(r.root, rel)
		oid, inTree := tree[rel]
		info, lstatErr := os.Lstat(at)
		if !inTree || lstatErr != nil {
			differ = append(differ, rel)
			continue
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, linkErr := os.Readlink(at)
			blob, blobErr := r.blob(oid)
			if linkErr != nil || blobErr != nil || !bytes.Equal(blob, []byte(target)) {
				differ = append(differ, rel)
			}
		case info.Mode().IsRegular():
			toHash = append(toHash, rel)
		default:
			differ = append(differ, rel)
		}
	}

	for start := 0; start < len(toHash); start += 500 {
		end := start + 500
		if end > len(toHash) {
			end = len(toHash)
		}
		chunk := toHash[start:end]
		args := make([]string, 0, 3+len(chunk))
		args = append(args, "hash-object", "--no-filters", "--")
		args = append(args, chunk...)
		hashOut, hashErr := r.git(args, localTimeout)
		if hashErr != nil {
			return nil, hashErr
		}
		hashes := strings.Split(strings.TrimRight(string(hashOut.stdout), "\r\n"), "\n")
		for i, rel := range chunk {
			if i >= len(hashes) || hashes[i] != tree[rel] {
				differ = append(differ, rel)
			}
		}
	}

	res := make([]LocalChange, 0, len(differ))
	for _, rel := range differ {
		res = append(res, LocalChange{
			Path:    rel,
			Content: OnDiskContent{Path: filepath.Join(r.root, rel)},
		})
	}
	return res, nil
}

// Recover inspects aside directories beside dir left behind by an interrupted
// CheckoutDetached and restores or reports each one.
func Recover(dir string, keep func([]LocalChange) error) []Recovered {
	var done []Recovered
	parent := filepath.Dir(dir)
	name := filepath.Base(dir)
	if parent == "" || parent == dir || name == "" || name == "." || name == "/" {
		return done
	}
	prefix := fmt.Sprintf(".%s.mixtape-", name)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return done
	}

	var asides []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		p := filepath.Join(parent, e.Name())
		if info, lErr := os.Lstat(p); lErr == nil && info.IsDir() {
			asides = append(asides, p)
		}
	}
	sort.Strings(asides)

	liveGit := filepath.Join(dir, ".git")
	if _, statErr := os.Stat(filepath.Join(liveGit, oldIndexFile)); statErr == nil {
		record := readUndoRecord(liveGit)
		var replaced string
		if record.tree != "" {
			candidate := filepath.Join(parent, record.tree)
			for _, a := range asides {
				if a == candidate {
					if _, gErr := os.Stat(filepath.Join(candidate, ".git")); errors.Is(gErr, os.ErrNotExist) {
						replaced = candidate
					}
					break
				}
			}
		}
		if replaced != "" {
			filtered := asides[:0]
			for _, a := range asides {
				if a != replaced {
					filtered = append(filtered, a)
				}
			}
			asides = filtered
			if undoErr := undoUnfinished(dir, replaced, record, keep); undoErr != nil {
				done = append(done, RecoveredFailed{Path: replaced, Reason: undoErr.Error()})
			} else {
				done = append(done, RecoveredUndone{Path: replaced})
			}
		} else {
			done = append(done, RecoveredFailed{
				Path:   dir,
				Reason: "an update was interrupted, but the old copy it replaced isn't there",
			})
		}
	}

	for _, aside := range asides {
		asideGitInfo, asideGitErr := os.Stat(filepath.Join(aside, ".git"))
		hasGit := asideGitErr == nil && asideGitInfo != nil && asideGitInfo.IsDir()
		unkept := strings.Contains(aside, unkeptMarker)
		_, liveGitErr := os.Stat(filepath.Join(dir, ".git"))
		liveHasGit := liveGitErr == nil

		switch {
		case hasGit && !liveHasGit:
			if roErr := readOnly(dir, false); roErr != nil {
				_ = roErr
			}
			if rmErr := os.RemoveAll(dir); rmErr != nil {
				_ = rmErr
			}
			if wErr := setWritable(aside, true); wErr != nil {
				_ = wErr
			}
			if renErr := os.Rename(aside, dir); renErr != nil {
				done = append(done, RecoveredFailed{Path: aside, Reason: renErr.Error()})
			} else {
				if roErr := readOnly(dir, true); roErr != nil {
					_ = roErr
				}
				done = append(done, RecoveredPutBack{Path: aside})
			}
		case hasGit:
			done = append(done, RecoveredFailed{Path: aside, Reason: "the copy is there too"})
		case unkept:
			done = append(done, RecoveredUnkept{Path: aside})
		default:
			done = append(done, RecoveredLeft{Path: aside})
		}
	}
	return done
}

// LocalChanges returns every path whose content in this copy differs from the
// commit last checked out here (AppliedRef, reflog checkout, merge-base with
// target, or HEAD): modified/untracked/ignored working-tree files plus versions
// held only in git's index or local commits. Strictly read-only (never refreshes
// .git/index or takes optional locks).
func (r *Repo) LocalChanges(target string) ([]LocalChange, error) {
	base, hasBase, err := r.base(target)
	if err != nil || !hasBase {
		return nil, err
	}

	var changes []LocalChange
	onDisk := make(map[string]struct{})

	worktreeArgs := make([]string, 0, len(rawDiff)+2)
	worktreeArgs = append(worktreeArgs, rawDiff...)
	worktreeArgs = append(worktreeArgs, "--ignore-submodules=none", base)
	worktreeOut, err := r.git(worktreeArgs, localTimeout)
	if err != nil {
		return nil, err
	}
	for _, rec := range parseRaw(worktreeOut.stdout) {
		if rec.status == 'D' {
			continue
		}
		same, sameErr := r.sameBytes(rec.oldOID, filepath.Join(r.root, rec.path))
		if sameErr != nil {
			return nil, sameErr
		}
		if same {
			continue
		}
		onDisk[rec.path] = struct{}{}
		changes = append(changes, LocalChange{
			Path:    rec.path,
			Content: OnDiskContent{Path: filepath.Join(r.root, rec.path)},
		})
	}

	hidden, err := r.hiddenEntries()
	if err != nil {
		return nil, err
	}
	for _, path := range hidden {
		if _, exists := onDisk[path]; exists {
			continue
		}
		at := filepath.Join(r.root, path)
		info, lErr := os.Lstat(at)
		if lErr != nil || !info.Mode().IsRegular() {
			continue
		}
		oid, hasOID, blobErr := r.blobAt(base, path)
		if blobErr != nil {
			return nil, blobErr
		}
		if hasOID {
			if same, sErr := r.sameBytes(oid, at); sErr == nil && same {
				continue
			}
		}
		onDisk[path] = struct{}{}
		changes = append(changes, LocalChange{
			Path:    path,
			Content: OnDiskContent{Path: at},
		})
	}

	othersOut, err := r.git([]string{"--no-optional-locks", "ls-files", "-z", "--others"}, localTimeout)
	if err != nil {
		return nil, err
	}
	for _, rawPath := range bytes.Split(othersOut.stdout, []byte{0}) {
		if len(rawPath) == 0 {
			continue
		}
		p := string(rawPath)
		if _, exists := onDisk[p]; !exists {
			onDisk[p] = struct{}{}
			changes = append(changes, LocalChange{
				Path:    p,
				Content: OnDiskContent{Path: filepath.Join(r.root, p)},
			})
		}
	}

	type rawWithOrigin struct {
		raw  rawDiffRecord
		from Origin
	}
	var inGit []rawWithOrigin

	stagedArgs := make([]string, 0, len(rawDiff)+2)
	stagedArgs = append(stagedArgs, rawDiff...)
	stagedArgs = append(stagedArgs, "--cached", base)
	stagedOut, err := r.git(stagedArgs, localTimeout)
	if err != nil {
		return nil, err
	}
	for _, rec := range parseRaw(stagedOut.stdout) {
		inGit = append(inGit, rawWithOrigin{raw: rec, from: OriginIndex})
	}

	headCT, err := r.Head()
	if err != nil {
		return nil, err
	}
	if headCT.Commit != base {
		committedArgs := make([]string, 0, len(rawDiff)+2)
		committedArgs = append(committedArgs, rawDiff...)
		committedArgs = append(committedArgs, base, headCT.Commit)
		committedOut, cErr := r.git(committedArgs, localTimeout)
		if cErr != nil {
			return nil, cErr
		}
		for _, rec := range parseRaw(committedOut.stdout) {
			inGit = append(inGit, rawWithOrigin{raw: rec, from: OriginCommit})
		}
	}

	for _, item := range inGit {
		rec := item.raw
		if rec.status == 'D' || rec.newMode == "160000" {
			continue
		}
		blobBytes, blobErr := r.blob(rec.newOID)
		if blobErr != nil {
			return nil, blobErr
		}
		alreadyKept := false
		for _, c := range changes {
			if c.Path != rec.path {
				continue
			}
			switch v := c.Content.(type) {
			case OnDiskContent:
				if diskBytes, rErr := safefs.ReadBoundedRegular(v.Path, math.MaxInt64); rErr == nil && bytes.Equal(diskBytes, blobBytes) {
					alreadyKept = true
				}
			case InGitContent:
				if bytes.Equal(v.Bytes, blobBytes) {
					alreadyKept = true
				}
			}
			if alreadyKept {
				break
			}
		}
		if alreadyKept {
			continue
		}
		changes = append(changes, LocalChange{
			Path: rec.path,
			Content: InGitContent{
				Bytes:      blobBytes,
				Executable: rec.newMode == "100755",
				From:       item.from,
			},
		})
	}

	return changes, nil
}

func (r *Repo) sameBytes(oid, at string) (bool, error) {
	if !isValidOID(oid) || allZeroOID(oid) {
		return false, nil
	}
	diskBytes, readErr := safefs.ReadBoundedRegular(at, math.MaxInt64)
	if readErr != nil {
		// Unreadable/non-regular/missing paths on disk never match a blob's bytes.
		//nolint:nilerr
		return false, nil
	}
	blobBytes, err := r.blob(oid)
	if err != nil {
		return false, err
	}
	return bytes.Equal(blobBytes, diskBytes), nil
}

func allZeroOID(oid string) bool {
	for i := range len(oid) {
		if oid[i] != '0' {
			return false
		}
	}
	return true
}

func (r *Repo) blobAt(commit, path string) (string, bool, error) {
	out, err := r.run([]string{"rev-parse", "--verify", "--quiet", commit + ":" + path}, localTimeout)
	if err != nil {
		return "", false, err
	}
	if !out.success {
		return "", false, nil
	}
	return trimmed(out.stdout), true, nil
}

func (r *Repo) lastCheckout() (string, bool, error) {
	out, err := r.run([]string{"--no-optional-locks", "log", "-g", "-z", "--format=%H %gs", "HEAD"}, localTimeout)
	if err != nil {
		return "", false, err
	}
	if !out.success {
		return "", false, nil
	}
	for _, entry := range bytes.Split(out.stdout, []byte{0}) {
		s := strings.TrimSpace(string(entry))
		oid, subject, ok := strings.Cut(s, " ")
		if !ok {
			continue
		}
		if strings.HasPrefix(subject, "checkout: moving from ") &&
			strings.HasSuffix(subject, " to "+oid) &&
			CheckOID(oid) == nil {
			return oid, true, nil
		}
	}
	return "", false, nil
}

func (r *Repo) base(target string) (string, bool, error) {
	if c, ok, err := r.applied(); err != nil || ok {
		return c, ok, err
	}
	if c, ok, err := r.lastCheckout(); err != nil || ok {
		return c, ok, err
	}
	hasHead, err := r.headExists()
	if err != nil || !hasHead {
		return "", false, err
	}
	if target != "" && r.HasCommit(target) {
		mb, ok, mbErr := r.mergeBase(target)
		if mbErr != nil {
			return "", false, mbErr
		}
		if ok {
			return mb, true, nil
		}
		return target, true, nil
	}
	h, err := r.Head()
	if err != nil {
		return "", false, err
	}
	return h.Commit, true, nil
}

func (r *Repo) mergeBase(target string) (string, bool, error) {
	if err := CheckOID(target); err != nil {
		return "", false, err
	}
	out, err := r.run([]string{"merge-base", "HEAD", target}, localTimeout)
	if err != nil {
		return "", false, err
	}
	if !out.success {
		return "", false, nil
	}
	return trimmed(out.stdout), true, nil
}

func (r *Repo) blob(oid string) ([]byte, error) {
	if err := CheckOID(oid); err != nil {
		return nil, err
	}
	out, err := r.git([]string{"cat-file", "blob", oid}, localTimeout)
	if err != nil {
		return nil, err
	}
	return out.stdout, nil
}

func (r *Repo) localStatus() (localStatus, error) {
	out, err := r.git([]string{
		"--no-optional-locks",
		"status", "--porcelain=v2", "-z", "--branch",
		"--untracked-files=all", "--ignored=traditional", "--ignore-submodules=none",
	}, localTimeout)
	if err != nil {
		return localStatus{}, err
	}
	var st localStatus
	for _, field := range bytes.Split(out.stdout, []byte{0}) {
		if len(field) == 0 {
			continue
		}
		if rest, ok := bytes.CutPrefix(field, []byte("# ")); ok {
			if oid, isOID := bytes.CutPrefix(rest, []byte("branch.oid ")); isOID {
				st.head = string(oid)
			} else if bytes.Equal(rest, []byte("branch.head (detached)")) {
				st.detached = true
			}
		} else {
			st.changes++
		}
	}
	return st, nil
}

func undoCheckout(gitDir string, before checkoutBefore) {
	repo := &Repo{root: filepath.Dir(gitDir)}
	if strings.HasPrefix(before.head, "refs/") {
		if _, err := repo.run([]string{"symbolic-ref", "HEAD", before.head}, localTimeout); err != nil {
			_ = err
		}
	} else if before.head != "" {
		if _, err := repo.run([]string{"update-ref", "--no-deref", "HEAD", before.head}, localTimeout); err != nil {
			_ = err
		}
	}
	if before.applied != "" {
		if _, err := repo.run([]string{"update-ref", AppliedRef, before.applied}, localTimeout); err != nil {
			_ = err
		}
	} else {
		if _, err := repo.run([]string{"update-ref", "-d", AppliedRef}, localTimeout); err != nil {
			_ = err
		}
	}
	removeIgnored(filepath.Join(gitDir, "index"))
	oldPath := filepath.Join(gitDir, oldIndexFile)
	if info, statErr := os.Stat(oldPath); statErr == nil && info.Size() > 0 {
		if renErr := os.Rename(oldPath, filepath.Join(gitDir, "index")); renErr != nil {
			_ = renErr
		}
	}
	removeIgnored(oldPath)
	removeIgnored(filepath.Join(gitDir, undoFile))
}

func undoUnfinished(dir, aside string, record undoRecord, keep func([]LocalChange) error) error {
	liveGit := filepath.Join(dir, ".git")
	repo := &Repo{root: dir}
	if hasHead, headErr := repo.headExists(); headErr == nil && hasHead {
		h, err := repo.Head()
		if err != nil {
			return err
		}
		if err := repo.keepFresh(h.Commit, keep); err != nil {
			return err
		}
	}
	undoCheckout(liveGit, checkoutBefore{head: record.head, applied: record.applied})
	if err := setWritable(aside, true); err != nil {
		_ = err
	}
	if err := setWritable(dir, true); err != nil {
		_ = err
	}
	if err := os.Rename(liveGit, filepath.Join(aside, ".git")); err != nil {
		return err
	}
	if err := readOnly(dir, false); err != nil {
		_ = err
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.Rename(aside, dir); err != nil {
		return err
	}
	return readOnly(dir, true)
}

type rawDiffRecord struct {
	newMode string
	oldOID  string
	newOID  string
	status  byte
	path    string
}

func parseRaw(out []byte) []rawDiffRecord {
	var records []rawDiffRecord
	fields := bytes.Split(out, []byte{0})
	for i := 0; i+1 < len(fields); i += 2 {
		head := strings.TrimPrefix(string(fields[i]), ":")
		parts := strings.Split(head, " ")
		if len(parts) != 5 {
			continue
		}
		status := byte('M')
		if len(parts[4]) > 0 {
			status = parts[4][0]
		}
		records = append(records, rawDiffRecord{
			newMode: parts[1],
			oldOID:  parts[2],
			newOID:  parts[3],
			status:  status,
			path:    string(fields[i+1]),
		})
	}
	return records
}

func asideOf(dir string) (string, error) {
	parent := filepath.Dir(dir)
	name := filepath.Base(dir)
	if parent == "" || parent == dir || name == "" || name == "." || name == "/" {
		return "", &InvalidPathError{Path: dir}
	}
	n := asideSeq.Add(1) - 1
	return filepath.Join(parent, fmt.Sprintf(".%s.mixtape-%d-%d", name, os.Getpid(), n)), nil
}

func unkeptOf(dir string) (string, error) {
	aside, err := asideOf(dir)
	if err != nil {
		return "", err
	}
	base := filepath.Base(aside)
	replaced := strings.Replace(base, ".mixtape-", unkeptMarker, 1)
	return filepath.Join(filepath.Dir(aside), replaced), nil
}

func putBack(aside, dir string, origErr error) error {
	if _, lErr := os.Lstat(dir); lErr != nil {
		if renErr := os.Rename(aside, dir); renErr == nil {
			if roErr := readOnly(dir, true); roErr != nil {
				_ = roErr
			}
			return origErr
		}
	}
	return fmt.Errorf("%w; the copy as it was is at %s", origErr, aside)
}

func clearStaleLocks(gitDir string) error {
	dirs := []string{gitDir}
	for len(dirs) > 0 {
		dir := dirs[len(dirs)-1]
		dirs = dirs[:len(dirs)-1]
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			p := filepath.Join(dir, entry.Name())
			info, lErr := os.Lstat(p)
			if lErr != nil {
				continue
			}
			if info.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if info.IsDir() {
				if entry.Name() != "objects" {
					dirs = append(dirs, p)
				}
				continue
			}
			if info.Mode().IsRegular() && filepath.Ext(p) == ".lock" && time.Since(info.ModTime()) > StaleLock {
				if rmErr := os.Remove(p); rmErr != nil {
					return rmErr
				}
			}
		}
	}
	return nil
}

type fileStatKey struct {
	size      int64
	mtimeSec  int64
	mtimeNsec int
	mode      fs.FileMode
}

func listWorkingTree(root string) map[string]fileStatKey {
	out := make(map[string]fileStatKey)
	dirs := []string{""}
	for len(dirs) > 0 {
		relDir := dirs[len(dirs)-1]
		dirs = dirs[:len(dirs)-1]
		fullDir := root
		if relDir != "" {
			fullDir = filepath.Join(root, relDir)
		}
		entries, err := os.ReadDir(fullDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if relDir == "" && entry.Name() == ".git" {
				continue
			}
			rel := entry.Name()
			if relDir != "" {
				rel = relDir + "/" + entry.Name()
			}
			info, lErr := os.Lstat(filepath.Join(root, rel))
			if lErr != nil {
				continue
			}
			if info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
				dirs = append(dirs, rel)
			} else {
				mt := info.ModTime()
				out[rel] = fileStatKey{
					size:      info.Size(),
					mtimeSec:  mt.Unix(),
					mtimeNsec: mt.Nanosecond(),
					mode:      info.Mode(),
				}
			}
		}
	}
	return out
}

func lateChanges(root string, before map[string]fileStatKey) []LocalChange {
	now := listWorkingTree(root)
	rels := make([]string, 0, len(now))
	for rel, st := range now {
		if prev, ok := before[rel]; !ok || prev != st {
			rels = append(rels, rel)
		}
	}
	sort.Strings(rels)
	changes := make([]LocalChange, 0, len(rels))
	for _, rel := range rels {
		changes = append(changes, LocalChange{
			Path:    rel,
			Content: OnDiskContent{Path: filepath.Join(root, rel)},
		})
	}
	return changes
}

func setWritable(dir string, writable bool) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return &InvalidPathError{Path: dir}
	}
	mode := info.Mode().Perm()
	want := mode &^ 0o222
	if writable {
		want = mode | 0o200
	}
	if want != mode {
		return os.Chmod(dir, want)
	}
	return nil
}

// readOnly strips write bits (0o222) from every regular file and directory in
// the working tree at root when lock is true (preserving executable bits 0o111,
// locking directories deepest-first), or restores owner write bit (0o200)
// top-down when lock is false. Skips .git and never follows symlinks.
func readOnly(root string, lock bool) error {
	visitedDirs := make([]string, 0, 8)
	stack := []string{root}
	for len(stack) > 0 {
		dir := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		if !lock {
			if err := setWritable(dir, true); err != nil {
				return err
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		visitedDirs = append(visitedDirs, dir)
		for _, entry := range entries {
			if dir == root && entry.Name() == ".git" {
				continue
			}
			p := filepath.Join(dir, entry.Name())
			info, lErr := os.Lstat(p)
			if lErr != nil {
				return lErr
			}
			if info.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if info.IsDir() {
				stack = append(stack, p)
			} else if info.Mode().IsRegular() {
				mode := info.Mode().Perm()
				want := mode | 0o200
				if lock {
					want = mode &^ 0o222
				}
				if want != mode {
					if chErr := os.Chmod(p, want); chErr != nil {
						return chErr
					}
				}
			}
		}
	}
	if lock {
		for i := len(visitedDirs) - 1; i >= 0; i-- {
			if err := setWritable(visitedDirs[i], false); err != nil {
				return err
			}
		}
	}
	return nil
}

func removeIgnored(path string) {
	if err := os.Remove(path); err != nil {
		_ = err
	}
}
