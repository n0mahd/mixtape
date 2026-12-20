//go:build unix

package safefs

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestFileLockSharedAndExclusiveContention(t *testing.T) {
	t.Parallel()

	lockPath := filepath.Join(t.TempDir(), "state.lock")

	l1, err := OpenFileLock(lockPath)
	if err != nil {
		t.Fatalf("OpenFileLock(l1): %v", err)
	}
	defer func() {
		if closeErr := l1.Close(); closeErr != nil {
			t.Errorf("close l1: %v", closeErr)
		}
	}()

	l2, err := OpenFileLock(lockPath)
	if err != nil {
		t.Fatalf("OpenFileLock(l2): %v", err)
	}
	defer func() {
		if closeErr := l2.Close(); closeErr != nil {
			t.Errorf("close l2: %v", closeErr)
		}
	}()

	l3, err := OpenFileLock(lockPath)
	if err != nil {
		t.Fatalf("OpenFileLock(l3): %v", err)
	}
	defer func() {
		if closeErr := l3.Close(); closeErr != nil {
			t.Errorf("close l3: %v", closeErr)
		}
	}()

	// Lock file permissions must be 0600.
	info, err := os.Stat(lockPath)
	if err != nil {
		t.Fatalf("stat lockPath: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("lock mode = %04o, want 0600", info.Mode().Perm())
	}

	// Two callers can hold shared locks simultaneously.
	if err = l1.LockShared(); err != nil {
		t.Fatalf("l1.LockShared: %v", err)
	}
	ok, err := l2.TryLockShared()
	if err != nil || !ok {
		t.Fatalf("l2.TryLockShared = (%v, %v), want (true, nil)", ok, err)
	}

	// Non-blocking exclusive lock must fail with (false, nil) while shared locks are held.
	ok, err = l3.TryLockExclusive()
	if err != nil || ok {
		t.Fatalf("l3.TryLockExclusive while shared held = (%v, %v), want (false, nil)", ok, err)
	}

	// Blocking exclusive lock waits until both shared locks release.
	acquired := make(chan error, 1)
	go func() {
		acquired <- l3.LockExclusive()
	}()

	select {
	case err = <-acquired:
		t.Fatalf("l3.LockExclusive acquired while l1 and l2 still held shared locks: %v", err)
	case <-time.After(40 * time.Millisecond):
	}

	if err = l1.Unlock(); err != nil {
		t.Fatalf("l1.Unlock: %v", err)
	}
	select {
	case err = <-acquired:
		t.Fatalf("l3.LockExclusive acquired while l2 still held shared lock: %v", err)
	case <-time.After(40 * time.Millisecond):
	}

	if err = l2.Unlock(); err != nil {
		t.Fatalf("l2.Unlock: %v", err)
	}
	select {
	case err = <-acquired:
		if err != nil {
			t.Fatalf("l3.LockExclusive failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("l3.LockExclusive did not unblock after shared locks released")
	}

	// While l3 holds exclusive lock, shared and exclusive trylocks both report contention.
	if ok, err = l1.TryLockShared(); err != nil || ok {
		t.Fatalf("l1.TryLockShared while exclusive held = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err = l2.TryLockExclusive(); err != nil || ok {
		t.Fatalf("l2.TryLockExclusive while exclusive held = (%v, %v), want (false, nil)", ok, err)
	}

	// Closing l3 explicitly unlocks before closing fd, allowing l1 to acquire immediately.
	if err = l3.Close(); err != nil {
		t.Fatalf("l3.Close: %v", err)
	}
	// Second Close is idempotent.
	if err = l3.Close(); err != nil {
		t.Fatalf("second l3.Close: %v", err)
	}
	if ok, err = l1.TryLockExclusive(); err != nil || !ok {
		t.Fatalf("l1.TryLockExclusive after l3.Close = (%v, %v), want (true, nil)", ok, err)
	}
}

func TestFileLockConcurrentMutualExclusionRace(t *testing.T) {
	t.Parallel()

	lockPath := filepath.Join(t.TempDir(), "concurrent.lock")
	const workers = 8
	const iters = 15

	var active atomic.Int32
	var overlap atomic.Bool
	var total atomic.Int32

	var wg sync.WaitGroup
	errCh := make(chan error, workers)

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lock, err := OpenFileLock(lockPath)
			if err != nil {
				errCh <- err
				return
			}
			defer func() {
				if closeErr := lock.Close(); closeErr != nil {
					errCh <- closeErr
				}
			}()

			for range iters {
				if err := lock.LockExclusive(); err != nil {
					errCh <- err
					return
				}
				if active.Add(1) != 1 {
					overlap.Store(true)
				}
				time.Sleep(time.Millisecond)
				total.Add(1)
				active.Add(-1)
				if err := lock.Unlock(); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("worker error: %v", err)
	}
	if overlap.Load() {
		t.Fatal("detected concurrent exclusive lock overlap")
	}
	if got := total.Load(); got != workers*iters {
		t.Fatalf("total critical sections = %d, want %d", got, workers*iters)
	}
}

func TestOpenFileLockRefusesSymlinksAndFIFOs(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	realFile := filepath.Join(dir, "real.lock")
	if err := os.WriteFile(realFile, nil, 0o600); err != nil {
		t.Fatalf("write real.lock: %v", err)
	}
	linkLock := filepath.Join(dir, "link.lock")
	if err := os.Symlink(realFile, linkLock); err != nil {
		t.Fatalf("symlink link.lock: %v", err)
	}
	fifoLock := filepath.Join(dir, "fifo.lock")
	if err := unix.Mkfifo(fifoLock, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	if _, err := OpenFileLock(linkLock); !errors.Is(err, ErrSymlink) {
		t.Fatalf("OpenFileLock(symlink) = %v, want ErrSymlink", err)
	}
	if _, err := OpenFileLock(fifoLock); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("OpenFileLock(fifo) = %v, want ErrNotRegular", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close root: %v", closeErr)
		}
	}()
	if _, err = OpenFileLockInRoot(root, "link.lock"); !errors.Is(err, ErrSymlink) {
		t.Fatalf("OpenFileLockInRoot(symlink) = %v, want ErrSymlink", err)
	}
	lock, err := OpenFileLockInRoot(root, "inroot.lock")
	if err != nil {
		t.Fatalf("OpenFileLockInRoot(inroot.lock): %v", err)
	}
	if err = lock.LockExclusive(); err != nil {
		t.Fatalf("inroot LockExclusive: %v", err)
	}
	if err = lock.Close(); err != nil {
		t.Fatalf("inroot Close: %v", err)
	}
}
