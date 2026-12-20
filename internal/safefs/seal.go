//go:build unix

package safefs

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	sealedFileMode fs.FileMode = 0o444
	sealedDirMode  fs.FileMode = 0o555
	unsealedDir    fs.FileMode = 0o700
)

// SealReadOnly recursively seals dir for read-only use: regular files are set
// to 0444 and directories are set to 0555 deepest-first. Symbolic links are
// never followed, and recursion uses pinned O_NOFOLLOW|O_DIRECTORY file
// descriptors so an intermediate directory swapped to a symlink mid-walk can
// never be traversed or chmodded outside dir.
//
// Callers staging a directory for atomic publication must rename the directory
// into place while writable and call SealReadOnly afterward (or use
// RenameAndSeal), because macOS APFS rejects renaming a 0555 directory with
// EACCES.
func SealReadOnly(dir string) (err error) {
	df, err := openDirNoFollowPinned(dir)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := df.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	return sealDirFile(df)
}

func sealDirFile(df *os.File) error {
	entries, err := df.ReadDir(-1)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		typ := entry.Type()
		if typ&os.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		switch {
		case entry.IsDir():
			if subErr := sealSubdirAt(df, name); subErr != nil {
				return subErr
			}
		case typ.IsRegular():
			if chmodErr := chmodRegularAt(df, name, sealedFileMode); chmodErr != nil {
				return chmodErr
			}
		}
	}

	return df.Chmod(sealedDirMode)
}

func sealSubdirAt(parent *os.File, name string) (err error) {
	child, err := openChildAt(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := child.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	return sealDirFile(child)
}

// RenameAndSeal atomically renames staging directory src to dst while writable
// (preserving macOS APFS renameat(2) compatibility) and then seals dst to
// 0444 files / 0555 directories deepest-first via SealReadOnly.
//
// Both src and dst are validated on their raw paths (no parent traversal, no
// trailing separator, no symlinked ancestors or targets).
func RenameAndSeal(src, dst string) error {
	if src == "" || dst == "" || strings.ContainsRune(src, 0) || strings.ContainsRune(dst, 0) {
		return fmt.Errorf("%w: empty or NUL-containing path", ErrInvalidPath)
	}
	if strings.HasSuffix(src, "/") || strings.HasSuffix(dst, "/") {
		return fmt.Errorf("%w: trailing separator not allowed", ErrInvalidPath)
	}
	if err := CheckNoSymlinksAlong(src); err != nil {
		return err
	}
	if err := CheckNoSymlinksAlong(dst); err != nil {
		return err
	}
	if _, _, err := splitRawParentBase(src); err != nil {
		return err
	}
	if _, _, err := splitRawParentBase(dst); err != nil {
		return err
	}
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", ErrSymlink, src)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s", ErrNotDir, src)
	}
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	return SealReadOnly(dst)
}

// UnsealWritable recursively restores directories under dir (and dir itself)
// to 0700 top-down so sealed trees can be modified or removed. Regular files
// are left untouched (avoiding mutating shared hard-linked blobs) and symbolic
// links are never followed.
func UnsealWritable(dir string) (err error) {
	df, err := openDirNoFollowPinned(dir)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := df.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	return unsealDirFile(df)
}

func unsealDirFile(df *os.File) error {
	if err := df.Chmod(unsealedDir); err != nil {
		return err
	}
	entries, err := df.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if entry.IsDir() {
			if subErr := unsealSubdirAt(df, entry.Name()); subErr != nil {
				return subErr
			}
		}
	}
	return nil
}

func unsealSubdirAt(parent *os.File, name string) (err error) {
	child, err := openChildAt(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := child.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	return unsealDirFile(child)
}

// RemoveSealedAll removes dir and all of its contents, unsealing read-only
// directories top-down to 0700 first. Missing paths return nil. If dir itself
// is a symlink or non-directory, only that entry is unlinked without following
// symlinks.
func RemoveSealedAll(dir string) (err error) {
	if dir == "" || strings.ContainsRune(dir, 0) {
		return fmt.Errorf("%w: empty or NUL-containing path", ErrInvalidPath)
	}
	if hasParentTraversal(dir) {
		return fmt.Errorf("%w: %s contains parent traversal", ErrPathEscapes, dir)
	}
	trimmed := trimTrailingSlashes(dir)
	if trimmed == "" || trimmed == "/" {
		return fmt.Errorf("%w: %s", ErrInvalidPath, dir)
	}
	parent, base, err := splitRawParentBase(trimmed)
	if err != nil {
		return err
	}

	parentRoot, err := OpenRootNoSymlinkAncestors(parent)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer func() {
		if closeErr := parentRoot.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()

	info, err := parentRoot.Lstat(base)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return parentRoot.Remove(base)
	}

	df, err := parentRoot.OpenFile(base, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return fmt.Errorf("%w: %s", ErrSymlink, trimmed)
		}
		if errors.Is(err, unix.ENOTDIR) {
			if recheck, recheckErr := parentRoot.Lstat(base); recheckErr == nil && recheck.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: %s", ErrSymlink, trimmed)
			}
			return fmt.Errorf("%w: %s", ErrNotDir, trimmed)
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	unsealErr := unsealDirFile(df)
	closeErr := df.Close()
	if unsealErr != nil {
		return unsealErr
	}
	if closeErr != nil {
		return closeErr
	}

	return parentRoot.RemoveAll(base)
}

func openDirNoFollowPinned(dir string) (*os.File, error) {
	if dir == "" || strings.ContainsRune(dir, 0) {
		return nil, fmt.Errorf("%w: empty or NUL-containing path", ErrInvalidPath)
	}
	if err := CheckNoSymlinksAlong(dir); err != nil {
		return nil, err
	}
	dir = trimTrailingSlashes(dir)
	linfo, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s", ErrSymlink, dir)
	}
	if !linfo.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrNotDir, dir)
	}

	//nolint:gosec // G304: dir is validated by CheckNoSymlinksAlong, Lstat, O_DIRECTORY|O_NOFOLLOW, and (dev, ino) match.
	df, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, fmt.Errorf("%w: %s", ErrSymlink, dir)
		}
		if errors.Is(err, unix.ENOTDIR) {
			if recheck, recheckErr := os.Lstat(dir); recheckErr == nil && recheck.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("%w: %s", ErrSymlink, dir)
			}
			return nil, fmt.Errorf("%w: %s", ErrNotDir, dir)
		}
		return nil, err
	}

	finfo, err := df.Stat()
	if err != nil {
		closeIgnored(df)
		return nil, err
	}
	if !finfo.IsDir() {
		closeIgnored(df)
		return nil, fmt.Errorf("%w: %s", ErrNotDir, dir)
	}
	same, err := sameDeviceInode(linfo, finfo)
	if err != nil {
		closeIgnored(df)
		return nil, err
	}
	if !same {
		closeIgnored(df)
		return nil, fmt.Errorf("%w: %s", ErrChanged, dir)
	}
	return df, nil
}

func openChildAt(df *os.File, name string, flags int) (*os.File, error) {
	rawConn, err := df.SyscallConn()
	if err != nil {
		return nil, err
	}
	var (
		childFD   int
		openErr   error
		isSymlink bool
	)
	ctrlErr := rawConn.Control(func(fd uintptr) {
		if fd > math.MaxInt {
			openErr = ErrInvalidPath
			return
		}
		childFD, openErr = openatRetry(int(fd), name, flags, 0)
		// On Linux, O_DIRECTORY|O_NOFOLLOW on a symlink returns ENOTDIR (POSIX allows
		// ELOOP or ENOTDIR). Disambiguate with fstatat(AT_SYMLINK_NOFOLLOW) on the same dirfd.
		if openErr != nil && flags&unix.O_DIRECTORY != 0 && errors.Is(openErr, unix.ENOTDIR) {
			var st unix.Stat_t
			if statErr := fstatatNoFollowRetry(int(fd), name, &st); statErr == nil && uint32(st.Mode)&unix.S_IFMT == unix.S_IFLNK {
				isSymlink = true
			}
		}
	})
	if ctrlErr != nil {
		return nil, ctrlErr
	}
	if openErr != nil {
		if isSymlink || errors.Is(openErr, unix.ELOOP) {
			return nil, fmt.Errorf("%w: %s", ErrSymlink, name)
		}
		if flags&unix.O_DIRECTORY != 0 && errors.Is(openErr, unix.ENOTDIR) {
			return nil, fmt.Errorf("%w: %s", ErrNotDir, name)
		}
		return nil, openErr
	}
	if childFD < 0 {
		return nil, ErrInvalidPath
	}
	f := os.NewFile(uintptr(childFD), name)
	if f == nil {
		if closeErr := unix.Close(childFD); closeErr != nil {
			_ = closeErr
		}
		return nil, ErrInvalidPath
	}
	return f, nil
}

func openatRetry(dirfd int, name string, flags int, mode uint32) (int, error) {
	for {
		fd, err := unix.Openat(dirfd, name, flags, mode)
		if !errors.Is(err, unix.EINTR) {
			return fd, err
		}
	}
}

func fstatatNoFollowRetry(dirfd int, name string, st *unix.Stat_t) error {
	for {
		err := unix.Fstatat(dirfd, name, st, unix.AT_SYMLINK_NOFOLLOW)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func chmodRegularAt(parent *os.File, name string, mode fs.FileMode) (err error) {
	f, err := openChildAt(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s", ErrNotRegular, name)
	}
	return f.Chmod(mode)
}
