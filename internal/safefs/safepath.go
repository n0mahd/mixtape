//go:build unix

// Package safefs provides capability-scoped filesystem containment, atomic
// writes, symlink-refusing bounded reads, advisory flock locking, and
// APFS-safe read-only directory sealing.
package safefs

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

var (
	// ErrTooLarge reports that a file exceeds the caller's byte limit.
	ErrTooLarge = errors.New("safefs: file exceeds size limit")
	// ErrSymlink reports that a path component or target is a symbolic link.
	ErrSymlink = errors.New("safefs: symlink not allowed")
	// ErrNotRegular reports that a target is not a regular file (e.g., FIFO, directory, socket, device).
	ErrNotRegular = errors.New("safefs: not a regular file")
	// ErrNotDir reports that a directory path or intermediate component is not a directory.
	ErrNotDir = errors.New("safefs: not a directory")
	// ErrPathEscapes reports that a relative path attempts to escape its root directory.
	ErrPathEscapes = errors.New("safefs: path escapes root")
	// ErrChanged reports that a file's (dev, ino) identity changed between lstat and open.
	ErrChanged = errors.New("safefs: file changed while opening")
	// ErrInvalidPath reports an empty, NUL-containing, or malformed path or argument.
	ErrInvalidPath = errors.New("safefs: invalid path")
)

// CheckNoSymlinksAlong verifies that path contains no parent-directory traversal
// ("..") and that no existing component along path (from the resolved trusted
// base, root, or working directory down to path itself) is a symbolic link, and
// that all existing intermediate components are directories.
//
// Ancestors above $HOME (for example Linux hosts where /home -> var/home) and
// macOS top-level OS symlinks (/var, /tmp, /etc) are permitted as trusted
// prefixes without weakening symlink checks on any component inside $HOME.
//
// Non-existent trailing components are allowed (the check stops at the first
// missing component after validating the full path syntax up front).
func CheckNoSymlinksAlong(path string) error {
	if path == "" || strings.ContainsRune(path, 0) {
		return fmt.Errorf("%w: empty or NUL-containing path", ErrInvalidPath)
	}

	isAbs := strings.HasPrefix(path, "/")
	mustBeDir := strings.HasSuffix(path, "/") && path != "/"
	rawParts := strings.Split(path, "/")
	parts := make([]string, 0, len(rawParts))
	for _, part := range rawParts {
		if part == ".." {
			return fmt.Errorf("%w: %s contains parent traversal", ErrPathEscapes, path)
		}
		if part == "" || part == "." {
			continue
		}
		parts = append(parts, part)
	}

	if len(parts) == 0 {
		target := "."
		if isAbs {
			target = "/"
		}
		info, err := os.Lstat(target)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrSymlink, target)
		}
		if !info.IsDir() {
			return fmt.Errorf("%w: %s", ErrNotDir, target)
		}
		return nil
	}

	trustedSkip := trustedHomeSkipLen(parts, isAbs)

	var cur string
	for i, part := range parts {
		switch {
		case i == 0 && isAbs:
			cur = "/" + part
		case i == 0:
			cur = part
		default:
			cur = cur + "/" + part
		}

		if i < trustedSkip {
			continue
		}
		if runtime.GOOS == "darwin" && isDarwinRootSymlink(cur) {
			continue
		}

		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrSymlink, cur)
		}
		if (i < len(parts)-1 || mustBeDir) && !info.IsDir() {
			return fmt.Errorf("%w: %s", ErrNotDir, cur)
		}
	}
	return nil
}

// CheckNoSymlinksUnder verifies that target lies inside anchor and that neither
// anchor nor any existing component from anchor down to target is a symlink or
// wrong file type (matching crates/mixtape-fs/src/safe_path.rs:check_no_symlinks_along).
//
// Because checks are anchored at anchor rather than walking from "/", symlinked
// host ancestors above anchor (such as /home -> var/home or ~/Projects -> /mnt/projects)
// work cleanly without weakening symlink checks inside anchor.
//
// Returns (true, nil) when target exists with the expected kind (directory when
// expectDir is true, regular file otherwise), (false, nil) when anchor or an
// intermediate/final component does not exist yet, or an error on traversal,
// escape, symlink, or wrong file type.
func CheckNoSymlinksUnder(anchor, target string, expectDir bool) (bool, error) {
	if anchor == "" || target == "" || strings.ContainsRune(anchor, 0) || strings.ContainsRune(target, 0) {
		return false, fmt.Errorf("%w: empty or NUL-containing path", ErrInvalidPath)
	}
	if hasParentTraversal(anchor) {
		return false, fmt.Errorf("%w: %s contains parent traversal", ErrPathEscapes, anchor)
	}
	if hasParentTraversal(target) {
		return false, fmt.Errorf("%w: %s contains parent traversal", ErrPathEscapes, target)
	}

	rawAnchor := trimTrailingSlashes(anchor)
	rawTarget := trimTrailingSlashes(target)
	if strings.HasSuffix(target, "/") && target != "/" && !expectDir {
		return false, fmt.Errorf("%w: %s", ErrNotRegular, target)
	}

	baseAnchor, relParts, ok := stripRawAnchorPrefix(rawAnchor, rawTarget)
	if !ok {
		if canonAnchor, err := filepath.EvalSymlinks(rawAnchor); err == nil {
			baseAnchor, relParts, ok = stripRawAnchorPrefix(trimTrailingSlashes(canonAnchor), rawTarget)
		}
	}
	if !ok {
		return false, fmt.Errorf("%w: %s is outside %s", ErrPathEscapes, target, anchor)
	}
	if len(relParts) == 0 && !expectDir {
		return false, fmt.Errorf("%w: %s is a directory, not a regular file", ErrNotRegular, anchor)
	}

	ainfo, err := os.Lstat(baseAnchor)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if ainfo.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%w: %s", ErrSymlink, baseAnchor)
	}
	if !ainfo.IsDir() {
		return false, fmt.Errorf("%w: %s", ErrNotDir, baseAnchor)
	}

	cur := baseAnchor
	for i, part := range relParts {
		if cur == "/" {
			cur = "/" + part
		} else {
			cur = cur + "/" + part
		}
		isLast := i == len(relParts)-1
		info, lerr := os.Lstat(cur)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				return false, nil
			}
			return false, lerr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("%w: %s", ErrSymlink, cur)
		}
		if !isLast || expectDir {
			if !info.IsDir() {
				return false, fmt.Errorf("%w: %s", ErrNotDir, cur)
			}
		} else if !info.Mode().IsRegular() {
			return false, fmt.Errorf("%w: %s", ErrNotRegular, cur)
		}
	}
	return true, nil
}

// ReadBoundedRegular opens path without following symlinks on its parent
// directory or final path component (O_NOFOLLOW | O_NONBLOCK), matching
// crates/mixtape-fs/src/safe_path.rs:read_bounded_regular so symlinked host
// ancestors above $HOME or a project root (such as /home -> var/home or
// ~/Projects -> /mnt/projects) work cleanly. It rejects parent traversal (".."),
// symlinked parent/target, non-regular files (FIFOs, sockets, devices,
// directories) without blocking, verifies the opened descriptor matches the
// pre-open lstat (dev, ino), and reads at most maxBytes bytes.
func ReadBoundedRegular(path string, maxBytes int64) (data []byte, err error) {
	if path == "" || strings.ContainsRune(path, 0) {
		return nil, fmt.Errorf("%w: empty or NUL-containing path", ErrInvalidPath)
	}
	if maxBytes < 0 {
		return nil, fmt.Errorf("%w: negative maxBytes %d", ErrInvalidPath, maxBytes)
	}
	if hasParentTraversal(path) {
		return nil, fmt.Errorf("%w: %s contains parent traversal", ErrPathEscapes, path)
	}
	if strings.HasSuffix(path, "/") {
		return nil, fmt.Errorf("%w: %s", ErrNotRegular, path)
	}

	parent, _, err := splitRawParentBase(path)
	if err != nil {
		if path == "." || path == "/" {
			return nil, fmt.Errorf("%w: %s", ErrNotRegular, path)
		}
		return nil, err
	}

	var pinfo fs.FileInfo
	if runtime.GOOS == "darwin" && isDarwinRootSymlink(parent) {
		pinfo, err = os.Stat(parent)
	} else {
		pinfo, err = os.Lstat(parent)
	}
	if err != nil {
		return nil, err
	}
	if pinfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s", ErrSymlink, parent)
	}
	if !pinfo.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrNotDir, parent)
	}

	linfo, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s", ErrSymlink, path)
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotRegular, path)
	}
	if linfo.Size() > maxBytes {
		return nil, fmt.Errorf("%w: %s exceeds %d bytes", ErrTooLarge, path, maxBytes)
	}

	//nolint:gosec // G304: path is validated for traversal, parent Lstat, leaf Lstat, O_NOFOLLOW|O_NONBLOCK, and (dev, ino) match.
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, fmt.Errorf("%w: %s", ErrSymlink, path)
		}
		return nil, err
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()

	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !finfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotRegular, path)
	}
	same, err := sameDeviceInode(linfo, finfo)
	if err != nil {
		return nil, err
	}
	if !same {
		return nil, fmt.Errorf("%w: %s", ErrChanged, path)
	}
	if finfo.Size() > maxBytes {
		return nil, fmt.Errorf("%w: %s exceeds %d bytes", ErrTooLarge, path, maxBytes)
	}

	return readCapped(f, path, maxBytes)
}

func trustedHomeSkipLen(parts []string, isAbs bool) int {
	if !isAbs {
		return 0
	}
	home := trimTrailingSlashes(os.Getenv("HOME"))
	if !strings.HasPrefix(home, "/") || home == "/" || strings.ContainsRune(home, 0) || hasParentTraversal(home) {
		return 0
	}
	homeParts := splitNonEmptyParts(home)
	if len(homeParts) == 0 || len(parts) < len(homeParts) {
		return 0
	}
	if !slices.Equal(parts[:len(homeParts)], homeParts) {
		return 0
	}
	//nolint:gosec // G703: home is validated absolute, NUL-free, and traversal-free before os.Stat.
	info, err := os.Stat(home)
	if err != nil || !info.IsDir() {
		return 0
	}
	if len(parts) == len(homeParts) {
		return len(homeParts) - 1
	}
	return len(homeParts)
}

func splitNonEmptyParts(path string) []string {
	raw := strings.Split(path, "/")
	out := make([]string, 0, len(raw))
	for _, seg := range raw {
		if seg == "" || seg == "." {
			continue
		}
		out = append(out, seg)
	}
	return out
}

func stripRawAnchorPrefix(anchor, target string) (string, []string, bool) {
	if anchor == "/" {
		if !strings.HasPrefix(target, "/") {
			return "", nil, false
		}
		return "/", splitNonEmptyParts(target), true
	}
	if target == anchor {
		return anchor, nil, true
	}
	prefix := anchor + "/"
	if !strings.HasPrefix(target, prefix) {
		return "", nil, false
	}
	rest := target[len(prefix):]
	return anchor, splitNonEmptyParts(rest), true
}

func isDarwinRootSymlink(path string) bool {
	return path == "/var" || path == "/tmp" || path == "/etc"
}

func trimTrailingSlashes(path string) string {
	for len(path) > 1 && strings.HasSuffix(path, "/") {
		path = path[:len(path)-1]
	}
	return path
}

func hasParentTraversal(path string) bool {
	for _, part := range strings.Split(path, "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

// splitRawParentBase splits a raw path into its parent directory and final
// component without normalizing or collapsing ".." segments.
func splitRawParentBase(path string) (parent, base string, err error) {
	idx := strings.LastIndexByte(path, '/')
	switch {
	case idx < 0:
		parent = "."
		base = path
	case idx == 0:
		parent = "/"
		base = path[1:]
	default:
		parent = path[:idx]
		base = path[idx+1:]
	}
	if base == "" || base == "." || base == ".." {
		return "", "", fmt.Errorf("%w: %s", ErrInvalidPath, path)
	}
	return parent, base, nil
}

func sameDeviceInode(a, b fs.FileInfo) (bool, error) {
	if a == nil || b == nil {
		return false, ErrChanged
	}
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	if !okA || !okB || sa == nil || sb == nil {
		return false, ErrChanged
	}
	return sa.Dev == sb.Dev && sa.Ino == sb.Ino, nil
}

func readCapped(r io.Reader, label string, maxBytes int64) ([]byte, error) {
	limit := int64(math.MaxInt64)
	if maxBytes < math.MaxInt64 {
		limit = maxBytes + 1
	}
	data, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: %s exceeds %d bytes", ErrTooLarge, label, maxBytes)
	}
	return data, nil
}

// splitSafeRelPath parses a relative path inside an os.Root, rejecting empty
// paths, NUL bytes, absolute paths, trailing slashes, empty segments, and "..".
func splitSafeRelPath(rel string) ([]string, error) {
	if rel == "" || strings.ContainsRune(rel, 0) {
		return nil, fmt.Errorf("%w: empty or NUL-containing relative path", ErrInvalidPath)
	}
	if strings.HasPrefix(rel, "/") {
		return nil, fmt.Errorf("%w: %s is absolute", ErrPathEscapes, rel)
	}
	if strings.HasSuffix(rel, "/") {
		return nil, fmt.Errorf("%w: %s ends with separator", ErrInvalidPath, rel)
	}

	rawParts := strings.Split(rel, "/")
	parts := make([]string, 0, len(rawParts))
	for _, part := range rawParts {
		switch part {
		case "":
			return nil, fmt.Errorf("%w: %s contains empty path segment", ErrInvalidPath, rel)
		case "..":
			return nil, fmt.Errorf("%w: %s contains parent traversal", ErrPathEscapes, rel)
		case ".":
			continue
		default:
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("%w: %s has no file name", ErrInvalidPath, rel)
	}
	return parts, nil
}
