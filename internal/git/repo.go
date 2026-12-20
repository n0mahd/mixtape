//go:build unix

package git

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/safefs"
)

// Repo addresses a git working tree by its canonicalized top-level directory.
//
// A handle created with WithObjects attaches one persistent git cat-file --batch
// session (started on first use) and object-keyed tree/log caches; callers of
// WithObjects should call Close when done to reap the background cat-file child.
type Repo struct {
	root    string
	objects *objectCache
}

// Open opens the git repository whose top-level directory is exactly root
// (canonicalized). It returns ErrNotARepo if root is not a repository or is a
// subdirectory of one.
func Open(root string) (*Repo, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, &NotARepoError{Path: root}
	}
	canon, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, &NotARepoError{Path: root}
	}
	repo := &Repo{root: canon}
	out, err := repo.run([]string{"rev-parse", "--show-toplevel"}, localTimeout)
	if err != nil || !out.success {
		return nil, &NotARepoError{Path: canon}
	}
	top := trimmed(out.stdout)
	topCanon, err := filepath.EvalSymlinks(top)
	if err != nil || topCanon != canon {
		return nil, &NotARepoError{Path: canon}
	}
	return repo, nil
}

// Root returns the canonicalized top-level directory path of the repository.
func (r *Repo) Root() string {
	return r.root
}

// WithObjects returns a handle for the same repository with a shared
// git cat-file --batch session (started lazily on first use) and caches for
// tree listings and range logs. Call Close when finished.
func (r *Repo) WithObjects() *Repo {
	return &Repo{
		root:    r.root,
		objects: newObjectCache(),
	}
}

// Close stops any persistent git cat-file --batch session attached via
// WithObjects. Calling Close on a plain Repo or calling it repeatedly is a no-op.
func (r *Repo) Close() error {
	if r == nil || r.objects == nil {
		return nil
	}
	return r.objects.close()
}

func (r *Repo) object(name string, max uint64) (Object, bool, error) {
	if r.objects == nil {
		return nil, false, nil
	}
	obj, err := r.objects.get(r, name, max)
	return obj, true, err
}

// CurrentBranch returns the current branch name, or "" when HEAD is detached.
func (r *Repo) CurrentBranch() (string, error) {
	args := []string{"symbolic-ref", "--quiet", "--short", "HEAD"}
	out, err := r.run(args, localTimeout)
	if err != nil {
		return "", err
	}
	switch out.exitCode {
	case 0:
		return trimmed(out.stdout), nil
	case 1:
		return "", nil
	default:
		return "", commandError(args, out)
	}
}

// IsClean reports whether rel has no staged or unstaged changes and is not untracked.
func (r *Repo) IsClean(rel string) (bool, error) {
	if err := checkRel(rel); err != nil {
		return false, err
	}
	status, err := r.statusOf(rel)
	if err != nil {
		return false, err
	}
	return len(status) == 0, nil
}

// IsIgnored reports whether git ignores rel via .gitignore, .git/info/exclude,
// or the global excludes file. Tracked files are never reported as ignored.
func (r *Repo) IsIgnored(rel string) (bool, error) {
	if err := checkRel(rel); err != nil {
		return false, err
	}
	// git check-ignore takes pathnames and refuses --literal-pathspecs.
	args := []string{"check-ignore", "-q", "--", rel}
	out, err := r.runWith(args, localTimeout, false, nil)
	if err != nil {
		return false, err
	}
	switch out.exitCode {
	case 0:
		return true, nil
	case 1:
		return false, nil
	default:
		return false, commandError(args, out)
	}
}

// HasIgnored reports whether rel, or anything inside it, is ignored by git.
func (r *Repo) HasIgnored(rel string) (bool, error) {
	if err := checkRel(rel); err != nil {
		return false, err
	}
	out, err := r.git([]string{
		"status", "--porcelain=v1", "-z",
		"--untracked-files=all", "--ignored=matching",
		"--", rel,
	}, localTimeout)
	if err != nil {
		return false, err
	}
	for _, entry := range bytes.Split(out.stdout, []byte{0}) {
		if bytes.HasPrefix(entry, []byte("!! ")) {
			return true, nil
		}
	}
	return false, nil
}

// DirtyPaths returns, for each path in paths, whether it has staged, unstaged,
// or untracked changes under it, using a single git status invocation.
func (r *Repo) DirtyPaths(paths []string) ([]bool, error) {
	if len(paths) == 0 {
		return []bool{}, nil
	}
	for _, rel := range paths {
		if err := checkRel(rel); err != nil {
			return nil, err
		}
	}
	args := make([]string, 0, 6+len(paths))
	args = append(args, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=no", "--")
	args = append(args, paths...)

	out, err := r.git(args, localTimeout)
	if err != nil {
		return nil, err
	}

	dirty := make([]bool, len(paths))
	rawFields := bytes.Split(out.stdout, []byte{0})
	fields := make([][]byte, 0, len(rawFields))
	for _, f := range rawFields {
		if len(f) > 0 {
			fields = append(fields, f)
		}
	}

	for idx := 0; idx < len(fields); idx++ {
		entry := fields[idx]
		var status []byte
		if len(entry) >= 2 {
			status = entry[:2]
		}
		named := make([][]byte, 0, 2)
		if len(entry) > 3 {
			named = append(named, entry[3:])
		}
		if bytes.IndexByte(status, 'R') >= 0 || bytes.IndexByte(status, 'C') >= 0 {
			if idx+1 < len(fields) {
				idx++
				named = append(named, fields[idx])
			}
		}
		for _, path := range named {
			matched := false
			for i, rel := range paths {
				relBytes := bytes.TrimSuffix([]byte(rel), []byte("/"))
				if bytes.Equal(path, relBytes) ||
					(len(path) > len(relBytes) && bytes.HasPrefix(path, relBytes) && path[len(relBytes)] == '/') {
					dirty[i] = true
					matched = true
				}
			}
			// If git reports a spelling none of the requested paths has (e.g., on a
			// case-insensitive filesystem), conservatively mark all paths dirty.
			if !matched {
				for i := range dirty {
					dirty[i] = true
				}
			}
		}
	}
	return dirty, nil
}

// EnsureClean returns nil if rel is clean, or DirtyError otherwise.
func (r *Repo) EnsureClean(rel string) error {
	clean, err := r.IsClean(rel)
	if err != nil {
		return err
	}
	if !clean {
		return &DirtyError{Path: rel}
	}
	return nil
}

// CommitFile commits exactly rel (its working-tree content) with message
// (appending MixtapeTrailer if no Mixtape-Change trailer is present). Other
// staged and unstaged changes remain untouched. If requireBranch is non-empty,
// HEAD must be on that branch before anything is modified. Returns the new HEAD SHA.
func (r *Repo) CommitFile(rel, message, requireBranch string) (string, error) {
	if err := checkRel(rel); err != nil {
		return "", err
	}
	if requireBranch != "" {
		actual, err := r.CurrentBranch()
		if err != nil {
			return "", err
		}
		if actual != requireBranch {
			return "", &WrongBranchError{Expected: requireBranch, Actual: actual}
		}
	}
	if info, statErr := os.Stat(filepath.Join(r.root, rel)); statErr == nil && info.IsDir() {
		return "", &InvalidPathError{Path: rel}
	}
	status, err := r.statusOf(rel)
	if err != nil {
		return "", err
	}
	if len(status) == 0 {
		return "", ErrNothingToCommit
	}
	untracked := bytes.HasPrefix(status, []byte("??"))
	plainlyModified := bytes.HasPrefix(status, []byte(" M"))
	if !untracked && !plainlyModified {
		hasHead, headErr := r.headExists()
		if headErr != nil {
			return "", headErr
		}
		if hasHead {
			matches, matchErr := r.matchesHead(rel)
			if matchErr != nil {
				return "", matchErr
			}
			if matches {
				return "", ErrNothingToCommit
			}
		}
	}
	if untracked {
		if _, addErr := r.git([]string{"add", "--", rel}, localTimeout); addErr != nil {
			return "", addErr
		}
	}
	msg := WithMixtapeTrailer(message)
	commitArgs := []string{"commit", "--only", "--no-verify", "--quiet", "-m", msg, "--", rel}
	if _, commitErr := r.git(commitArgs, localTimeout); commitErr != nil {
		if untracked {
			if _, rmErr := r.run([]string{"rm", "--cached", "--quiet", "--", rel}, localTimeout); rmErr != nil {
				_ = rmErr
			}
		}
		return "", commitErr
	}
	out, err := r.git([]string{"rev-parse", "HEAD"}, localTimeout)
	if err != nil {
		return "", err
	}
	return trimmed(out.stdout), nil
}

// CommitPaths commits the working-tree state of paths (files or folders,
// including additions and deletions) as a single commit while leaving unrelated
// changes untouched. Returns the new HEAD SHA.
func (r *Repo) CommitPaths(paths []string, message, requireBranch string) (string, error) {
	if len(paths) == 0 {
		return "", ErrNothingToCommit
	}
	for _, rel := range paths {
		if err := checkRel(rel); err != nil {
			return "", err
		}
	}
	if requireBranch != "" {
		actual, err := r.CurrentBranch()
		if err != nil {
			return "", err
		}
		if actual != requireBranch {
			return "", &WrongBranchError{Expected: requireBranch, Actual: actual}
		}
	}
	changed, err := r.DirtyPaths(paths)
	if err != nil {
		return "", err
	}
	dirty := make([]string, 0, len(paths))
	for i, d := range changed {
		if d {
			dirty = append(dirty, paths[i])
		}
	}
	if len(dirty) == 0 {
		return "", ErrNothingToCommit
	}

	addArgs := make([]string, 0, 3+len(dirty))
	addArgs = append(addArgs, "add", "-A", "--")
	addArgs = append(addArgs, dirty...)
	if _, addErr := r.git(addArgs, localTimeout); addErr != nil {
		return "", addErr
	}

	msg := WithMixtapeTrailer(message)
	commitArgs := make([]string, 0, 6+len(dirty))
	commitArgs = append(commitArgs, "commit", "--no-verify", "--quiet", "-m", msg, "--")
	commitArgs = append(commitArgs, dirty...)
	if _, commitErr := r.git(commitArgs, localTimeout); commitErr != nil {
		hasHead, headErr := r.headExists()
		if headErr == nil {
			var undoHead []string
			if hasHead {
				undoHead = []string{"reset", "-q", "HEAD", "--"}
			} else {
				undoHead = []string{"rm", "-r", "-q", "--cached", "--ignore-unmatch", "--"}
			}
			undoArgs := make([]string, 0, len(undoHead)+len(dirty))
			undoArgs = append(undoArgs, undoHead...)
			undoArgs = append(undoArgs, dirty...)
			if _, undoErr := r.run(undoArgs, localTimeout); undoErr != nil {
				_ = undoErr
			}
		}
		return "", commitErr
	}
	out, err := r.git([]string{"rev-parse", "HEAD"}, localTimeout)
	if err != nil {
		return "", err
	}
	return trimmed(out.stdout), nil
}

// RestorePaths restores paths back to HEAD: tracked files are restored,
// untracked files under them are removed, and index entries are reset.
func (r *Repo) RestorePaths(paths []string) error {
	for _, rel := range paths {
		if err := checkRel(rel); err != nil {
			return err
		}
	}
	head, err := r.headExists()
	if err != nil {
		return err
	}
	var firstErr error
	for _, rel := range paths {
		if restoreErr := r.restoreOne(rel, head); restoreErr != nil && firstErr == nil {
			firstErr = restoreErr
		}
	}
	return firstErr
}

func (r *Repo) restoreOne(rel string, head bool) error {
	var undoIndex []string
	if head {
		undoIndex = []string{"reset", "-q", "HEAD", "--", rel}
	} else {
		undoIndex = []string{"rm", "-r", "-q", "--cached", "--ignore-unmatch", "--", rel}
	}
	if _, undoErr := r.run(undoIndex, localTimeout); undoErr != nil {
		_ = undoErr
	}
	inHead := false
	if head {
		listed, err := r.git([]string{"ls-tree", "--name-only", "HEAD", "--", rel}, localTimeout)
		if err != nil {
			return err
		}
		inHead = len(listed.stdout) > 0
	}
	if _, err := r.git([]string{"clean", "-fdq", "--", rel}, localTimeout); err != nil {
		return err
	}
	if inHead {
		if _, err := r.git([]string{"checkout", "HEAD", "--", rel}, localTimeout); err != nil {
			return err
		}
	}
	return nil
}

// CloneOrOpen clones remote into dir (--no-checkout) on first use, or opens the
// existing clone, neutralizes checkout attributes, and points origin at remote.
func CloneOrOpen(remote, dir string) (*Repo, error) {
	if err := checkRemote(remote); err != nil {
		return nil, err
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".git")); errors.Is(statErr, os.ErrNotExist) {
		parent := filepath.Dir(dir)
		if parent == "" || parent == dir {
			return nil, &InvalidPathError{Path: dir}
		}
		if err := os.MkdirAll(parent, 0o750); err != nil {
			return nil, err
		}
		at := &Repo{root: parent}
		if _, err := at.git([]string{"clone", "--quiet", "--no-checkout", "--", remote, dir}, pushTimeout); err != nil {
			return nil, err
		}
	}
	repo, err := Open(dir)
	if err != nil {
		return nil, err
	}
	if err := repo.NeutralAttributes(); err != nil {
		return nil, err
	}
	if err := repo.SetOrigin(remote); err != nil {
		return nil, err
	}
	return repo, nil
}

// NeutralAttributes writes .git/info/attributes (which outranks in-tree
// .gitattributes) to disable smudge/clean filters, line-ending conversions,
// ident expansion, and working-tree re-encoding. Writes nothing if already set.
func (r *Repo) NeutralAttributes() error {
	const neutral = "* -text -eol -ident -filter -working-tree-encoding\n"
	out, err := r.git([]string{"rev-parse", "--git-path", "info/attributes"}, localTimeout)
	if err != nil {
		return err
	}
	rel := trimmed(out.stdout)
	file := rel
	if !filepath.IsAbs(rel) {
		file = filepath.Join(r.root, rel)
	}
	if existing, readErr := safefs.ReadBoundedRegular(file, 4096); readErr == nil && string(existing) == neutral {
		return nil
	}
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	return safefs.WriteAtomicPath(file, []byte(neutral), 0o644)
}

// FetchFrom fetches commit from url without adding a remote or writing
// FETCH_HEAD, unless commit is already present locally.
func (r *Repo) FetchFrom(url, commit string) error {
	if err := CheckOID(commit); err != nil {
		return err
	}
	if err := checkRemote(url); err != nil {
		return err
	}
	if r.HasCommit(commit) {
		return nil
	}
	_, err := r.git([]string{
		"fetch", "--quiet", "--no-tags", "--no-write-fetch-head",
		"--", url, commit,
	}, pushTimeout)
	return err
}

// SetOrigin points remote "origin" at remote, adding it if missing, without
// rewriting git config if already identical.
func (r *Repo) SetOrigin(remote string) error {
	if err := checkRemote(remote); err != nil {
		return err
	}
	existing, ok, err := r.config("remote.origin.url")
	if err != nil {
		return err
	}
	if ok {
		if existing == remote {
			return nil
		}
		_, err = r.git([]string{"remote", "set-url", "origin", remote}, localTimeout)
		return err
	}
	_, err = r.git([]string{"remote", "add", "origin", remote}, localTimeout)
	return err
}

// InitOrOpen opens the repository at dir, or initializes a new empty repository
// there first, and ensures NeutralAttributes is configured.
func InitOrOpen(dir string) (*Repo, error) {
	if _, statErr := os.Stat(filepath.Join(dir, ".git")); errors.Is(statErr, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, err
		}
		at := &Repo{root: dir}
		if _, err := at.git([]string{"init", "--quiet"}, localTimeout); err != nil {
			return nil, err
		}
	}
	repo, err := Open(dir)
	if err != nil {
		return nil, err
	}
	if err := repo.NeutralAttributes(); err != nil {
		return nil, err
	}
	return repo, nil
}

// InitStarter initializes a brand-new starter knowledge repository at dir on
// branch main with AGENTS.md, skills/, memory/, hooks/, agents/ and an initial
// commit. Refuses if dir already exists and is non-empty.
func InitStarter(dir string) (*Repo, error) {
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return nil, err
	}
	if entries, readErr := os.ReadDir(dir); readErr == nil {
		if len(entries) > 0 {
			return nil, &NotARepoError{Path: dir}
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return nil, readErr
	}

	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	root, err := safefs.OpenRootNoSymlinkAncestors(dir)
	if err != nil {
		return nil, err
	}
	defer closeIgnored(root)

	for _, sub := range []string{"skills", "memory", "hooks", "agents"} {
		if mkErr := root.MkdirAll(sub, 0o750); mkErr != nil {
			return nil, mkErr
		}
		if wErr := root.WriteAtomic(sub+"/.gitkeep", nil, 0o644); wErr != nil {
			return nil, wErr
		}
	}
	const starterAgents = "# Agent instructions\n\nMixtape gives these instructions to every agent on every machine it manages. Edit them in the hub.\n"
	if wErr := root.WriteAtomic("AGENTS.md", []byte(starterAgents), 0o644); wErr != nil {
		return nil, wErr
	}

	at := &Repo{root: dir}
	if _, err := at.git([]string{"init", "--quiet", "-b", "main"}, localTimeout); err != nil {
		return nil, err
	}
	if _, err := at.git([]string{"add", "-A"}, localTimeout); err != nil {
		return nil, err
	}
	nameOut, nameErr := at.run([]string{"config", "user.name"}, localTimeout)
	hasName := nameErr == nil && nameOut.success && trimmed(nameOut.stdout) != ""
	emailOut, emailErr := at.run([]string{"config", "user.email"}, localTimeout)
	hasEmail := emailErr == nil && emailOut.success && trimmed(emailOut.stdout) != ""

	args := []string{"-c", "commit.gpgsign=false"}
	if !hasName {
		args = append(args, "-c", "user.name=Mixtape")
	}
	if !hasEmail {
		args = append(args, "-c", "user.email=mixtape@localhost")
	}
	args = append(args, "commit", "--quiet", "--no-verify", "-m", "Start the knowledge repo")
	if _, err := at.git(args, localTimeout); err != nil {
		return nil, err
	}
	return Open(dir)
}

// FetchCommit fetches commit from origin unless it is already present locally.
func (r *Repo) FetchCommit(commit string) error {
	if err := CheckOID(commit); err != nil {
		return err
	}
	have, err := r.run([]string{"cat-file", "-e", commit + "^{commit}"}, localTimeout)
	if err != nil {
		return err
	}
	if have.success {
		return nil
	}
	if _, fetchErr := r.git([]string{"fetch", "--quiet", "--no-tags", "origin", commit}, pushTimeout); fetchErr != nil {
		if _, fallbackErr := r.git([]string{"fetch", "--quiet", "--no-tags", "origin"}, pushTimeout); fallbackErr != nil {
			return fallbackErr
		}
	}
	return nil
}

// TreeOf returns the root tree OID of commit.
func (r *Repo) TreeOf(commit string) (string, error) {
	if err := CheckOID(commit); err != nil {
		return "", err
	}
	name := commit + "^{tree}"
	if obj, hasSess, err := r.object(name, ^uint64(0)); hasSess {
		if err != nil {
			return "", err
		}
		if found, ok := obj.(FoundObject); ok && found.Kind == "tree" {
			return found.OID, nil
		}
		return "", &CommandError{
			Args:   []string{"rev-parse", name},
			Stderr: "no such commit here",
		}
	}
	out, err := r.git([]string{"rev-parse", "--verify", name}, localTimeout)
	if err != nil {
		return "", err
	}
	return trimmed(out.stdout), nil
}

// HasTree reports whether the repository holds tree and every object reachable
// from it (read-only).
func (r *Repo) HasTree(tree string) bool {
	if CheckOID(tree) != nil {
		return false
	}
	typeOut, err := r.run([]string{"cat-file", "-t", tree}, localTimeout)
	if err != nil || !typeOut.success || trimmed(typeOut.stdout) != "tree" {
		return false
	}
	revOut, err := r.run([]string{"rev-list", "--objects", "--quiet", tree}, localTimeout)
	return err == nil && revOut.success
}

// CommitForTree synthesizes a deterministic rootless commit for tree with a
// fixed author/committer and timestamp 0. Writes the object only if absent.
func (r *Repo) CommitForTree(tree string) (string, error) {
	if err := CheckOID(tree); err != nil {
		return "", err
	}
	body := fmt.Sprintf(
		"tree %s\nauthor Mixtape <mixtape@invalid> 0 +0000\ncommitter Mixtape <mixtape@invalid> 0 +0000\n\nThe tree of a Mixtape update\n",
		tree,
	)
	hash := func(write bool) (string, error) {
		args := []string{"hash-object", "-t", "commit", "--stdin"}
		if write {
			args = []string{"hash-object", "-w", "-t", "commit", "--stdin"}
		}
		out, err := r.runInput(args, []byte(body), localTimeout)
		if err != nil {
			return "", err
		}
		if !out.success {
			return "", commandError(args, out)
		}
		return trimmed(out.stdout), nil
	}
	id, err := hash(false)
	if err != nil {
		return "", err
	}
	if r.HasCommit(id) {
		return id, nil
	}
	return hash(true)
}

// Unpushed returns how many commits HEAD is ahead of its upstream, or (_, false, nil)
// when the branch tracks no upstream.
func (r *Repo) Unpushed() (uint32, bool, error) {
	out, err := r.run([]string{"rev-list", "--count", "@{upstream}..HEAD"}, localTimeout)
	if err != nil {
		return 0, false, err
	}
	if !out.success {
		return 0, false, nil
	}
	n, parseErr := strconv.ParseUint(trimmed(out.stdout), 10, 32)
	if parseErr != nil {
		// Unparseable count output is treated as absent, matching Rust .parse().ok().
		//nolint:nilerr
		return 0, false, nil
	}
	return uint32(n), true, nil
}

// UpstreamHead returns the commit and tree OIDs of the current branch's
// upstream, or (_, false, nil) when the branch tracks nothing.
func (r *Repo) UpstreamHead() (CommitTree, bool, error) {
	out, err := r.run([]string{"rev-parse", "@{upstream}", "@{upstream}^{tree}"}, localTimeout)
	if err != nil {
		return CommitTree{}, false, err
	}
	if !out.success {
		return CommitTree{}, false, nil
	}
	lines := strings.Split(strings.TrimRight(string(out.stdout), "\r\n"), "\n")
	if len(lines) < 2 {
		return CommitTree{}, false, nil
	}
	c := strings.TrimSpace(lines[0])
	t := strings.TrimSpace(lines[1])
	if c == "" || t == "" {
		return CommitTree{}, false, nil
	}
	return CommitTree{Commit: c, Tree: t}, true, nil
}

// IsPushed reports whether commit is reachable from the current branch's
// upstream. Returns (false, false, nil) when the branch tracks no upstream.
func (r *Repo) IsPushed(commit string) (bool, bool, error) {
	if err := CheckOID(commit); err != nil {
		return false, false, err
	}
	up, ok, err := r.UpstreamHead()
	if err != nil || !ok {
		return false, false, err
	}
	return r.isAncestorOf(commit, up.Commit)
}

// IsPushedWith evaluates IsPushed using an already-read RemoteInfo, avoiding
// subprocesses when the upstream matches commit or HEAD is ahead.
func (r *Repo) IsPushedWith(info *RemoteInfo, commit string) (bool, bool, error) {
	if err := CheckOID(commit); err != nil {
		return false, false, err
	}
	if info == nil || info.Upstream == nil {
		return false, false, nil
	}
	if info.Upstream.Commit == commit {
		return true, true, nil
	}
	if info.Ahead != nil && *info.Ahead > 0 && info.Head != nil && info.Head.Commit == commit {
		return false, true, nil
	}
	return r.isAncestorOf(commit, info.Upstream.Commit)
}

func (r *Repo) isAncestorOf(commit, upstream string) (bool, bool, error) {
	args := []string{"merge-base", "--is-ancestor", commit, upstream}
	out, err := r.run(args, localTimeout)
	if err != nil {
		return false, false, err
	}
	switch out.exitCode {
	case 0:
		return true, true, nil
	case 1:
		return false, true, nil
	default:
		return false, false, commandError(args, out)
	}
}

// UnpushedTouchingTo returns commits reachable from commit (but not the current
// branch's upstream) that touch rel, newest first.
func (r *Repo) UnpushedTouchingTo(commit, rel string) ([]string, error) {
	if err := CheckOID(commit); err != nil {
		return nil, err
	}
	up, ok, err := r.UpstreamHead()
	if err != nil {
		return nil, err
	}
	upstream := ""
	if ok {
		upstream = up.Commit
	}
	return r.touchingSince(upstream, commit, rel)
}

// UnpushedTouchingWith is like UnpushedTouchingTo using an already-read RemoteInfo.
func (r *Repo) UnpushedTouchingWith(info *RemoteInfo, commit, rel string) ([]string, error) {
	if err := CheckOID(commit); err != nil {
		return nil, err
	}
	upstream := ""
	if info != nil && info.Upstream != nil {
		upstream = info.Upstream.Commit
	}
	return r.touchingSince(upstream, commit, rel)
}

func (r *Repo) touchingSince(upstream, rev, rel string) ([]string, error) {
	revRange := rev
	if upstream != "" {
		if err := CheckOID(upstream); err != nil {
			return nil, err
		}
		revRange = upstream + ".." + rev
	}
	out, err := r.git([]string{"rev-list", "--full-history", revRange, "--", rel}, localTimeout)
	if err != nil {
		return nil, err
	}
	var commits []string
	for _, line := range strings.Split(string(out.stdout), "\n") {
		l := strings.TrimSpace(line)
		if l != "" {
			commits = append(commits, l)
		}
	}
	return commits, nil
}

// CommitsSince returns how many commits HEAD has that base does not, or
// (0, false, nil) if base is unknown in this repository.
func (r *Repo) CommitsSince(base string) (uint32, bool, error) {
	if err := CheckOID(base); err != nil {
		return 0, false, err
	}
	out, err := r.run([]string{"rev-list", "--count", base + "..HEAD"}, localTimeout)
	if err != nil {
		return 0, false, err
	}
	if !out.success {
		return 0, false, nil
	}
	n, parseErr := strconv.ParseUint(trimmed(out.stdout), 10, 32)
	if parseErr != nil {
		// Unparseable count output is treated as absent, matching Rust .parse().ok().
		//nolint:nilerr
		return 0, false, nil
	}
	return uint32(n), true, nil
}

// Head returns HEAD's commit OID and root tree OID.
func (r *Repo) Head() (CommitTree, error) {
	out, err := r.git([]string{"rev-parse", "HEAD", "HEAD^{tree}"}, localTimeout)
	if err != nil {
		return CommitTree{}, err
	}
	lines := strings.Split(strings.TrimRight(string(out.stdout), "\r\n"), "\n")
	if len(lines) < 2 {
		return CommitTree{}, &CommandError{Args: []string{"rev-parse", "HEAD"}, Stderr: "no HEAD"}
	}
	c := strings.TrimSpace(lines[0])
	t := strings.TrimSpace(lines[1])
	if c == "" || t == "" {
		return CommitTree{}, &CommandError{Args: []string{"rev-parse", "HEAD"}, Stderr: "no HEAD"}
	}
	return CommitTree{Commit: c, Tree: t}, nil
}

// RemoteURL returns the URL of the remote tracked by the current branch, or
// origin's URL if untracked, or "" when neither exists.
func (r *Repo) RemoteURL() (string, error) {
	info, err := r.RemoteInfo()
	if err != nil {
		return "", err
	}
	return info.URL, nil
}

// RemoteInfo reads the current branch, HEAD, upstream, ahead count, and remote
// configuration together using one git for-each-ref and one git config call.
func (r *Repo) RemoteInfo() (RemoteInfo, error) {
	type refLine struct {
		current  bool
		name     string
		commit   string
		tree     string
		upstream string
		track    string
	}

	const format = "--format=%(HEAD)%00%(refname)%00%(objectname)%00%(tree)%00%(upstream)%00%(upstream:track,nobracket)"
	out, err := r.git([]string{"for-each-ref", format, "refs/heads", "refs/remotes"}, localTimeout)
	if err != nil {
		return RemoteInfo{}, err
	}

	var refs []refLine
	for _, line := range strings.Split(string(out.stdout), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\x00")
		if len(fields) < 5 {
			continue
		}
		track := ""
		if len(fields) >= 6 {
			track = fields[5]
		}
		refs = append(refs, refLine{
			current:  fields[0] == "*",
			name:     fields[1],
			commit:   fields[2],
			tree:     fields[3],
			upstream: fields[4],
			track:    track,
		})
	}

	var info RemoteInfo
	var current *refLine
	for i := range refs {
		if refs[i].current {
			current = &refs[i]
			break
		}
	}

	if current != nil {
		if b, ok := strings.CutPrefix(current.name, "refs/heads/"); ok {
			info.Branch = b
		}
		if CheckOID(current.commit) == nil && CheckOID(current.tree) == nil {
			ct := CommitTree{Commit: current.commit, Tree: current.tree}
			info.Head = &ct
		}
		if current.upstream != "" {
			for i := range refs {
				if refs[i].name == current.upstream && CheckOID(refs[i].commit) == nil && CheckOID(refs[i].tree) == nil {
					up := CommitTree{Commit: refs[i].commit, Tree: refs[i].tree}
					info.Upstream = &up
					break
				}
			}
			if info.Upstream != nil {
				var ahead uint32
				for _, part := range strings.Split(current.track, ", ") {
					if rest, ok := strings.CutPrefix(part, "ahead "); ok {
						if n, parseErr := strconv.ParseUint(rest, 10, 32); parseErr == nil {
							ahead = uint32(n)
							break
						}
					}
				}
				info.Ahead = &ahead
			}
		}
	} else {
		branch, bErr := r.CurrentBranch()
		if bErr != nil {
			return RemoteInfo{}, bErr
		}
		info.Branch = branch
		if head, headErr := r.Head(); headErr == nil {
			info.Head = &head
		}
	}

	cfgArgs := []string{"config", "-z", "--get-regexp", `^(branch\..*\.(remote|merge)|remote\..*\.url|core\.sshcommand)$`}
	cfgOut, err := r.run(cfgArgs, localTimeout)
	if err != nil {
		return RemoteInfo{}, err
	}
	if cfgOut.exitCode != 0 && cfgOut.exitCode != 1 {
		return RemoteInfo{}, commandError([]string{"config", "--get-regexp"}, cfgOut)
	}

	values := make(map[string]string)
	for _, entry := range bytes.Split(cfgOut.stdout, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		text := string(entry)
		key, val, ok := strings.Cut(text, "\n")
		if !ok {
			key = text
			val = ""
		}
		values[key] = val
	}

	get := func(section, sub, key string) string {
		if v := values[section+"."+sub+"."+key]; v != "" {
			return v
		}
		return ""
	}
	if info.Branch != "" {
		info.Remote = get("branch", info.Branch, "remote")
		info.Merge = get("branch", info.Branch, "merge")
	}
	remote := info.Remote
	if remote == "" {
		remote = "origin"
	}
	info.URL = get("remote", remote, "url")
	_, info.sshCommand = values["core.sshcommand"]
	return info, nil
}

// Push pushes the current branch to its configured upstream without prompting.
func (r *Repo) Push() error {
	info, err := r.RemoteInfo()
	if err != nil {
		return err
	}
	return r.pushWith(&info, "")
}

// PushCommit pushes commit (not necessarily HEAD) to the current branch's
// configured upstream without prompting.
func (r *Repo) PushCommit(commit string) error {
	if err := CheckOID(commit); err != nil {
		return err
	}
	info, err := r.RemoteInfo()
	if err != nil {
		return err
	}
	return r.pushWith(&info, commit)
}

// PushCommitWith pushes commit using an already-read RemoteInfo so only the
// push subprocess is spawned.
func (r *Repo) PushCommitWith(info *RemoteInfo, commit string) error {
	if err := CheckOID(commit); err != nil {
		return err
	}
	return r.pushWith(info, commit)
}

func (r *Repo) pushWith(info *RemoteInfo, commit string) error {
	if info == nil || info.Branch == "" {
		branch := ""
		if info != nil {
			branch = info.Branch
		}
		return &NoUpstreamError{Branch: branch}
	}
	if info.Remote == "" || info.Merge == "" {
		return &NoUpstreamError{Branch: info.Branch}
	}
	if strings.HasPrefix(info.Remote, "-") || info.Remote == "." || strings.HasPrefix(info.Merge, "-") {
		return &NoUpstreamError{Branch: info.Branch}
	}
	refspec := fmt.Sprintf("refs/heads/%s:%s", info.Branch, info.Merge)
	if commit != "" {
		refspec = fmt.Sprintf("%s:%s", commit, info.Merge)
	}
	args := []string{"push", "--porcelain", "--no-verify", info.Remote, refspec}

	_, hasGitSSHCmd := os.LookupEnv("GIT_SSH_COMMAND")
	_, hasGitSSH := os.LookupEnv("GIT_SSH")
	var extraEnv []string
	if !info.sshCommand && !hasGitSSHCmd && !hasGitSSH {
		extraEnv = []string{"GIT_SSH_COMMAND=ssh -o BatchMode=yes"}
	}
	out, err := r.runWith(args, pushTimeout, true, extraEnv)
	if err != nil {
		return err
	}
	if !out.success {
		return commandError(args, out)
	}
	return nil
}

// HasCommit reports whether commit exists as a commit object in this repository.
func (r *Repo) HasCommit(commit string) bool {
	if CheckOID(commit) != nil {
		return false
	}
	if obj, hasSess, err := r.object(commit+"^{commit}", ^uint64(0)); hasSess {
		if err != nil {
			return false
		}
		found, ok := obj.(FoundObject)
		return ok && found.Kind == "commit"
	}
	out, err := r.run([]string{"cat-file", "-e", commit + "^{commit}"}, localTimeout)
	return err == nil && out.success
}

// ChangedPaths returns file-level differences between base and head (renames
// shown as delete + add). When base is empty, every file in head is ChangeAdded.
func (r *Repo) ChangedPaths(base, head string) ([]ChangedPath, error) {
	if err := CheckOID(head); err != nil {
		return nil, err
	}
	if base == "" {
		out, err := r.git([]string{"ls-tree", "-r", "-z", "--name-only", "--full-tree", head}, localTimeout)
		if err != nil {
			return nil, err
		}
		paths := nulSplit(out.stdout)
		res := make([]ChangedPath, 0, len(paths))
		for _, p := range paths {
			res = append(res, ChangedPath{Change: ChangeAdded, Path: p})
		}
		return res, nil
	}
	if err := CheckOID(base); err != nil {
		return nil, err
	}
	if r.objects != nil {
		if base == head {
			return []ChangedPath{}, nil
		}
		oldTree, err := r.TreeOf(base)
		if err != nil {
			return nil, err
		}
		newTree, err := r.TreeOf(head)
		if err != nil {
			return nil, err
		}
		diff, err := r.DiffTree(oldTree, newTree)
		if err != nil {
			return nil, err
		}
		res := make([]ChangedPath, 0, len(diff))
		for _, c := range diff {
			res = append(res, ChangedPath{Change: c.Change, Path: c.Path})
		}
		return res, nil
	}

	out, err := r.git([]string{
		"diff", "--name-status", "-z", "--no-renames", "--no-ext-diff", base, head,
	}, localTimeout)
	if err != nil {
		return nil, err
	}
	parts := nulSplit(out.stdout)
	changed := make([]ChangedPath, 0, len(parts)/2)
	for i := 0; i+1 < len(parts); i += 2 {
		status := parts[i]
		path := parts[i+1]
		change := ChangeModified
		if len(status) > 0 {
			switch status[0] {
			case 'A':
				change = ChangeAdded
			case 'D':
				change = ChangeDeleted
			}
		}
		changed = append(changed, ChangedPath{Change: change, Path: path})
	}
	return changed, nil
}

// FilesAt reads the blobs at paths in commit, each capped at max bytes and
// cumulatively capped at budget bytes. Invalid, oversized, over-budget, or
// unreadable paths are recorded in FilesAt.Skipped; non-file paths are omitted.
func (r *Repo) FilesAt(commit string, paths []string, max, budget uint64) (FilesAt, error) {
	if err := CheckOID(commit); err != nil {
		return FilesAt{}, err
	}
	var out FilesAt
	wanted := make([]string, 0, len(paths))
	for _, p := range paths {
		if !strings.ContainsAny(p, "\n\r") && checkRel(p) == nil {
			wanted = append(wanted, p)
		} else {
			out.Skipped = append(out.Skipped, p)
		}
	}
	if len(wanted) == 0 {
		return out, nil
	}

	if r.objects != nil {
		var total uint64
		for _, p := range wanted {
			obj, _, err := r.object(commit+":"+p, max)
			if err != nil {
				out.Skipped = append(out.Skipped, p)
				continue
			}
			switch v := obj.(type) {
			case FoundObject:
				if v.Kind == "blob" && v.HasData {
					if total <= budget && v.Size <= budget-total {
						total += v.Size
						out.Files = append(out.Files, FileEntry{Path: p, Data: v.Data})
					} else {
						out.Skipped = append(out.Skipped, p)
					}
				}
			case MissingObject:
			}
		}
		return out, nil
	}

	var ask strings.Builder
	for _, p := range wanted {
		ask.WriteString(commit)
		ask.WriteByte(':')
		ask.WriteString(p)
		ask.WriteByte('\n')
	}
	checkOut, err := r.gitWithInput(
		[]string{"cat-file", "--batch-check=%(objectname) %(objecttype) %(objectsize)"},
		[]byte(ask.String()),
	)
	if err != nil {
		return FilesAt{}, err
	}

	type pathOID struct {
		path string
		oid  string
	}
	answers := strings.Split(strings.TrimSuffix(string(checkOut.stdout), "\n"), "\n")
	var blobs []pathOID
	var total uint64
	for i, p := range wanted {
		if i >= len(answers) {
			out.Skipped = append(out.Skipped, p)
			continue
		}
		fields := strings.Split(answers[i], " ")
		if len(fields) != 3 || fields[1] != "blob" || CheckOID(fields[0]) != nil {
			continue
		}
		size, parseErr := strconv.ParseUint(fields[2], 10, 64)
		if parseErr == nil && size <= max && total <= budget && size <= budget-total {
			total += size
			blobs = append(blobs, pathOID{path: p, oid: fields[0]})
		} else {
			out.Skipped = append(out.Skipped, p)
		}
	}
	if len(blobs) == 0 {
		return out, nil
	}

	var blobAsk strings.Builder
	for _, b := range blobs {
		blobAsk.WriteString(b.oid)
		blobAsk.WriteByte('\n')
	}
	readOut, err := r.gitWithInput([]string{"cat-file", "--batch"}, []byte(blobAsk.String()))
	if err != nil {
		return FilesAt{}, err
	}

	rest := readOut.stdout
	for _, b := range blobs {
		nl := bytes.IndexByte(rest, '\n')
		if nl < 0 {
			out.Skipped = append(out.Skipped, b.path)
			rest = []byte{}
			continue
		}
		header := string(rest[:nl])
		rest = rest[nl+1:]
		fields := strings.Split(header, " ")
		if len(fields) < 3 {
			out.Skipped = append(out.Skipped, b.path)
			rest = []byte{}
			continue
		}
		size, parseErr := strconv.Atoi(fields[2])
		if parseErr != nil || size < 0 || len(rest) < size {
			out.Skipped = append(out.Skipped, b.path)
			rest = []byte{}
			continue
		}
		data := make([]byte, size)
		copy(data, rest[:size])
		out.Files = append(out.Files, FileEntry{Path: b.path, Data: data})
		if len(rest) >= size+1 {
			rest = rest[size+1:]
		} else {
			rest = []byte{}
		}
	}
	return out, nil
}

// FileAt reads the bytes of rel in commit, returning (nil, false, nil) when no
// blob exists at rel. Returns ErrTooLarge past max bytes, or CommandError when
// the commit's tree lists rel but its blob object cannot be read.
func (r *Repo) FileAt(commit, rel string, max uint64) ([]byte, bool, error) {
	if err := CheckOID(commit); err != nil {
		return nil, false, err
	}
	if err := checkRel(rel); err != nil {
		return nil, false, err
	}
	if r.objects != nil && !strings.ContainsAny(rel, "\n\r") && strings.TrimSpace(rel) == rel {
		return r.fileAtSession(commit, rel, max)
	}
	listed, err := r.git([]string{"ls-tree", "-z", "--full-tree", commit, "--", rel}, localTimeout)
	if err != nil {
		return nil, false, err
	}
	var oid string
	for _, entry := range nulSplit(listed.stdout) {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok || path != rel {
			continue
		}
		parts := strings.Split(meta, " ")
		if len(parts) >= 3 && parts[1] == "blob" {
			oid = parts[2]
			break
		}
	}
	if oid == "" {
		return nil, false, nil
	}
	sizeOut, err := r.git([]string{"cat-file", "-s", oid}, localTimeout)
	if err != nil {
		return nil, false, err
	}
	size, parseErr := strconv.ParseUint(trimmed(sizeOut.stdout), 10, 64)
	if parseErr != nil {
		size = ^uint64(0)
	}
	if size > max {
		return nil, false, &TooLargeError{Path: rel, Size: size}
	}
	blobOut, err := r.git([]string{"cat-file", "blob", oid}, localTimeout)
	if err != nil {
		return nil, false, err
	}
	return blobOut.stdout, true, nil
}

func (r *Repo) fileAtSession(commit, rel string, max uint64) ([]byte, bool, error) {
	unreadable := func(why string) error {
		return &CommandError{
			Args:   []string{"cat-file", commit + ":" + rel},
			Stderr: why,
		}
	}
	obj, _, err := r.object(commit+":"+rel, max)
	if err != nil {
		var tooLarge *TooLargeError
		if errors.As(err, &tooLarge) {
			return nil, false, &TooLargeError{Path: rel, Size: tooLarge.Size}
		}
		return nil, false, err
	}
	switch v := obj.(type) {
	case FoundObject:
		if v.Kind == "blob" && v.HasData {
			return v.Data, true, nil
		}
		return nil, false, nil
	case MissingObject:
	}

	dirSpec := commit + "^{tree}"
	name := rel
	if idx := strings.LastIndexByte(rel, '/'); idx >= 0 {
		dirSpec = commit + ":" + rel[:idx]
		name = rel[idx+1:]
	}
	dirObj, _, err := r.object(dirSpec, ^uint64(0))
	if err != nil {
		return nil, false, err
	}
	switch v := dirObj.(type) {
	case FoundObject:
		if v.Kind == "tree" && v.HasData {
			if rawTreeHasName(v.Data, len(v.OID)/2, []byte(name)) {
				return nil, false, unreadable("listed in its tree, but its blob can't be read")
			}
		}
		return nil, false, nil
	case MissingObject:
		if r.HasCommit(commit) {
			return nil, false, nil
		}
		return nil, false, unreadable("no such commit here")
	}
	return nil, false, nil
}

// AppliedTree returns the tree OID of the commit last checked out by mxtp
// (refs/mixtape/applied^{tree}), or ("", false, nil) if none is recorded.
func (r *Repo) AppliedTree() (string, bool, error) {
	commit, ok, err := r.applied()
	if err != nil || !ok {
		return "", false, err
	}
	tree, err := r.TreeOf(commit)
	if err != nil {
		return "", false, err
	}
	return tree, true, nil
}

// ListTree recursively lists every entry in treeOID as (Mode, OID, Path).
func (r *Repo) ListTree(treeOID string) ([]TreeEntry, error) {
	entries, err := r.listing(treeOID)
	if err != nil {
		return nil, err
	}
	cp := make([]TreeEntry, len(entries))
	copy(cp, entries)
	return cp, nil
}

func (r *Repo) listing(treeOID string) ([]TreeEntry, error) {
	if err := CheckOID(treeOID); err != nil {
		return nil, err
	}
	if r.objects != nil {
		r.objects.treesMu.Lock()
		hit, ok := r.objects.trees[treeOID]
		r.objects.treesMu.Unlock()
		if ok {
			return hit, nil
		}
	}

	var entries []TreeEntry
	var err error
	if r.objects != nil {
		err = r.listTreeThroughSession(treeOID, "", 0, &entries)
	} else {
		entries, err = r.listTreeUncached(treeOID)
	}
	if err != nil {
		return nil, err
	}

	if r.objects != nil {
		r.objects.treesMu.Lock()
		r.objects.trees[treeOID] = entries
		r.objects.treesMu.Unlock()
	}
	return entries, nil
}

// DiffTree computes the sorted entry-by-entry difference between oldTree and
// newTree with modes and object IDs for each side.
func (r *Repo) DiffTree(oldTree, newTree string) ([]TreeChange, error) {
	oldList, err := r.listing(oldTree)
	if err != nil {
		return nil, err
	}
	newList, err := r.listing(newTree)
	if err != nil {
		return nil, err
	}

	oldMap := make(map[string]TreeEntryRef, len(oldList))
	for _, e := range oldList {
		oldMap[e.Path] = TreeEntryRef{Mode: e.Mode, OID: e.OID}
	}
	newMap := make(map[string]TreeEntryRef, len(newList))
	for _, e := range newList {
		newMap[e.Path] = TreeEntryRef{Mode: e.Mode, OID: e.OID}
	}

	var out []TreeChange
	for path, before := range oldMap {
		after, exists := newMap[path]
		if !exists {
			b := before
			out = append(out, TreeChange{Change: ChangeDeleted, Path: path, Old: &b})
		} else if after != before {
			b, a := before, after
			out = append(out, TreeChange{Change: ChangeModified, Path: path, Old: &b, New: &a})
		}
	}
	for path, after := range newMap {
		if _, exists := oldMap[path]; !exists {
			a := after
			out = append(out, TreeChange{Change: ChangeAdded, Path: path, New: &a})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (r *Repo) listTreeThroughSession(treeOID, prefix string, depth int, out *[]TreeEntry) error {
	const (
		maxDepth      = 256
		maxTreeObject = 64 << 20
	)
	if depth > maxDepth {
		return &UnsafeTreeError{Reason: "tree nested too deeply"}
	}
	obj, _, err := r.object(treeOID, maxTreeObject)
	if err != nil {
		return err
	}
	found, ok := obj.(FoundObject)
	if !ok || found.Kind != "tree" || !found.HasData {
		return &CommandError{
			Args:   []string{"ls-tree", treeOID},
			Stderr: "not a tree here",
		}
	}

	idLen := len(treeOID) / 2
	rest := found.Data
	for len(rest) > 0 {
		space := bytes.IndexByte(rest, ' ')
		nul := bytes.IndexByte(rest, 0)
		if space < 0 || nul < space || len(rest) < nul+1+idLen {
			return &UnsafeTreeError{Reason: "malformed tree object"}
		}
		modeVal, parseErr := strconv.ParseUint(string(rest[:space]), 8, 32)
		if parseErr != nil {
			return &UnsafeTreeError{Reason: "malformed tree object"}
		}
		nameBytes := rest[space+1 : nul]
		if !utf8.Valid(nameBytes) {
			return &UnsafeTreeError{Reason: "non-UTF-8 path in tree"}
		}
		name := string(nameBytes)
		oid := hex.EncodeToString(rest[nul+1 : nul+1+idLen])
		rest = rest[nul+1+idLen:]

		path := name
		if prefix != "" {
			path = prefix + "/" + name
		}
		switch modeVal & 0o170000 {
		case 0o040000:
			if subErr := r.listTreeThroughSession(oid, path, depth+1, out); subErr != nil {
				return subErr
			}
		case 0o100000:
			mode := "100644"
			if modeVal&0o111 != 0 {
				mode = "100755"
			}
			*out = append(*out, TreeEntry{Mode: mode, OID: oid, Path: path})
		case 0o120000:
			*out = append(*out, TreeEntry{Mode: "120000", OID: oid, Path: path})
		default:
			*out = append(*out, TreeEntry{Mode: "160000", OID: oid, Path: path})
		}
	}
	return nil
}

func (r *Repo) listTreeUncached(treeOID string) ([]TreeEntry, error) {
	out, err := r.git([]string{"ls-tree", "-r", "-z", treeOID}, localTimeout)
	if err != nil {
		return nil, err
	}
	var entries []TreeEntry
	for _, raw := range bytes.Split(out.stdout, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		tab := bytes.IndexByte(raw, '\t')
		if tab < 0 {
			return nil, &UnsafeTreeError{Reason: "malformed ls-tree entry"}
		}
		metaBytes := raw[:tab]
		pathBytes := raw[tab+1:]
		if !utf8.Valid(metaBytes) {
			return nil, &UnsafeTreeError{Reason: "non-UTF-8 ls-tree metadata"}
		}
		if !utf8.Valid(pathBytes) {
			return nil, &UnsafeTreeError{Reason: "non-UTF-8 path in tree"}
		}
		parts := strings.Fields(string(metaBytes))
		if len(parts) != 3 {
			return nil, &UnsafeTreeError{Reason: "malformed ls-tree metadata"}
		}
		mode, oid := parts[0], parts[2]
		if oidErr := CheckOID(oid); oidErr != nil {
			return nil, oidErr
		}
		entries = append(entries, TreeEntry{Mode: mode, OID: oid, Path: string(pathBytes)})
	}
	return entries, nil
}

// CommitSubject returns the first non-empty line (subject) of commit's message,
// or ("", false, nil) when the commit does not exist or has no message.
func (r *Repo) CommitSubject(commit string) (string, bool, error) {
	const maxCommitBytes uint64 = 64 * 1024
	if err := CheckOID(commit); err != nil {
		return "", false, err
	}
	if obj, hasSess, err := r.object(commit, maxCommitBytes); hasSess {
		if err != nil {
			if errors.Is(err, ErrTooLarge) {
				return "", false, nil
			}
			return "", false, err
		}
		found, ok := obj.(FoundObject)
		if !ok || found.Kind != "commit" || !found.HasData {
			return "", false, nil
		}
		subj, hasSubj := parseCommitSubject(found.Data)
		return subj, hasSubj, nil
	}
	out, err := r.git([]string{"log", "-1", "--format=%s", commit}, localTimeout)
	if err != nil {
		if errors.Is(err, ErrCommand) {
			return "", false, nil
		}
		return "", false, err
	}
	subj := trimmed(out.stdout)
	if subj == "" {
		return "", false, nil
	}
	return subj, true, nil
}

// ReadBlob reads blob oid up to maxBytes.
func (r *Repo) ReadBlob(oid string, maxBytes uint64) ([]byte, error) {
	if err := CheckOID(oid); err != nil {
		return nil, err
	}
	if obj, hasSess, err := r.object(oid, maxBytes); hasSess {
		if err != nil {
			var tooLarge *TooLargeError
			if errors.As(err, &tooLarge) {
				return nil, &TooLargeError{Path: oid, Size: tooLarge.Size}
			}
			return nil, err
		}
		found, ok := obj.(FoundObject)
		if ok && found.Kind == "blob" && found.HasData {
			return found.Data, nil
		}
		return nil, &CommandError{
			Args:   []string{"cat-file", "blob", oid},
			Stderr: "not a blob here",
		}
	}
	sizeOut, err := r.git([]string{"cat-file", "-s", oid}, localTimeout)
	if err != nil {
		return nil, err
	}
	size, parseErr := strconv.ParseUint(trimmed(sizeOut.stdout), 10, 64)
	if parseErr != nil {
		return nil, &UnsafeTreeError{Reason: "unreadable blob size"}
	}
	if size > maxBytes {
		return nil, &TooLargeError{Path: oid, Size: size}
	}
	out, err := r.git([]string{"cat-file", "blob", oid}, localTimeout)
	if err != nil {
		return nil, err
	}
	if uint64(len(out.stdout)) > maxBytes {
		return nil, &TooLargeError{Path: oid, Size: uint64(len(out.stdout))}
	}
	return out.stdout, nil
}

// TreeEntries returns every entry under rel in commit as (Mode, Path).
func (r *Repo) TreeEntries(commit, rel string) ([]ModePath, error) {
	if err := CheckOID(commit); err != nil {
		return nil, err
	}
	if err := checkRel(rel); err != nil {
		return nil, err
	}
	out, err := r.git([]string{"ls-tree", "-r", "-z", "--full-tree", commit, "--", rel}, localTimeout)
	if err != nil {
		return nil, err
	}
	var entries []ModePath
	for _, entry := range nulSplit(out.stdout) {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok {
			continue
		}
		mode, _, _ := strings.Cut(meta, " ")
		if mode != "" {
			entries = append(entries, ModePath{Mode: mode, Path: path})
		}
	}
	return entries, nil
}

// ModeAt returns the tree mode of rel in commit (e.g., "100755"), or
// ("", false, nil) when absent.
func (r *Repo) ModeAt(commit, rel string) (string, bool, error) {
	if err := CheckOID(commit); err != nil {
		return "", false, err
	}
	if err := checkRel(rel); err != nil {
		return "", false, err
	}
	out, err := r.git([]string{"ls-tree", "-z", "--full-tree", commit, "--", rel}, localTimeout)
	if err != nil {
		return "", false, err
	}
	for _, entry := range nulSplit(out.stdout) {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok || path != rel {
			continue
		}
		mode, _, _ := strings.Cut(meta, " ")
		return mode, true, nil
	}
	return "", false, nil
}

// Diff returns a unified diff of rel from base to head without color, external
// diff drivers, or textconv filters.
func (r *Repo) Diff(base, head, rel string) (string, error) {
	if err := CheckOID(base); err != nil {
		return "", err
	}
	if err := CheckOID(head); err != nil {
		return "", err
	}
	if err := checkRel(rel); err != nil {
		return "", err
	}
	out, err := r.git([]string{
		"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames",
		base, head, "--", rel,
	}, localTimeout)
	if err != nil {
		return "", err
	}
	return string(out.stdout), nil
}

// CommitsBetween returns the commits head has that base lacks, newest first,
// reporting whether each commit carries the hub Mixtape-Change trailer.
func (r *Repo) CommitsBetween(base, head string) ([]CommitInfo, error) {
	rl, err := r.getRangeLog(base, head)
	if err != nil {
		return nil, err
	}
	res := make([]CommitInfo, 0, len(rl.commits))
	for _, c := range rl.commits {
		byHub := false
		for _, v := range c.trailers {
			if v == "hub" {
				byHub = true
				break
			}
		}
		res = append(res, CommitInfo{
			ID:      c.id,
			Subject: c.subject,
			ByHub:   byHub,
		})
	}
	return res, nil
}

func (r *Repo) getRangeLog(base, head string) (*rangeLog, error) {
	if err := CheckOID(base); err != nil {
		return nil, err
	}
	if err := CheckOID(head); err != nil {
		return nil, err
	}
	key := logKey{base: base, head: head}
	if r.objects != nil {
		r.objects.logsMu.Lock()
		hit, ok := r.objects.logs[key]
		r.objects.logsMu.Unlock()
		if ok {
			return hit, nil
		}
	}

	format := fmt.Sprintf("--format=%%H%%x1f%%(trailers:key=%s,valueonly,unfold,separator=%%x1e)%%x1f%%s", MixtapeTrailerKey)
	out, err := r.git([]string{
		"log", "-z", "--no-color", "--no-show-signature",
		format, base + ".." + head,
	}, localTimeout)
	if err != nil {
		return nil, err
	}

	rl := &rangeLog{}
	for _, rec := range bytes.Split(out.stdout, []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		parts := strings.Split(string(rec), "\x1f")
		if len(parts) != 3 {
			rl.commits = append(rl.commits, rangeCommit{})
			continue
		}
		id, trailer, subject := parts[0], parts[1], parts[2]
		var values []string
		if !strings.ContainsRune(trailer, '\t') {
			for _, raw := range strings.Split(trailer, "\x1e") {
				v := strings.TrimSpace(raw)
				if v != "" {
					values = append(values, v)
				}
			}
		}
		rl.commits = append(rl.commits, rangeCommit{
			id:       id,
			trailers: values,
			subject:  subject,
		})
	}

	if r.objects != nil {
		r.objects.logsMu.Lock()
		r.objects.logs[key] = rl
		r.objects.logsMu.Unlock()
	}
	return rl, nil
}

// PathsInCommit returns the file paths changed by commit relative to its first parent.
func (r *Repo) PathsInCommit(commit string) ([]string, error) {
	if err := CheckOID(commit); err != nil {
		return nil, err
	}
	out, err := r.git([]string{
		"diff", "--name-only", "-z", "--no-renames", "--no-ext-diff",
		commit + "^1", commit,
	}, localTimeout)
	if err != nil {
		return nil, err
	}
	return nulSplit(out.stdout), nil
}

func (r *Repo) statusOf(rel string) ([]byte, error) {
	out, err := r.git([]string{
		"status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=no", "--", rel,
	}, localTimeout)
	if err != nil {
		return nil, err
	}
	return out.stdout, nil
}

func (r *Repo) headExists() (bool, error) {
	out, err := r.run([]string{"rev-parse", "--verify", "--quiet", "HEAD"}, localTimeout)
	if err != nil {
		return false, err
	}
	return out.success, nil
}

func (r *Repo) matchesHead(rel string) (bool, error) {
	args := []string{"diff", "--quiet", "--no-ext-diff", "--no-textconv", "HEAD", "--", rel}
	out, err := r.run(args, localTimeout)
	if err != nil {
		return false, err
	}
	switch out.exitCode {
	case 0:
		return true, nil
	case 1:
		return false, nil
	default:
		return false, commandError(args, out)
	}
}

func (r *Repo) config(key string) (string, bool, error) {
	args := []string{"config", "--get", key}
	out, err := r.run(args, localTimeout)
	if err != nil {
		return "", false, err
	}
	switch out.exitCode {
	case 0:
		return trimmed(out.stdout), true, nil
	case 1:
		return "", false, nil
	default:
		return "", false, commandError(args, out)
	}
}

func (r *Repo) applied() (string, bool, error) {
	out, err := r.run([]string{"rev-parse", "--verify", "--quiet", AppliedRef + "^{commit}"}, localTimeout)
	if err != nil {
		return "", false, err
	}
	if !out.success {
		return "", false, nil
	}
	return trimmed(out.stdout), true, nil
}

func rawTreeHasName(tree []byte, idLen int, want []byte) bool {
	rest := tree
	for len(rest) > 0 {
		space := bytes.IndexByte(rest, ' ')
		nul := bytes.IndexByte(rest, 0)
		if space < 0 || nul < space || len(rest) < nul+1+idLen {
			return false
		}
		if bytes.Equal(rest[space+1:nul], want) {
			return true
		}
		rest = rest[nul+1+idLen:]
	}
	return false
}

func parseCommitSubject(data []byte) (string, bool) {
	if !utf8.Valid(data) {
		return "", false
	}
	_, body, ok := strings.Cut(string(data), "\n\n")
	if !ok {
		return "", false
	}
	for _, line := range strings.Split(body, "\n") {
		if l := strings.TrimSpace(line); l != "" {
			return l, true
		}
	}
	return "", false
}
