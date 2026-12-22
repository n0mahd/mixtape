//go:build unix

package safefs

import (
	"fmt"
	"io/fs"
	"os"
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

	dirRoot, ownedRoot, err := openPinnedParentRoot(root, parts[:len(parts)-1])
	if err != nil {
		return err
	}
	if ownedRoot {
		defer func() {
			if closeErr := dirRoot.Close(); closeErr != nil && err == nil {
				err = closeErr
			}
		}()
	}

	base := parts[len(parts)-1]

	openPerm := fs.FileMode(0o600)
	applyChmod := false
	var chmodPerm fs.FileMode
	if mode != 0 {
		applyChmod = true
		chmodPerm = mode.Perm()
	} else {
		existing, lstatErr := dirRoot.Lstat(base)
		if lstatErr == nil && existing.Mode().IsRegular() {
			applyChmod = true
			chmodPerm = existing.Mode().Perm()
		} else {
			openPerm = 0o666
		}
	}

	tmpName := nextTempName(base)

	f, err := dirRoot.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, openPerm)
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
			if rmErr := dirRoot.Remove(tmpName); rmErr != nil && err == nil {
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

	if renameErr := dirRoot.Rename(tmpName, base); renameErr != nil {
		return renameErr
	}
	renamed = true

	syncDirInRootBestEffort(dirRoot, ".")
	return nil
}

// openPinnedParentRoot walks intermediate path segments via pinned child
// *os.Root handles, verifying each segment with Lstat (non-symlink dir) and
// confirming the opened child root matches the pre-open (dev, ino) identity.
func openPinnedParentRoot(root *os.Root, dirParts []string) (*os.Root, bool, error) {
	if len(dirParts) == 0 {
		return root, false, nil
	}

	cur := root
	owned := false
	for i, seg := range dirParts {
		info, lstatErr := cur.Lstat(seg)
		if lstatErr != nil {
			if owned {
				closeIgnored(cur)
			}
			return nil, false, lstatErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if owned {
				closeIgnored(cur)
			}
			return nil, false, fmt.Errorf("%w: %s", ErrSymlink, strings.Join(dirParts[:i+1], "/"))
		}
		if !info.IsDir() {
			if owned {
				closeIgnored(cur)
			}
			return nil, false, fmt.Errorf("%w: %s", ErrNotDir, strings.Join(dirParts[:i+1], "/"))
		}

		child, openErr := cur.OpenRoot(seg)
		if openErr != nil {
			if owned {
				closeIgnored(cur)
			}
			return nil, false, openErr
		}

		childInfo, statErr := child.Lstat(".")
		if statErr != nil {
			closeIgnored(child)
			if owned {
				closeIgnored(cur)
			}
			return nil, false, statErr
		}
		same, sameErr := sameDeviceInode(info, childInfo)
		if sameErr != nil {
			closeIgnored(child)
			if owned {
				closeIgnored(cur)
			}
			return nil, false, sameErr
		}
		if !same {
			closeIgnored(child)
			if owned {
				closeIgnored(cur)
			}
			return nil, false, fmt.Errorf("%w: %s", ErrChanged, strings.Join(dirParts[:i+1], "/"))
		}

		if owned {
			closeIgnored(cur)
		}
		cur = child
		owned = true
	}

	return cur, owned, nil
}

// WriteAtomicPath writes data atomically to path after rejecting parent
// traversal ("..") and trailing slashes on the raw path, opening the raw
// parent directory via OpenRootNoSymlinkAncestors, and delegating to
// WriteAtomic.
func WriteAtomicPath(path string, data []byte, mode fs.FileMode) (err error) {
	if path == "" || strings.ContainsRune(path, 0) || strings.HasSuffix(path, "/") {
		return fmt.Errorf("%w: %s", ErrInvalidPath, path)
	}
	if hasParentTraversal(path) {
		return fmt.Errorf("%w: %s contains parent traversal", ErrPathEscapes, path)
	}
	parent, base, err := splitRawParentBase(path)
	if err != nil {
		return err
	}

	root, err := OpenRootNoSymlinkAncestors(parent)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()

	return root.WriteAtomic(base, data, mode)
}

// WriteAtomicUnder writes data atomically to target anchored inside anchor.
// Symlinked ancestors above anchor (such as /home -> var/home or ~/Projects ->
// /mnt/projects when anchor is a repo root) are permitted, while every path
// component from anchor down to target's parent is strictly verified via
// CheckNoSymlinksUnder and pinned by (dev, ino) before writing.
func WriteAtomicUnder(anchor, target string, data []byte, mode fs.FileMode) (err error) {
	if anchor == "" || target == "" || strings.ContainsRune(anchor, 0) || strings.ContainsRune(target, 0) || strings.HasSuffix(target, "/") {
		return fmt.Errorf("%w: %s", ErrInvalidPath, target)
	}
	if hasParentTraversal(anchor) {
		return fmt.Errorf("%w: %s contains parent traversal", ErrPathEscapes, anchor)
	}
	if hasParentTraversal(target) {
		return fmt.Errorf("%w: %s contains parent traversal", ErrPathEscapes, target)
	}
	parent, base, err := splitRawParentBase(target)
	if err != nil {
		return err
	}
	exists, err := CheckNoSymlinksUnder(anchor, parent, true)
	if err != nil {
		return err
	}
	if !exists {
		return &os.PathError{Op: "open", Path: parent, Err: os.ErrNotExist}
	}
	linfo, err := os.Lstat(parent)
	if err != nil {
		return err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", ErrSymlink, parent)
	}
	if !linfo.IsDir() {
		return fmt.Errorf("%w: %s", ErrNotDir, parent)
	}
	rawRoot, err := os.OpenRoot(parent)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := rawRoot.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	openedInfo, err := rawRoot.Lstat(".")
	if err != nil {
		return err
	}
	same, err := sameDeviceInode(linfo, openedInfo)
	if err != nil {
		return err
	}
	if !same {
		return fmt.Errorf("%w: %s", ErrChanged, parent)
	}
	return WriteAtomic(rawRoot, base, data, mode)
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
