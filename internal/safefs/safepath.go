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
	"runtime"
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
// ("..") and that no existing component along path (from root or working
// directory down to path itself) is a symbolic link, and that all existing
// intermediate components are directories.
//
// On macOS (darwin), top-level OS symlinks (/var, /tmp, /etc) are permitted as
// ancestors, matching crates/mixtape-fs/src/lock.rs.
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

// ReadBoundedRegular opens path without following symlinks on any ancestor or
// the target (O_NOFOLLOW | O_NONBLOCK), rejects non-regular files (FIFOs,
// sockets, devices, directories) without blocking, verifies that the opened
// descriptor matches the pre-open lstat (dev, ino), and reads at most maxBytes
// bytes. Files exceeding maxBytes fail cleanly with ErrTooLarge without reading
// unbounded data into memory.
func ReadBoundedRegular(path string, maxBytes int64) (data []byte, err error) {
	if path == "" || strings.ContainsRune(path, 0) {
		return nil, fmt.Errorf("%w: empty or NUL-containing path", ErrInvalidPath)
	}
	if maxBytes < 0 {
		return nil, fmt.Errorf("%w: negative maxBytes %d", ErrInvalidPath, maxBytes)
	}
	if strings.HasSuffix(path, "/") {
		return nil, fmt.Errorf("%w: %s", ErrNotRegular, path)
	}

	if err = CheckNoSymlinksAlong(path); err != nil {
		return nil, err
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

	//nolint:gosec // G304: path is validated by CheckNoSymlinksAlong, Lstat, O_NOFOLLOW|O_NONBLOCK, and (dev, ino) match.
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
