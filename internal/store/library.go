//go:build unix

package store

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Folder and placements bounds matching crates/mixtape-fs/src/library.rs.
const (
	MaxTreeFiles       = 1000
	MaxTreeEntries     = 5000
	MaxTreeBytes       = 20 * 1024 * 1024
	MaxTreeDepth       = 16
	MaxPlacementsBytes = 1024 * 1024
	MaxDefinitionBytes = 256 * 1024
)

// LibraryErrorKind categorizes folder and placements failures.
type LibraryErrorKind uint8

const (
	// LibraryErrExists indicates the destination already exists.
	LibraryErrExists LibraryErrorKind = iota + 1
	// LibraryErrMissing indicates the target does not exist.
	LibraryErrMissing
	// LibraryErrSymlink indicates a symlink was encountered along a repo path.
	LibraryErrSymlink
	// LibraryErrTooBig indicates a folder exceeded file/entry/byte/depth limits.
	LibraryErrTooBig
	// LibraryErrBadPath indicates an invalid, absolute, escaping, or .git path.
	LibraryErrBadPath
	// LibraryErrChanged indicates placements.toml changed since it was read.
	LibraryErrChanged
	// LibraryErrInvalid indicates placements.toml failed validation.
	LibraryErrInvalid
	// LibraryErrIO indicates an underlying filesystem error.
	LibraryErrIO
)

// LibraryError reports a folder or placements error.
type LibraryError struct {
	Kind    LibraryErrorKind
	Detail  string
	Wrapped error
}

func (e *LibraryError) Error() string {
	switch e.Kind {
	case LibraryErrExists:
		return fmt.Sprintf("%s already exists", e.Detail)
	case LibraryErrMissing:
		return fmt.Sprintf("%s doesn't exist", e.Detail)
	case LibraryErrSymlink:
		return fmt.Sprintf("%s is a link; Mixtape only changes real folders", e.Detail)
	case LibraryErrTooBig:
		return fmt.Sprintf("the folder is too big to copy (over %d files, %d entries or 20 MB, or nested too deep)", MaxTreeFiles, MaxTreeEntries)
	case LibraryErrBadPath:
		return fmt.Sprintf("path %s must be relative, stay inside the repo and not touch .git", e.Detail)
	case LibraryErrChanged:
		return fmt.Sprintf("%s changed since it was read; reload and try again", catalog.PlacementsFile)
	case LibraryErrInvalid:
		return fmt.Sprintf("%s is invalid: %s", catalog.PlacementsFile, e.Detail)
	case LibraryErrIO:
		return e.Detail
	}
	return e.Detail
}

// Unwrap returns any wrapped underlying error.
func (e *LibraryError) Unwrap() error {
	return e.Wrapped
}

func checkRepoRel(rel string) ([]string, error) {
	if rel == "" || strings.ContainsRune(rel, 0) || strings.HasPrefix(rel, "/") || strings.ContainsRune(rel, '\\') {
		return nil, &LibraryError{Kind: LibraryErrBadPath, Detail: rel}
	}
	rawParts := strings.Split(rel, "/")
	parts := make([]string, 0, len(rawParts))
	for _, seg := range rawParts {
		if seg == "" || seg == "." || seg == ".." || seg == ".git" {
			return nil, &LibraryError{Kind: LibraryErrBadPath, Detail: rel}
		}
		parts = append(parts, seg)
	}
	if len(parts) == 0 {
		return nil, &LibraryError{Kind: LibraryErrBadPath, Detail: rel}
	}
	return parts, nil
}

func openRepoRoot(root string) (*safefs.Root, error) {
	r, err := safefs.OpenRoot(root)
	if err != nil {
		return nil, &LibraryError{Kind: LibraryErrIO, Detail: err.Error(), Wrapped: err}
	}
	return r, nil
}

func refuseLinksInRoot(root *safefs.Root, parts []string) error {
	for i := range parts {
		prefix := strings.Join(parts[:i+1], "/")
		info, err := root.Lstat(prefix)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return &LibraryError{Kind: LibraryErrIO, Detail: err.Error(), Wrapped: err}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return &LibraryError{Kind: LibraryErrSymlink, Detail: prefix}
		}
	}
	return nil
}

// IsRealDir reports whether dir is a real directory (not a symlink).
func IsRealDir(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}

// HasSkillMD reports whether folder contains a regular (non-symlink) SKILL.md file.
func HasSkillMD(folder string) bool {
	info, err := os.Lstat(filepath.Join(folder, "SKILL.md"))
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular()
}

func resolvesInside(link, within string) bool {
	target, err1 := filepath.EvalSymlinks(link)
	root, err2 := filepath.EvalSymlinks(within)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, "../")
}

// InstallableFile checks that file is a regular file or a symlink resolving to a
// regular file inside within.
func InstallableFile(file, within string) error {
	info, err := os.Lstat(file)
	if err != nil {
		return errors.New("missing")
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if resolvesInside(file, within) {
			if targetInfo, statErr := os.Stat(file); statErr == nil && targetInfo.Mode().IsRegular() {
				return nil
			}
		}
		return errors.New("external symlink")
	}
	if info.Mode().IsRegular() {
		return nil
	}
	return errors.New("not a regular file")
}

// InstallableText checks InstallableFile, enforces MaxDefinitionBytes, and returns UTF-8 text.
func InstallableText(file, within string) (string, error) {
	if err := InstallableFile(file, within); err != nil {
		return "", err
	}
	info, err := os.Stat(file)
	if err != nil {
		return "", err
	}
	if info.Size() > MaxDefinitionBytes {
		return "", errors.New("it is larger than 256 KiB")
	}
	//nolint:gosec // G304: file validated by InstallableFile within allowed root.
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) {
		return "", errors.New("it isn't text (UTF-8)")
	}
	return string(data), nil
}

func linkAllowedInFolder(link, folder, repo string) bool {
	if resolvesInside(link, folder) {
		return true
	}
	if repo == "" {
		return false
	}
	target, err1 := filepath.EvalSymlinks(link)
	root, err2 := filepath.EvalSymlinks(repo)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return false
	}
	for seg := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	info, err := os.Stat(target)
	if err != nil || info == nil {
		return false
	}
	return info.Mode().IsRegular() && info.Size() <= MaxTreeBytes
}

// InstallableFolder validates that folder is a real directory with required file
// (regular or allowed intra-repo symlink), no auto-starting files, and no
// disallowed symlinks anywhere inside. Pass repo == "" to restrict links to folder only.
func InstallableFolder(folder, required, repo string) error {
	if !IsRealDir(folder) {
		return errors.New("external symlink")
	}
	reqPath := filepath.Join(folder, required)
	info, err := os.Lstat(reqPath)
	if err != nil {
		return fmt.Errorf("%s (missing)", required)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		targetInfo, statErr := os.Stat(reqPath)
		if !linkAllowedInFolder(reqPath, folder, repo) || statErr != nil || !targetInfo.Mode().IsRegular() {
			return fmt.Errorf("%s (external symlink)", required)
		}
	} else if !info.Mode().IsRegular() {
		return fmt.Errorf("%s (not a regular file)", required)
	}
	if found, ok := StartingFile(folder); ok {
		return fmt.Errorf("it holds %s, which an agent would start by itself, so machines don't install it", found)
	}
	links, err := LinksIn(folder)
	if err != nil {
		return err
	}
	for _, rel := range links {
		if !linkAllowedInFolder(filepath.Join(folder, rel), folder, repo) {
			return fmt.Errorf("%s (external symlink)", rel)
		}
	}
	return nil
}

// StartingFile returns the first file in folder that an agent would auto-start
// (plugin manifests, hooks.json, etc.).
func StartingFile(folder string) (string, bool) {
	listNames := func(d string) []string {
		entries, err := os.ReadDir(d)
		if err != nil {
			return nil
		}
		out := make([]string, 0, len(entries))
		for _, e := range entries {
			out = append(out, e.Name())
		}
		slices.Sort(out)
		return out
	}
	for _, top := range listNames(folder) {
		if harness.StartsByItself([]string{top}) {
			return top, true
		}
		if strings.EqualFold(top, "hooks") {
			for _, inner := range listNames(filepath.Join(folder, top)) {
				if harness.StartsByItself([]string{top, inner}) {
					return top + "/" + inner, true
				}
			}
		}
	}
	return "", false
}

// LinksIn returns every symlink under folder (relative slash paths, sorted),
// without following symlinks, bounded by MaxTreeEntries.
func LinksIn(folder string) ([]string, error) {
	var out []string
	stack := []string{""}
	seen := 0
	for len(stack) > 0 {
		rel := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		dirPath := folder
		if rel != "" {
			dirPath = filepath.Join(folder, filepath.FromSlash(rel))
		}
		entries, err := os.ReadDir(dirPath)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			seen++
			if seen > MaxTreeEntries {
				return nil, errors.New("it holds too many files")
			}
			name := e.Name()
			childRel := name
			if rel != "" {
				childRel = rel + "/" + name
			}
			typ := e.Type()
			if typ&os.ModeSymlink != 0 {
				out = append(out, childRel)
			} else if typ.IsDir() && name != ".git" {
				stack = append(stack, childRel)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// TreeFile is one regular file inside a folder tree.
type TreeFile struct {
	Rel        string
	Bytes      []byte
	Executable bool
}

// Tree holds the regular files read from a folder plus any skipped non-regular
// entries (symlinks, .git directories, sockets, devices).
type Tree struct {
	Files   []TreeFile
	Skipped []string
}

// Digest computes the SHA-256 fingerprint of the tree's regular files (names,
// execute bits, and bytes), matching crates/mixtape-fs/src/library.rs::Tree::digest.
func (t Tree) Digest() string {
	files := slices.Clone(t.Files)
	slices.SortFunc(files, func(a, b TreeFile) int {
		return strings.Compare(a.Rel, b.Rel)
	})
	h := sha256.New()
	var lenBuf [8]byte
	for _, f := range files {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(f.Rel)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(f.Rel))
		if f.Executable {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(f.Bytes)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write(f.Bytes)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ExactDigest returns Digest only when Skipped is empty (no links, .git, or special files).
func (t Tree) ExactDigest() (string, bool) {
	if len(t.Skipped) > 0 {
		return "", false
	}
	return t.Digest(), true
}

// ReadTree reads a whole folder (folder itself may be a symlink; nothing inside is followed)
// within MaxTreeFiles, MaxTreeEntries, MaxTreeBytes, and MaxTreeDepth.
func ReadTree(folder string) (Tree, error) {
	root, err := safefs.OpenRoot(folder)
	if err != nil {
		return Tree{}, &LibraryError{Kind: LibraryErrMissing, Detail: folder, Wrapped: err}
	}
	defer closeQuiet(root)

	w := &treeWalker{}
	if err := w.walk(root, "", 0); err != nil {
		return Tree{}, err
	}
	return w.tree, nil
}

type treeWalker struct {
	tree    Tree
	bytes   int64
	entries int
}

func (w *treeWalker) walk(dir *safefs.Root, prefix string, depth int) error {
	if depth > MaxTreeDepth {
		return &LibraryError{Kind: LibraryErrTooBig}
	}
	f, err := dir.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		return &LibraryError{Kind: LibraryErrIO, Detail: err.Error(), Wrapped: err}
	}
	entries, err := f.ReadDir(-1)
	closeQuiet(f)
	if err != nil {
		return &LibraryError{Kind: LibraryErrIO, Detail: err.Error(), Wrapped: err}
	}
	w.entries += len(entries)
	if w.entries > MaxTreeEntries {
		return &LibraryError{Kind: LibraryErrTooBig}
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})
	for _, entry := range entries {
		name := entry.Name()
		rel := name
		if prefix != "" {
			rel = prefix + "/" + name
		}
		info, lstatErr := dir.Lstat(name)
		if lstatErr != nil {
			return &LibraryError{Kind: LibraryErrIO, Detail: lstatErr.Error(), Wrapped: lstatErr}
		}
		mode := info.Mode()
		switch {
		case mode&os.ModeSymlink != 0:
			w.tree.Skipped = append(w.tree.Skipped, rel)
		case info.IsDir() && name != ".git":
			sub, openErr := dir.OpenRoot(name)
			if openErr != nil {
				return &LibraryError{Kind: LibraryErrIO, Detail: openErr.Error(), Wrapped: openErr}
			}
			walkErr := w.walk(sub, rel, depth+1)
			closeQuiet(sub)
			if walkErr != nil {
				return walkErr
			}
		case mode.IsRegular():
			if len(w.tree.Files) >= MaxTreeFiles {
				return &LibraryError{Kind: LibraryErrTooBig}
			}
			rem := int64(MaxTreeBytes) - w.bytes
			if rem < 0 {
				return &LibraryError{Kind: LibraryErrTooBig}
			}
			data, readErr := dir.ReadFileCapped(name, rem)
			if readErr != nil {
				if errors.Is(readErr, safefs.ErrTooLarge) {
					return &LibraryError{Kind: LibraryErrTooBig}
				}
				return &LibraryError{Kind: LibraryErrIO, Detail: readErr.Error(), Wrapped: readErr}
			}
			w.bytes += int64(len(data))
			if w.bytes > MaxTreeBytes {
				return &LibraryError{Kind: LibraryErrTooBig}
			}
			w.tree.Files = append(w.tree.Files, TreeFile{
				Rel:        rel,
				Bytes:      data,
				Executable: mode.Perm()&0o111 != 0,
			})
		default:
			w.tree.Skipped = append(w.tree.Skipped, rel)
		}
	}
	return nil
}

// WriteTree writes tree into a brand-new folder rel inside root via a staging
// temp folder and atomic rename, keeping execute bits.
func WriteTree(root, rel string, tree Tree) error {
	parts, err := checkRepoRel(rel)
	if err != nil {
		return err
	}
	cleanRel := strings.Join(parts, "/")
	dir, err := openRepoRoot(root)
	if err != nil {
		return err
	}
	defer closeQuiet(dir)

	if linkErr := refuseLinksInRoot(dir, parts); linkErr != nil {
		return linkErr
	}
	if _, lstatErr := dir.Lstat(cleanRel); lstatErr == nil {
		return &LibraryError{Kind: LibraryErrExists, Detail: rel}
	}
	parent := path.Dir(cleanRel)
	name := path.Base(cleanRel)
	if parent != "." {
		if mkErr := dir.MkdirAll(parent, 0o755); mkErr != nil {
			return &LibraryError{Kind: LibraryErrIO, Detail: mkErr.Error(), Wrapped: mkErr}
		}
	}
	tmpName := "." + name + ".mixtape-tmp"
	tmpRel := tmpName
	if parent != "." {
		tmpRel = parent + "/" + tmpName
	}
	if err := removeStaleInRoot(dir, tmpRel); err != nil {
		return err
	}
	if mkErr := dir.Mkdir(tmpRel, 0o755); mkErr != nil {
		return &LibraryError{Kind: LibraryErrIO, Detail: mkErr.Error(), Wrapped: mkErr}
	}
	cleanup := true
	defer func() {
		if cleanup {
			if rmErr := dir.RemoveAll(tmpRel); rmErr != nil {
				_ = rmErr
			}
		}
	}()
	for _, f := range tree.Files {
		fParts, pErr := checkRepoRel(f.Rel)
		if pErr != nil {
			return pErr
		}
		targetRel := tmpRel + "/" + strings.Join(fParts, "/")
		if p := path.Dir(targetRel); p != "." {
			if mkErr := dir.MkdirAll(p, 0o755); mkErr != nil {
				return &LibraryError{Kind: LibraryErrIO, Detail: mkErr.Error(), Wrapped: mkErr}
			}
		}
		mode := fs.FileMode(0o644)
		if f.Executable {
			mode = 0o755
		}
		out, openErr := dir.OpenFile(targetRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if openErr != nil {
			return &LibraryError{Kind: LibraryErrIO, Detail: openErr.Error(), Wrapped: openErr}
		}
		_, writeErr := out.Write(f.Bytes)
		var chmodErr error
		if writeErr == nil && f.Executable {
			chmodErr = out.Chmod(0o755)
		}
		closeErr := out.Close()
		if writeErr != nil {
			return &LibraryError{Kind: LibraryErrIO, Detail: writeErr.Error(), Wrapped: writeErr}
		}
		if chmodErr != nil {
			return &LibraryError{Kind: LibraryErrIO, Detail: chmodErr.Error(), Wrapped: chmodErr}
		}
		if closeErr != nil {
			return &LibraryError{Kind: LibraryErrIO, Detail: closeErr.Error(), Wrapped: closeErr}
		}
	}
	if renErr := dir.Rename(tmpRel, cleanRel); renErr != nil {
		return &LibraryError{Kind: LibraryErrIO, Detail: renErr.Error(), Wrapped: renErr}
	}
	cleanup = false
	return nil
}

func removeStaleInRoot(dir *safefs.Root, tmpRel string) error {
	info, err := dir.Lstat(tmpRel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return &LibraryError{Kind: LibraryErrIO, Detail: err.Error(), Wrapped: err}
	}
	if info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
		if rmErr := dir.RemoveAll(tmpRel); rmErr != nil {
			return &LibraryError{Kind: LibraryErrIO, Detail: rmErr.Error(), Wrapped: rmErr}
		}
		return nil
	}
	if rmErr := dir.Remove(tmpRel); rmErr != nil {
		return &LibraryError{Kind: LibraryErrIO, Detail: rmErr.Error(), Wrapped: rmErr}
	}
	return nil
}

// SavedKind identifies what a path inside a repo held prior to a transactional change.
type SavedKind uint8

const (
	// SavedMissing means the path did not exist before the change.
	SavedMissing SavedKind = iota + 1
	// SavedFile means the path was a regular file before the change.
	SavedFile
	// SavedFolder means the path was a directory before the change.
	SavedFolder
)

// Saved snapshots a repo-relative path before a transactional change so rollback
// never depends on git (whose index may be locked).
type Saved struct {
	Kind       SavedKind
	Bytes      []byte
	Executable bool
	Folder     Tree
}

// SavePath snapshots rel inside root within ReadTree limits, refusing symlinks.
func SavePath(root, rel string) (Saved, error) {
	parts, err := checkRepoRel(rel)
	if err != nil {
		return Saved{}, err
	}
	cleanRel := strings.Join(parts, "/")
	dir, err := openRepoRoot(root)
	if err != nil {
		return Saved{}, err
	}
	defer closeQuiet(dir)

	if linkErr := refuseLinksInRoot(dir, parts); linkErr != nil {
		return Saved{}, linkErr
	}
	info, err := dir.Lstat(cleanRel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Saved{Kind: SavedMissing}, nil
		}
		return Saved{}, &LibraryError{Kind: LibraryErrIO, Detail: err.Error(), Wrapped: err}
	}
	if info.IsDir() {
		tree, treeErr := ReadTree(filepath.Join(root, filepath.FromSlash(cleanRel)))
		if treeErr != nil {
			return Saved{}, treeErr
		}
		return Saved{Kind: SavedFolder, Folder: tree}, nil
	}
	if !info.Mode().IsRegular() {
		return Saved{}, &LibraryError{Kind: LibraryErrIO, Detail: fmt.Sprintf("%s is not a regular file", rel)}
	}
	data, readErr := dir.ReadFileCapped(cleanRel, MaxTreeBytes)
	if readErr != nil {
		if errors.Is(readErr, safefs.ErrTooLarge) {
			return Saved{}, &LibraryError{Kind: LibraryErrTooBig}
		}
		return Saved{}, &LibraryError{Kind: LibraryErrIO, Detail: readErr.Error(), Wrapped: readErr}
	}
	return Saved{
		Kind:       SavedFile,
		Bytes:      data,
		Executable: info.Mode().Perm()&0o111 != 0,
	}, nil
}

// PutBack restores rel inside root to exactly what SavePath recorded.
func PutBack(root, rel string, saved Saved) error {
	parts, err := checkRepoRel(rel)
	if err != nil {
		return err
	}
	cleanRel := strings.Join(parts, "/")
	dir, err := openRepoRoot(root)
	if err != nil {
		return err
	}
	defer closeQuiet(dir)

	if len(parts) > 1 {
		if err := refuseLinksInRoot(dir, parts[:len(parts)-1]); err != nil {
			return err
		}
	}
	if info, lstatErr := dir.Lstat(cleanRel); lstatErr == nil {
		if info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
			if rmErr := dir.RemoveAll(cleanRel); rmErr != nil {
				return &LibraryError{Kind: LibraryErrIO, Detail: rmErr.Error(), Wrapped: rmErr}
			}
		} else {
			if rmErr := dir.Remove(cleanRel); rmErr != nil {
				return &LibraryError{Kind: LibraryErrIO, Detail: rmErr.Error(), Wrapped: rmErr}
			}
		}
	}
	switch saved.Kind {
	case SavedMissing:
		return nil
	case SavedFile:
		return WriteFileMode(root, rel, saved.Bytes, saved.Executable)
	case SavedFolder:
		return WriteTree(root, rel, saved.Folder)
	}
	return nil
}

// RemoveTree deletes folder rel inside root, refusing symlinks anywhere along the path.
func RemoveTree(root, rel string) error {
	parts, err := checkRepoRel(rel)
	if err != nil {
		return err
	}
	cleanRel := strings.Join(parts, "/")
	dir, err := openRepoRoot(root)
	if err != nil {
		return err
	}
	defer closeQuiet(dir)

	if linkErr := refuseLinksInRoot(dir, parts); linkErr != nil {
		return linkErr
	}
	info, err := dir.Lstat(cleanRel)
	if err != nil || !info.IsDir() {
		return &LibraryError{Kind: LibraryErrMissing, Detail: rel}
	}
	if rmErr := dir.RemoveAll(cleanRel); rmErr != nil {
		return &LibraryError{Kind: LibraryErrIO, Detail: rmErr.Error(), Wrapped: rmErr}
	}
	return nil
}

// RemoveFile deletes regular file rel inside root, refusing symlinks and directories.
func RemoveFile(root, rel string) error {
	parts, err := checkRepoRel(rel)
	if err != nil {
		return err
	}
	cleanRel := strings.Join(parts, "/")
	dir, err := openRepoRoot(root)
	if err != nil {
		return err
	}
	defer closeQuiet(dir)

	if linkErr := refuseLinksInRoot(dir, parts); linkErr != nil {
		return linkErr
	}
	info, err := dir.Lstat(cleanRel)
	if err != nil || !info.Mode().IsRegular() {
		return &LibraryError{Kind: LibraryErrMissing, Detail: rel}
	}
	if rmErr := dir.Remove(cleanRel); rmErr != nil {
		return &LibraryError{Kind: LibraryErrIO, Detail: rmErr.Error(), Wrapped: rmErr}
	}
	return nil
}

// WriteFile atomically writes data to rel inside root (mode 0644), creating parent
// directories and refusing symlinks and .git paths.
func WriteFile(root, rel string, data []byte) error {
	return WriteFileMode(root, rel, data, false)
}

// WriteFileMode atomically writes data to rel inside root, setting mode 0755 when
// executable is true and 0644 otherwise.
func WriteFileMode(root, rel string, data []byte, executable bool) error {
	parts, err := checkRepoRel(rel)
	if err != nil {
		return err
	}
	cleanRel := strings.Join(parts, "/")
	dir, err := openRepoRoot(root)
	if err != nil {
		return err
	}
	defer closeQuiet(dir)

	if linkErr := refuseLinksInRoot(dir, parts); linkErr != nil {
		return linkErr
	}
	if parent := path.Dir(cleanRel); parent != "." {
		if mkErr := dir.MkdirAll(parent, 0o755); mkErr != nil {
			return &LibraryError{Kind: LibraryErrIO, Detail: mkErr.Error(), Wrapped: mkErr}
		}
	}
	mode := fs.FileMode(0o644)
	if executable {
		mode = 0o755
	}
	if wErr := dir.WriteAtomic(cleanRel, data, mode); wErr != nil {
		if errors.Is(wErr, safefs.ErrSymlink) {
			return &LibraryError{Kind: LibraryErrSymlink, Detail: rel, Wrapped: wErr}
		}
		return &LibraryError{Kind: LibraryErrIO, Detail: wErr.Error(), Wrapped: wErr}
	}
	return nil
}

// ReadPlacements reads and parses mixtape/placements.toml from knowledge, returning
// the Placements and the content hash of the raw file (empty when missing).
func ReadPlacements(knowledge string) (catalog.Placements, string, error) {
	dir, err := openRepoRoot(knowledge)
	if err != nil {
		return catalog.Placements{}, "", err
	}
	defer closeQuiet(dir)

	parts := strings.Split(catalog.PlacementsFile, "/")
	if linkErr := refuseLinksInRoot(dir, parts); linkErr != nil {
		return catalog.Placements{}, "", linkErr
	}
	info, err := dir.Lstat(catalog.PlacementsFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return catalog.Placements{}, "", nil
		}
		return catalog.Placements{}, "", &LibraryError{Kind: LibraryErrIO, Detail: err.Error(), Wrapped: err}
	}
	if !info.Mode().IsRegular() {
		return catalog.Placements{}, "", &LibraryError{Kind: LibraryErrInvalid, Detail: "it isn't a regular file"}
	}
	data, err := dir.ReadFileCapped(catalog.PlacementsFile, MaxPlacementsBytes)
	if err != nil {
		if errors.Is(err, safefs.ErrTooLarge) {
			return catalog.Placements{}, "", &LibraryError{Kind: LibraryErrInvalid, Detail: "it is larger than 1 MiB"}
		}
		return catalog.Placements{}, "", &LibraryError{Kind: LibraryErrIO, Detail: err.Error(), Wrapped: err}
	}
	if !utf8.Valid(data) {
		return catalog.Placements{}, "", &LibraryError{Kind: LibraryErrInvalid, Detail: "it isn't UTF-8 text"}
	}
	text := string(data)
	p, err := ParsePlacements(text)
	if err != nil {
		return catalog.Placements{}, "", err
	}
	return p, ContentHash(text), nil
}

// ParsePlacements parses mixtape/placements.toml into catalog.Placements.
func ParsePlacements(text string) (catalog.Placements, error) {
	doc, err := parseTOML(text)
	if err != nil {
		return catalog.Placements{}, &LibraryError{Kind: LibraryErrInvalid, Detail: err.Error(), Wrapped: err}
	}
	var out catalog.Placements
	for _, k := range doc.keys {
		v := doc.vals[k]
		switch k {
		case "global":
			tbl, ok := v.asTable()
			if !ok {
				return catalog.Placements{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "`global` must be a table"}
			}
			m, pErr := parsePlacementMap(tbl, true)
			if pErr != nil {
				return catalog.Placements{}, pErr
			}
			if len(m) > 0 {
				out.Global = m
			}
		case "project":
			tbl, ok := v.asTable()
			if !ok {
				return catalog.Placements{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "`project` must be a table"}
			}
			projMap := make(map[kernel.Slug]map[kernel.Slug]catalog.Placement)
			for _, pk := range tbl.keys {
				pslug, slugErr := kernel.NewSlug(pk)
				if slugErr != nil {
					return catalog.Placements{}, &LibraryError{Kind: LibraryErrInvalid, Detail: slugErr.Error()}
				}
				sub, okSub := tbl.vals[pk].asTable()
				if !okSub {
					return catalog.Placements{}, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("project.%s must be a table", pk)}
				}
				skills, pErr := parsePlacementMap(sub, false)
				if pErr != nil {
					return catalog.Placements{}, pErr
				}
				if len(skills) > 0 {
					projMap[pslug] = skills
				}
			}
			if len(projMap) > 0 {
				out.Project = projMap
			}
		case "command":
			tbl, ok := v.asTable()
			if !ok {
				return catalog.Placements{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "`command` must be a table"}
			}
			m, pErr := parsePlacementMap(tbl, false)
			if pErr != nil {
				return catalog.Placements{}, pErr
			}
			if len(m) > 0 {
				out.Command = m
			}
		case "agent", "agents":
			// Retired opt-in definitions table: silently ignored on load and stripped on next write.
			if _, ok := v.asTable(); !ok {
				return catalog.Placements{}, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("`%s` must be a table", k)}
			}
		case "keep":
			tbl, ok := v.asTable()
			if !ok {
				return catalog.Placements{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "`keep` must be a table"}
			}
			keep, kErr := parseKeepTable(tbl)
			if kErr != nil {
				return catalog.Placements{}, kErr
			}
			out.Keep = keep
		case "instructions":
			tbl, ok := v.asTable()
			if !ok {
				return catalog.Placements{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "`instructions` must be a table"}
			}
			ins, iErr := parseInstructionSettings(tbl)
			if iErr != nil {
				return catalog.Placements{}, iErr
			}
			out.Instructions = ins
		case "updates":
			tbl, ok := v.asTable()
			if !ok {
				return catalog.Placements{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "`updates` must be a table"}
			}
			upd, uErr := parseUpdatesConfig(tbl)
			if uErr != nil {
				return catalog.Placements{}, uErr
			}
			out.Updates = upd
		default:
			return catalog.Placements{}, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("unknown section %q", k)}
		}
	}
	return out, nil
}

func parsePlacementMap(tbl *tomlTableMap, allowOnlyProjects bool) (map[kernel.Slug]catalog.Placement, error) {
	out := make(map[kernel.Slug]catalog.Placement)
	for _, k := range tbl.keys {
		slug, err := kernel.NewSlug(k)
		if err != nil {
			return nil, &LibraryError{Kind: LibraryErrInvalid, Detail: err.Error()}
		}
		sub, ok := tbl.vals[k].asTable()
		if !ok {
			return nil, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("placement %q must be a table", k)}
		}
		pl, err := parseOnePlacement(sub, allowOnlyProjects)
		if err != nil {
			return nil, err
		}
		if !pl.IsDefault() {
			out[slug] = pl
		}
	}
	return out, nil
}

func parseOnePlacement(tbl *tomlTableMap, allowOnlyProjects bool) (catalog.Placement, error) {
	var pl catalog.Placement
	for _, k := range tbl.keys {
		v := tbl.vals[k]
		switch k {
		case "off":
			hs, err := parseHarnessList(v, "off")
			if err != nil {
				return catalog.Placement{}, err
			}
			pl.Off = hs
		case "only-projects":
			if !allowOnlyProjects {
				return catalog.Placement{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "only-projects is only valid for global skills"}
			}
			arr, ok := v.asArray()
			if !ok {
				return catalog.Placement{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "only-projects must be an array"}
			}
			slugs := make([]kernel.Slug, 0, len(arr))
			for _, elem := range arr {
				s, okS := elem.asString()
				if !okS {
					return catalog.Placement{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "only-projects entries must be strings"}
				}
				slug, sErr := kernel.NewSlug(s)
				if sErr != nil {
					return catalog.Placement{}, &LibraryError{Kind: LibraryErrInvalid, Detail: sErr.Error()}
				}
				if !slices.Contains(slugs, slug) {
					slugs = append(slugs, slug)
				}
			}
			slices.Sort(slugs)
			pl.OnlyProjects = &slugs
		case "auto-update":
			b, ok := v.asBool()
			if !ok {
				return catalog.Placement{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "auto-update must be a boolean"}
			}
			pl.AutoUpdate = &b
		case "machines-off":
			list, err := parseStringList(v, "machines-off")
			if err != nil {
				return catalog.Placement{}, err
			}
			pl.MachinesOff = list
		case "machines-on":
			list, err := parseStringList(v, "machines-on")
			if err != nil {
				return catalog.Placement{}, err
			}
			pl.MachinesOn = list
		default:
			return catalog.Placement{}, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("unknown field %q", k)}
		}
	}
	return pl, nil
}

func parseHarnessList(v tomlValue, field string) ([]kernel.HarnessKind, error) {
	arr, ok := v.asArray()
	if !ok {
		return nil, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("%s must be an array", field)}
	}
	var out []kernel.HarnessKind
	for _, elem := range arr {
		s, okS := elem.asString()
		if !okS {
			return nil, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("%s entries must be strings", field)}
		}
		if kernel.IsRetiredHarness(s) {
			continue
		}
		hk, err := kernel.ParseHarnessKind(s)
		if err != nil {
			return nil, &LibraryError{Kind: LibraryErrInvalid, Detail: err.Error()}
		}
		if !slices.Contains(out, hk) {
			out = append(out, hk)
		}
	}
	slices.Sort(out)
	return out, nil
}

func parseStringList(v tomlValue, field string) ([]string, error) {
	arr, ok := v.asArray()
	if !ok {
		return nil, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("%s must be an array", field)}
	}
	out := make([]string, 0, len(arr))
	for _, elem := range arr {
		s, okS := elem.asString()
		if !okS {
			return nil, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("%s entries must be strings", field)}
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out, nil
}

func parseKeepTable(tbl *tomlTableMap) (catalog.Keep, error) {
	var out catalog.Keep
	for _, k := range tbl.keys {
		if k != "items" {
			return catalog.Keep{}, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("unknown keep field %q", k)}
		}
		items, err := parseStringList(tbl.vals[k], "keep.items")
		if err != nil {
			return catalog.Keep{}, err
		}
		var filtered []string
		for _, item := range items {
			if catalog.IsRetiredKeepItem(item) {
				continue
			}
			filtered = append(filtered, item)
		}
		out.Items = filtered
	}
	return out, nil
}

func parseInstructionSettings(tbl *tomlTableMap) (catalog.InstructionSettings, error) {
	var out catalog.InstructionSettings
	for _, k := range tbl.keys {
		v := tbl.vals[k]
		switch k {
		case "claude-reads-agents-md":
			s, ok := v.asString()
			if !ok {
				return catalog.InstructionSettings{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "claude-reads-agents-md must be a string"}
			}
			parsed, okP := catalog.ParseClaudeAgentsMd(s)
			if !okP {
				return catalog.InstructionSettings{}, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("unknown claude-reads-agents-md value %q", s)}
			}
			out.ClaudeReadsAgentsMd = &parsed
		case "global-off":
			hs, err := parseHarnessList(v, "global-off")
			if err != nil {
				return catalog.InstructionSettings{}, err
			}
			out.GlobalOff = hs
		case "project":
			ptbl, ok := v.asTable()
			if !ok {
				return catalog.InstructionSettings{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "instructions.project must be a table"}
			}
			projMap := make(map[string]map[string]catalog.ProjectInstructionRule)
			for _, pk := range ptbl.keys {
				ftbl, okF := ptbl.vals[pk].asTable()
				if !okF {
					return catalog.InstructionSettings{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "instructions.project.<slug> must be a table"}
				}
				fileMap := make(map[string]catalog.ProjectInstructionRule)
				for _, fk := range ftbl.keys {
					rtbl, okR := ftbl.vals[fk].asTable()
					if !okR {
						return catalog.InstructionSettings{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "project instruction rule must be a table"}
					}
					var rule catalog.ProjectInstructionRule
					for _, rk := range rtbl.keys {
						switch rk {
						case "off":
							hs, err := parseHarnessList(rtbl.vals[rk], "off")
							if err != nil {
								return catalog.InstructionSettings{}, err
							}
							rule.Off = hs
						case "bridge":
							hs, err := parseHarnessList(rtbl.vals[rk], "bridge")
							if err != nil {
								return catalog.InstructionSettings{}, err
							}
							rule.Bridge = hs
						default:
							return catalog.InstructionSettings{}, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("unknown project instruction field %q", rk)}
						}
					}
					if !rule.IsEmpty() {
						fileMap[fk] = rule
					}
				}
				if len(fileMap) > 0 {
					projMap[pk] = fileMap
				}
			}
			if len(projMap) > 0 {
				out.Project = projMap
			}
		default:
			return catalog.InstructionSettings{}, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("unknown instructions field %q", k)}
		}
	}
	return out, nil
}

func parseUpdatesConfig(tbl *tomlTableMap) (catalog.UpdatesConfig, error) {
	var out catalog.UpdatesConfig
	for _, k := range tbl.keys {
		if k != "auto-update-all" {
			return catalog.UpdatesConfig{}, &LibraryError{Kind: LibraryErrInvalid, Detail: fmt.Sprintf("unknown updates field %q", k)}
		}
		b, ok := tbl.vals[k].asBool()
		if !ok {
			return catalog.UpdatesConfig{}, &LibraryError{Kind: LibraryErrInvalid, Detail: "auto-update-all must be a boolean"}
		}
		out.AutoUpdateAll = b
	}
	return out, nil
}

// RenderPlacements serializes placements as canonical mixtape/placements.toml text.
func RenderPlacements(placements catalog.Placements) (string, error) {
	body := renderPlacementsBody(placements)
	return "# Where each skill goes. Only exceptions are listed: a skill that isn't here is on\n" +
		"# for every agent, everywhere. Mixtape rewrites this file, so comments aren't kept.\n\n" +
		body, nil
}

func renderPlacementsBody(p catalog.Placements) string {
	var b strings.Builder
	writeSectionGap := func() {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
	}
	writeHarnessArr := func(key string, hs []kernel.HarnessKind) {
		sorted := slices.Clone(hs)
		slices.Sort(sorted)
		ids := make([]string, len(sorted))
		for i, h := range sorted {
			ids[i] = formatTOMLBasicString(h.ID())
		}
		fmt.Fprintf(&b, "%s = [%s]\n", key, strings.Join(ids, ", "))
	}
	writeStrArr := func(key string, items []string) {
		sorted := slices.Clone(items)
		slices.Sort(sorted)
		quoted := make([]string, len(sorted))
		for i, s := range sorted {
			quoted[i] = formatTOMLBasicString(s)
		}
		fmt.Fprintf(&b, "%s = [%s]\n", key, strings.Join(quoted, ", "))
	}
	writePlacementFields := func(pl catalog.Placement) {
		if len(pl.Off) > 0 {
			writeHarnessArr("off", pl.Off)
		}
		if pl.OnlyProjects != nil {
			slugs := slices.Clone(*pl.OnlyProjects)
			slices.Sort(slugs)
			strs := make([]string, len(slugs))
			for i, s := range slugs {
				strs[i] = string(s)
			}
			writeStrArr("only-projects", strs)
		}
		if pl.AutoUpdate != nil {
			fmt.Fprintf(&b, "auto-update = %t\n", *pl.AutoUpdate)
		}
		if len(pl.MachinesOff) > 0 {
			writeStrArr("machines-off", pl.MachinesOff)
		}
		if len(pl.MachinesOn) > 0 {
			writeStrArr("machines-on", pl.MachinesOn)
		}
	}

	writeSlugMap := func(prefix string, m map[kernel.Slug]catalog.Placement) {
		if len(m) == 0 {
			return
		}
		keys := make([]kernel.Slug, 0, len(m))
		for k := range m {
			if !m[k].IsDefault() {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			writeSectionGap()
			fmt.Fprintf(&b, "[%s.%s]\n", prefix, formatTOMLKey(string(k)))
			writePlacementFields(m[k])
		}
	}

	writeSlugMap("global", p.Global)

	if len(p.Project) > 0 {
		pkeys := make([]kernel.Slug, 0, len(p.Project))
		for pk := range p.Project {
			pkeys = append(pkeys, pk)
		}
		slices.Sort(pkeys)
		for _, pk := range pkeys {
			writeSlugMap("project."+formatTOMLKey(string(pk)), p.Project[pk])
		}
	}

	writeSlugMap("command", p.Command)

	if !p.Keep.IsEmpty() {
		writeSectionGap()
		b.WriteString("[keep]\n")
		writeStrArr("items", p.Keep.Items)
	}

	if !p.Instructions.IsDefault() {
		if p.Instructions.ClaudeReadsAgentsMd != nil || len(p.Instructions.GlobalOff) > 0 {
			writeSectionGap()
			b.WriteString("[instructions]\n")
			if p.Instructions.ClaudeReadsAgentsMd != nil {
				fmt.Fprintf(&b, "claude-reads-agents-md = %s\n", formatTOMLBasicString(p.Instructions.ClaudeReadsAgentsMd.ID()))
			}
			if len(p.Instructions.GlobalOff) > 0 {
				writeHarnessArr("global-off", p.Instructions.GlobalOff)
			}
		}
		if len(p.Instructions.Project) > 0 {
			pkeys := make([]string, 0, len(p.Instructions.Project))
			for pk := range p.Instructions.Project {
				pkeys = append(pkeys, pk)
			}
			slices.Sort(pkeys)
			for _, pk := range pkeys {
				files := p.Instructions.Project[pk]
				fkeys := make([]string, 0, len(files))
				for fk := range files {
					if !files[fk].IsEmpty() {
						fkeys = append(fkeys, fk)
					}
				}
				slices.Sort(fkeys)
				for _, fk := range fkeys {
					rule := files[fk]
					writeSectionGap()
					fmt.Fprintf(&b, "[instructions.project.%s.%s]\n", formatTOMLKey(pk), formatTOMLKey(fk))
					if len(rule.Off) > 0 {
						writeHarnessArr("off", rule.Off)
					}
					if len(rule.Bridge) > 0 {
						writeHarnessArr("bridge", rule.Bridge)
					}
				}
			}
		}
	}

	if !p.Updates.IsDefault() {
		writeSectionGap()
		b.WriteString("[updates]\n")
		fmt.Fprintf(&b, "auto-update-all = %t\n", p.Updates.AutoUpdateAll)
	}

	return b.String()
}

// WritePlacements writes mixtape/placements.toml if its current content hash matches
// expected. Writes nothing if no file exists and placements is default.
func WritePlacements(knowledge string, placements catalog.Placements, expected string) (string, error) {
	_, nowHash, err := ReadPlacements(knowledge)
	if err != nil {
		return "", err
	}
	if nowHash != expected {
		return "", &LibraryError{Kind: LibraryErrChanged}
	}
	if nowHash == "" && placementsEqual(placements, catalog.Placements{}) {
		return catalog.PlacementsFile, nil
	}
	rendered, err := RenderPlacements(placements)
	if err != nil {
		return "", err
	}
	if err := WriteFile(knowledge, catalog.PlacementsFile, []byte(rendered)); err != nil {
		return "", err
	}
	return catalog.PlacementsFile, nil
}

func placementsEqual(a, b catalog.Placements) bool {
	return renderPlacementsBody(a) == renderPlacementsBody(b)
}

// AddToGitExclude adds patterns to Mixtape's block in <root>/.git/info/exclude,
// refusing worktrees (.git file) and symlinks anywhere on the way. Returns whether
// the exclude file changed.
func AddToGitExclude(root string, patterns []string) (bool, error) {
	const maxExclude = 1024 * 1024
	dir, err := openRepoRoot(root)
	if err != nil {
		return false, err
	}
	defer closeQuiet(dir)

	gitInfo, err := dir.Lstat(".git")
	if err != nil {
		return false, &LibraryError{Kind: LibraryErrIO, Detail: "this checkout has no .git folder (a worktree keeps it elsewhere)"}
	}
	if gitInfo.Mode()&os.ModeSymlink != 0 {
		return false, &LibraryError{Kind: LibraryErrSymlink, Detail: ".git"}
	}
	if !gitInfo.IsDir() {
		return false, &LibraryError{Kind: LibraryErrIO, Detail: "this checkout has no .git folder (a worktree keeps it elsewhere)"}
	}
	gitRoot, err := dir.OpenRoot(".git")
	if err != nil {
		return false, &LibraryError{Kind: LibraryErrIO, Detail: err.Error(), Wrapped: err}
	}
	defer closeQuiet(gitRoot)

	if infoStat, statErr := gitRoot.Lstat("info"); statErr == nil {
		if infoStat.Mode()&os.ModeSymlink != 0 || !infoStat.IsDir() {
			return false, &LibraryError{Kind: LibraryErrSymlink, Detail: ".git/info"}
		}
	} else if errors.Is(statErr, os.ErrNotExist) {
		if mkErr := gitRoot.Mkdir("info", 0o755); mkErr != nil {
			return false, &LibraryError{Kind: LibraryErrIO, Detail: mkErr.Error(), Wrapped: mkErr}
		}
	} else {
		return false, &LibraryError{Kind: LibraryErrIO, Detail: statErr.Error(), Wrapped: statErr}
	}
	infoRoot, err := gitRoot.OpenRoot("info")
	if err != nil {
		return false, &LibraryError{Kind: LibraryErrIO, Detail: err.Error(), Wrapped: err}
	}
	defer closeQuiet(infoRoot)

	current := ""
	if exStat, statErr := infoRoot.Lstat("exclude"); statErr == nil {
		if exStat.Mode()&os.ModeSymlink != 0 || !exStat.Mode().IsRegular() {
			return false, &LibraryError{Kind: LibraryErrSymlink, Detail: ".git/info/exclude"}
		}
		raw, readErr := infoRoot.ReadFileCapped("exclude", maxExclude)
		if readErr != nil {
			if errors.Is(readErr, safefs.ErrTooLarge) {
				return false, &LibraryError{Kind: LibraryErrTooBig}
			}
			return false, &LibraryError{Kind: LibraryErrIO, Detail: readErr.Error(), Wrapped: readErr}
		}
		current = string(raw)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return false, &LibraryError{Kind: LibraryErrIO, Detail: statErr.Error(), Wrapped: statErr}
	}

	next := harness.ExcludeWith(current, patterns)
	if next == current {
		return false, nil
	}
	if wErr := infoRoot.WriteAtomic("exclude", []byte(next), 0o644); wErr != nil {
		return false, &LibraryError{Kind: LibraryErrIO, Detail: wErr.Error(), Wrapped: wErr}
	}
	return true, nil
}

func readAllCapped(r io.Reader, limit int64) ([]byte, bool, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > limit {
		return nil, true, nil
	}
	return data, false, nil
}
