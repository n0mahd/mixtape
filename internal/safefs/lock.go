//go:build unix

package safefs

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// FileLock manages an advisory BSD flock(2) lock bound to an open file
// descriptor. Each contending caller should open its own FileLock instance.
type FileLock struct {
	mu     sync.Mutex
	file   *os.File
	locked bool
	closed bool
}

// OpenFileLock opens or creates a regular 0600 lock file at path (refusing
// symlinked ancestors, symlink targets, and non-regular files) and returns an
// unlocked FileLock handle.
func OpenFileLock(path string) (*FileLock, error) {
	if path == "" || strings.ContainsRune(path, 0) || strings.HasSuffix(path, "/") {
		return nil, fmt.Errorf("%w: %s", ErrInvalidPath, path)
	}
	if err := CheckNoSymlinksAlong(path); err != nil {
		return nil, err
	}

	if existing, err := os.Lstat(path); err == nil {
		if existing.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: %s", ErrSymlink, path)
		}
		if !existing.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: %s", ErrNotRegular, path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	//nolint:gosec // G304: lock path is verified via CheckNoSymlinksAlong, O_NOFOLLOW|O_NONBLOCK, and (dev, ino) match.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, fmt.Errorf("%w: %s", ErrSymlink, path)
		}
		return nil, err
	}

	if err := verifyAndSecureLockFile(f, path, nil, ""); err != nil {
		closeIgnored(f)
		return nil, err
	}
	return &FileLock{file: f}, nil
}

// OpenFileLockInRoot opens or creates a regular 0600 lock file at rel inside
// root (refusing intra-root symlinks and non-regular files) and returns an
// unlocked FileLock handle.
func OpenFileLockInRoot(root *os.Root, rel string) (*FileLock, error) {
	if root == nil {
		return nil, fmt.Errorf("%w: nil root", ErrInvalidPath)
	}
	parts, err := splitSafeRelPath(rel)
	if err != nil {
		return nil, err
	}
	for i := range len(parts) - 1 {
		prefix := strings.Join(parts[:i+1], "/")
		info, lstatErr := root.Lstat(prefix)
		if lstatErr != nil {
			return nil, lstatErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: %s", ErrSymlink, prefix)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%w: %s", ErrNotDir, prefix)
		}
	}

	cleanRel := strings.Join(parts, "/")
	if existing, lstatErr := root.Lstat(cleanRel); lstatErr == nil {
		if existing.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: %s", ErrSymlink, cleanRel)
		}
		if !existing.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: %s", ErrNotRegular, cleanRel)
		}
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return nil, lstatErr
	}

	f, err := root.OpenFile(cleanRel, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, fmt.Errorf("%w: %s", ErrSymlink, cleanRel)
		}
		return nil, err
	}

	if err := verifyAndSecureLockFile(f, cleanRel, root, cleanRel); err != nil {
		closeIgnored(f)
		return nil, err
	}
	return &FileLock{file: f}, nil
}

// NewFileLock wraps an already-opened *os.File as a FileLock. Calling Close on
// the returned FileLock unlocks and closes the underlying file.
func NewFileLock(file *os.File) (*FileLock, error) {
	if file == nil {
		return nil, fmt.Errorf("%w: nil lock file", ErrInvalidPath)
	}
	return &FileLock{file: file}, nil
}

func verifyAndSecureLockFile(f *os.File, label string, root *os.Root, rel string) error {
	finfo, err := f.Stat()
	if err != nil {
		return err
	}
	if !finfo.Mode().IsRegular() {
		return fmt.Errorf("%w: %s", ErrNotRegular, label)
	}

	var linfo os.FileInfo
	if root != nil {
		linfo, err = root.Lstat(rel)
	} else {
		linfo, err = os.Lstat(label)
	}
	if err != nil {
		return err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", ErrSymlink, label)
	}
	same, err := sameDeviceInode(linfo, finfo)
	if err != nil {
		return err
	}
	if !same {
		return fmt.Errorf("%w: %s", ErrChanged, label)
	}
	return f.Chmod(0o600)
}

// LockShared acquires a blocking shared (LOCK_SH) flock, retrying on EINTR.
func (l *FileLock) LockShared() error {
	if l == nil {
		return ErrInvalidPath
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.file == nil {
		return os.ErrClosed
	}
	if err := flockFile(l.file, unix.LOCK_SH); err != nil {
		return err
	}
	l.locked = true
	return nil
}

// LockExclusive acquires a blocking exclusive (LOCK_EX) flock, retrying on EINTR.
func (l *FileLock) LockExclusive() error {
	if l == nil {
		return ErrInvalidPath
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.file == nil {
		return os.ErrClosed
	}
	if err := flockFile(l.file, unix.LOCK_EX); err != nil {
		return err
	}
	l.locked = true
	return nil
}

// TryLockShared attempts to acquire a non-blocking shared (LOCK_SH|LOCK_NB)
// flock, retrying on EINTR. Returns (false, nil) when another lock holder
// blocks acquisition.
func (l *FileLock) TryLockShared() (bool, error) {
	if l == nil {
		return false, ErrInvalidPath
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.file == nil {
		return false, os.ErrClosed
	}
	err := flockFile(l.file, unix.LOCK_SH|unix.LOCK_NB)
	if err == nil {
		l.locked = true
		return true, nil
	}
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return false, nil
	}
	return false, err
}

// TryLockExclusive attempts to acquire a non-blocking exclusive (LOCK_EX|LOCK_NB)
// flock, retrying on EINTR. Returns (false, nil) when another lock holder
// blocks acquisition.
func (l *FileLock) TryLockExclusive() (bool, error) {
	if l == nil {
		return false, ErrInvalidPath
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.file == nil {
		return false, os.ErrClosed
	}
	err := flockFile(l.file, unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		l.locked = true
		return true, nil
	}
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return false, nil
	}
	return false, err
}

// Unlock releases any flock held on this FileLock, retrying on EINTR.
func (l *FileLock) Unlock() error {
	if l == nil {
		return ErrInvalidPath
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.file == nil {
		return os.ErrClosed
	}
	if err := flockFile(l.file, unix.LOCK_UN); err != nil {
		return err
	}
	l.locked = false
	return nil
}

// Close explicitly unlocks the file descriptor (if locked) before closing it so
// an inherited fd in a concurrent child process cannot keep the lock held past
// close. Calling Close multiple times is safe and idempotent.
func (l *FileLock) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.file == nil {
		return nil
	}
	var unlockErr error
	if l.locked {
		unlockErr = flockFile(l.file, unix.LOCK_UN)
		l.locked = false
	}
	closeErr := l.file.Close()
	l.file = nil
	l.closed = true
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}

func flockFile(f *os.File, how int) error {
	rawConn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var flockErr error
	ctrlErr := rawConn.Control(func(fd uintptr) {
		if fd > math.MaxInt {
			flockErr = ErrInvalidPath
			return
		}
		flockErr = flockRetry(int(fd), how)
	})
	if ctrlErr != nil {
		return ctrlErr
	}
	return flockErr
}

func flockRetry(fd int, how int) error {
	for {
		err := unix.Flock(fd, how)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
