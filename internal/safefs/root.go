//go:build unix

package safefs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

// Root is a thin ergonomic wrapper around Go's capability-scoped *os.Root.
type Root struct {
	raw *os.Root
}

// OpenRoot opens dir as a capability-scoped Root.
func OpenRoot(dir string) (*Root, error) {
	if dir == "" || strings.ContainsRune(dir, 0) {
		return nil, fmt.Errorf("%w: empty or NUL-containing root path", ErrInvalidPath)
	}
	raw, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Root{raw: raw}, nil
}

// OpenRootNoSymlinkAncestors verifies that no existing component along dir is
// a symbolic link (via CheckNoSymlinksAlong), confirms dir itself is a real
// directory, opens it as an *os.Root, and checks that the opened directory
// matches the pre-open (dev, ino) identity.
//
// On macOS (darwin), top-level OS symlinks (/tmp, /var, /etc) are resolved via
// os.Stat when passed directly, aligning with crates/mixtape-fs/src/lock.rs,
// while every other path uses strict os.Lstat.
func OpenRootNoSymlinkAncestors(dir string) (*Root, error) {
	if dir == "" || strings.ContainsRune(dir, 0) {
		return nil, fmt.Errorf("%w: empty or NUL-containing root path", ErrInvalidPath)
	}
	dir = trimTrailingSlashes(dir)
	if err := CheckNoSymlinksAlong(dir); err != nil {
		return nil, err
	}
	var (
		linfo fs.FileInfo
		err   error
	)
	if runtime.GOOS == "darwin" && isDarwinRootSymlink(dir) {
		linfo, err = os.Stat(dir)
	} else {
		linfo, err = os.Lstat(dir)
	}
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s", ErrSymlink, dir)
	}
	if !linfo.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrNotDir, dir)
	}

	raw, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	openedInfo, err := raw.Lstat(".")
	if err != nil {
		closeIgnored(raw)
		return nil, err
	}
	same, err := sameDeviceInode(linfo, openedInfo)
	if err != nil {
		closeIgnored(raw)
		return nil, err
	}
	if !same {
		closeIgnored(raw)
		return nil, fmt.Errorf("%w: %s", ErrChanged, dir)
	}
	return &Root{raw: raw}, nil
}

// Raw returns the underlying *os.Root handle.
func (r *Root) Raw() *os.Root {
	if r == nil {
		return nil
	}
	return r.raw
}

// Name returns the directory path presented when opening the Root.
func (r *Root) Name() string {
	if r == nil || r.raw == nil {
		return ""
	}
	return r.raw.Name()
}

// Close closes the underlying *os.Root.
func (r *Root) Close() error {
	if r == nil || r.raw == nil {
		return nil
	}
	return r.raw.Close()
}

// Lstat returns file metadata for rel inside the root without following a
// terminal symlink.
func (r *Root) Lstat(rel string) (fs.FileInfo, error) {
	if r == nil || r.raw == nil {
		return nil, ErrInvalidPath
	}
	return r.raw.Lstat(rel)
}

// Stat returns file metadata for rel inside the root.
func (r *Root) Stat(rel string) (fs.FileInfo, error) {
	if r == nil || r.raw == nil {
		return nil, ErrInvalidPath
	}
	return r.raw.Stat(rel)
}

// OpenFile opens rel inside the root with the given flags and permission bits.
func (r *Root) OpenFile(rel string, flag int, perm fs.FileMode) (*os.File, error) {
	if r == nil || r.raw == nil {
		return nil, ErrInvalidPath
	}
	return r.raw.OpenFile(rel, flag, perm)
}

// OpenRoot opens a subdirectory rel inside the root as a child Root.
func (r *Root) OpenRoot(rel string) (*Root, error) {
	if r == nil || r.raw == nil {
		return nil, ErrInvalidPath
	}
	child, err := r.raw.OpenRoot(rel)
	if err != nil {
		return nil, err
	}
	return &Root{raw: child}, nil
}

// Mkdir creates a directory rel inside the root.
func (r *Root) Mkdir(rel string, perm fs.FileMode) error {
	if r == nil || r.raw == nil {
		return ErrInvalidPath
	}
	return r.raw.Mkdir(rel, perm)
}

// MkdirAll creates directory rel and any missing parents inside the root.
func (r *Root) MkdirAll(rel string, perm fs.FileMode) error {
	if r == nil || r.raw == nil {
		return ErrInvalidPath
	}
	return r.raw.MkdirAll(rel, perm)
}

// Rename atomically renames oldname to newname inside the root.
func (r *Root) Rename(oldname, newname string) error {
	if r == nil || r.raw == nil {
		return ErrInvalidPath
	}
	return r.raw.Rename(oldname, newname)
}

// Remove deletes a file or empty directory inside the root.
func (r *Root) Remove(rel string) error {
	if r == nil || r.raw == nil {
		return ErrInvalidPath
	}
	return r.raw.Remove(rel)
}

// RemoveAll deletes rel and any children inside the root.
func (r *Root) RemoveAll(rel string) error {
	if r == nil || r.raw == nil {
		return ErrInvalidPath
	}
	return r.raw.RemoveAll(rel)
}

// Chmod changes the mode of rel inside the root.
func (r *Root) Chmod(rel string, mode fs.FileMode) error {
	if r == nil || r.raw == nil {
		return ErrInvalidPath
	}
	return r.raw.Chmod(rel, mode)
}

// WriteAtomic writes data atomically to rel inside the root.
func (r *Root) WriteAtomic(rel string, data []byte, mode fs.FileMode) error {
	if r == nil || r.raw == nil {
		return ErrInvalidPath
	}
	return WriteAtomic(r.raw, rel, data, mode)
}

// ReadFileCapped reads regular file rel inside the root up to maxBytes,
// refusing both escaping and intra-root symlinks (on any path component),
// non-regular files (such as FIFOs or directories), (dev, ino) swaps between
// Lstat and OpenFile, and files larger than maxBytes.
func (r *Root) ReadFileCapped(rel string, maxBytes int64) ([]byte, error) {
	if r == nil || r.raw == nil {
		return nil, ErrInvalidPath
	}
	return ReadFileCapped(r.raw, rel, maxBytes)
}

// ReadFileCapped reads regular file rel inside root up to maxBytes.
//
// Because os.Root.OpenFile follows intra-root symbolic links, ReadFileCapped
// explicitly walks every path component with root.Lstat (rejecting any symlink
// or non-directory intermediate), opens the file with O_RDONLY | O_NOFOLLOW |
// O_NONBLOCK, verifies the opened descriptor is a regular file with matching
// (dev, ino), and reads at most maxBytes bytes (returning ErrTooLarge if larger).
func ReadFileCapped(root *os.Root, rel string, maxBytes int64) (data []byte, err error) {
	if root == nil {
		return nil, fmt.Errorf("%w: nil root", ErrInvalidPath)
	}
	if maxBytes < 0 {
		return nil, fmt.Errorf("%w: negative maxBytes %d", ErrInvalidPath, maxBytes)
	}

	parts, err := splitSafeRelPath(rel)
	if err != nil {
		return nil, err
	}

	var linfo fs.FileInfo
	for i := range parts {
		prefix := strings.Join(parts[:i+1], "/")
		info, lstatErr := root.Lstat(prefix)
		if lstatErr != nil {
			return nil, lstatErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: %s", ErrSymlink, prefix)
		}
		if i < len(parts)-1 {
			if !info.IsDir() {
				return nil, fmt.Errorf("%w: %s", ErrNotDir, prefix)
			}
			continue
		}
		linfo = info
	}

	if linfo == nil {
		return nil, ErrInvalidPath
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotRegular, rel)
	}
	if linfo.Size() > maxBytes {
		return nil, fmt.Errorf("%w: %s exceeds %d bytes", ErrTooLarge, rel, maxBytes)
	}

	cleanRel := strings.Join(parts, "/")
	f, err := root.OpenFile(cleanRel, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, fmt.Errorf("%w: %s", ErrSymlink, rel)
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
		return nil, fmt.Errorf("%w: %s", ErrNotRegular, rel)
	}
	same, err := sameDeviceInode(linfo, finfo)
	if err != nil {
		return nil, err
	}
	if !same {
		return nil, fmt.Errorf("%w: %s", ErrChanged, rel)
	}
	if finfo.Size() > maxBytes {
		return nil, fmt.Errorf("%w: %s exceeds %d bytes", ErrTooLarge, rel, maxBytes)
	}

	return readCapped(f, rel, maxBytes)
}

func closeIgnored(c interface{ Close() error }) {
	if c == nil {
		return
	}
	if err := c.Close(); err != nil {
		_ = err
	}
}
