//go:build unix

package safefs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
// never followed.
//
// Callers staging a directory for atomic publication must rename the directory
// into place while writable and call SealReadOnly afterward (or use
// RenameAndSeal), because macOS APFS rejects renaming a 0555 directory with
// EACCES.
func SealReadOnly(dir string) error {
	if dir == "" || strings.ContainsRune(dir, 0) {
		return fmt.Errorf("%w: empty or NUL-containing path", ErrInvalidPath)
	}
	dir = trimTrailingSlashes(dir)
	if err := CheckNoSymlinksAlong(dir); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", ErrSymlink, dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s", ErrNotDir, dir)
	}
	return sealDir(dir)
}

func sealDir(dir string) error {
	entries, err := readDirNoFollow(dir)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		typ := entry.Type()
		if typ&os.ModeSymlink != 0 {
			continue
		}
		child := filepath.Join(dir, entry.Name())
		switch {
		case entry.IsDir():
			if err := sealDir(child); err != nil {
				return err
			}
		case typ.IsRegular():
			if err := chmodRegularNoFollow(child, sealedFileMode); err != nil {
				return err
			}
		}
	}

	return chmodDirNoFollow(dir, sealedDirMode)
}

// RenameAndSeal atomically renames staging directory src to dst while writable
// (preserving macOS APFS renameat(2) compatibility) and then seals dst to
// 0444 files / 0555 directories deepest-first via SealReadOnly.
func RenameAndSeal(src, dst string) error {
	if src == "" || dst == "" || strings.ContainsRune(src, 0) || strings.ContainsRune(dst, 0) {
		return fmt.Errorf("%w: empty or NUL-containing path", ErrInvalidPath)
	}
	src = trimTrailingSlashes(src)
	dst = trimTrailingSlashes(dst)
	if err := CheckNoSymlinksAlong(src); err != nil {
		return err
	}
	if err := CheckNoSymlinksAlong(filepath.Dir(dst)); err != nil {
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
func UnsealWritable(dir string) error {
	if dir == "" || strings.ContainsRune(dir, 0) {
		return fmt.Errorf("%w: empty or NUL-containing path", ErrInvalidPath)
	}
	dir = trimTrailingSlashes(dir)
	if err := CheckNoSymlinksAlong(dir); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", ErrSymlink, dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s", ErrNotDir, dir)
	}
	return unsealDir(dir)
}

func unsealDir(dir string) error {
	if err := chmodDirNoFollow(dir, unsealedDir); err != nil {
		return err
	}
	entries, err := readDirNoFollow(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if entry.IsDir() {
			if err := unsealDir(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// RemoveSealedAll removes dir and all of its contents, unsealing read-only
// directories top-down to 0700 first. Missing paths return nil. If dir itself
// is a symlink or non-directory, only that entry is unlinked without following
// symlinks.
func RemoveSealedAll(dir string) error {
	if dir == "" || strings.ContainsRune(dir, 0) {
		return fmt.Errorf("%w: empty or NUL-containing path", ErrInvalidPath)
	}
	dir = trimTrailingSlashes(dir)
	if err := CheckNoSymlinksAlong(filepath.Dir(dir)); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return os.Remove(dir)
	}
	if err := UnsealWritable(dir); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func readDirNoFollow(dir string) (entries []os.DirEntry, err error) {
	//nolint:gosec // G304: dir is validated by CheckNoSymlinksAlong and opened with O_DIRECTORY|O_NOFOLLOW.
	df, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, fmt.Errorf("%w: %s", ErrSymlink, dir)
		}
		return nil, err
	}
	defer func() {
		if closeErr := df.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	return df.ReadDir(-1)
}

func chmodDirNoFollow(dir string, mode fs.FileMode) (err error) {
	//nolint:gosec // G304: dir is opened with O_DIRECTORY|O_NOFOLLOW before fchmod.
	df, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return fmt.Errorf("%w: %s", ErrSymlink, dir)
		}
		return err
	}
	defer func() {
		if closeErr := df.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	return df.Chmod(mode)
}

func chmodRegularNoFollow(path string, mode fs.FileMode) (err error) {
	//nolint:gosec // G304: path is opened with O_NOFOLLOW|O_NONBLOCK and verified regular before fchmod.
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return fmt.Errorf("%w: %s", ErrSymlink, path)
		}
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
		return fmt.Errorf("%w: %s", ErrNotRegular, path)
	}
	return f.Chmod(mode)
}
