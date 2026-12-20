//go:build unix

package safefs

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

var tempSeq atomic.Uint64

// IsTempName reports whether name is a Mixtape atomic temporary name of the
// form ".{base}.mixtape-{pid}-{seq}" (matching Rust crates/mixtape-fs/src/atomic.rs
// temp_of) and returns the original base filename when it matches.
func IsTempName(name string) (base string, ok bool) {
	rest, hasDot := strings.CutPrefix(name, ".")
	if !hasDot {
		return "", false
	}
	idx := strings.LastIndex(rest, ".mixtape-")
	if idx <= 0 {
		return "", false
	}
	base = rest[:idx]
	tail := rest[idx+len(".mixtape-"):]
	pid, seq, hasDash := strings.Cut(tail, "-")
	if !hasDash || !isASCIIDigits(pid) || !isASCIIDigits(seq) {
		return "", false
	}
	return base, true
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func nextTempName(base string) string {
	n := tempSeq.Add(1) - 1
	return fmt.Sprintf(".%s.mixtape-%d-%d", base, os.Getpid(), n)
}

// WriteAtomic writes data to rel inside root via a fresh exclusive temporary
// file named ".{base}.mixtape-{pid}-{seq}" in the same directory, applies mode
// explicitly via fchmod (immune to process umask), syncs and closes the temp
// file, atomically renames it into place, and best-effort syncs the parent
// directory. Any failure removes the temporary file.
//
// When mode is 0, an existing regular file's permission bits are preserved;
// otherwise new files receive default 0666 masked by process umask.
func WriteAtomic(root *os.Root, rel string, data []byte, mode fs.FileMode) (err error) {
	if root == nil {
		return fmt.Errorf("%w: nil root", ErrInvalidPath)
	}

	parts, err := splitSafeRelPath(rel)
	if err != nil {
		return err
	}

	// Refuse writing through intra-root symlinked parent directories.
	for i := range len(parts) - 1 {
		prefix := strings.Join(parts[:i+1], "/")
		info, lstatErr := root.Lstat(prefix)
		if lstatErr != nil {
			return lstatErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrSymlink, prefix)
		}
		if !info.IsDir() {
			return fmt.Errorf("%w: %s", ErrNotDir, prefix)
		}
	}

	cleanRel := strings.Join(parts, "/")
	base := parts[len(parts)-1]
	parentDir := ""
	if len(parts) > 1 {
		parentDir = strings.Join(parts[:len(parts)-1], "/")
	}

	openPerm := fs.FileMode(0o600)
	applyChmod := false
	var chmodPerm fs.FileMode
	if mode != 0 {
		applyChmod = true
		chmodPerm = mode.Perm()
	} else {
		existing, lstatErr := root.Lstat(cleanRel)
		if lstatErr == nil && existing.Mode().IsRegular() {
			applyChmod = true
			chmodPerm = existing.Mode().Perm()
		} else {
			openPerm = 0o666
		}
	}

	tmpName := nextTempName(base)
	tmpRel := tmpName
	if parentDir != "" {
		tmpRel = parentDir + "/" + tmpName
	}

	f, err := root.OpenFile(tmpRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, openPerm)
	if err != nil {
		return err
	}

	renamed := false
	defer func() {
		if f != nil {
			if closeErr := f.Close(); closeErr != nil && err == nil {
				err = closeErr
			}
		}
		if !renamed {
			if rmErr := root.Remove(tmpRel); rmErr != nil && err == nil {
				err = rmErr
			}
		}
	}()

	if len(data) > 0 {
		if _, writeErr := f.Write(data); writeErr != nil {
			return writeErr
		}
	}
	if applyChmod {
		if chmodErr := f.Chmod(chmodPerm); chmodErr != nil {
			return chmodErr
		}
	}
	if syncErr := f.Sync(); syncErr != nil {
		return syncErr
	}
	closeErr := f.Close()
	f = nil
	if closeErr != nil {
		return closeErr
	}

	if renameErr := root.Rename(tmpRel, cleanRel); renameErr != nil {
		return renameErr
	}
	renamed = true

	syncDirInRootBestEffort(root, parentDir)
	return nil
}

// WriteAtomicPath writes data atomically to path using an *os.Root opened on
// path's parent directory and WriteAtomic.
func WriteAtomicPath(path string, data []byte, mode fs.FileMode) (err error) {
	if path == "" || strings.ContainsRune(path, 0) || strings.HasSuffix(path, "/") {
		return fmt.Errorf("%w: %s", ErrInvalidPath, path)
	}
	parent := filepath.Dir(path)
	base := filepath.Base(path)
	if base == "" || base == "." || base == ".." || base == "/" {
		return fmt.Errorf("%w: %s", ErrInvalidPath, path)
	}

	root, err := os.OpenRoot(parent)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()

	return WriteAtomic(root, base, data, mode)
}

func syncDirInRootBestEffort(root *os.Root, dir string) {
	target := "."
	if dir != "" {
		target = dir
	}
	d, err := root.Open(target)
	if err != nil {
		return
	}
	// Best-effort parent directory fsync; some filesystems return EINVAL.
	if syncErr := d.Sync(); syncErr != nil {
		_ = syncErr
	}
	if closeErr := d.Close(); closeErr != nil {
		_ = closeErr
	}
}
