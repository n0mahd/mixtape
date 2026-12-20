//go:build unix

package hub

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func execUpdatedBinary(execPath string, origArgs []string) error {
	if err := ValidateExecBinary(execPath); err != nil {
		return err
	}
	argv := make([]string, 0, len(origArgs)+1)
	argv = append(argv, execPath)
	argv = append(argv, origArgs...)
	return syscall.Exec(execPath, argv, os.Environ()) // #nosec G204,G702 -- execPath verified via SHA-256, probe, and ValidateExecBinary
}

// checkSocketDirPrivate verifies that the socket and its parent directory are
// real (non-symlink) entries owned by the same user and that the parent
// directory denies all group/other permissions (0700), matching
// crates/mixtape-hub/src/lib.rs check_private().
func checkSocketDirPrivate(sockPath string) (uint32, error) {
	dir := filepath.Dir(sockPath)
	sockInfo, err := os.Lstat(sockPath)
	if err != nil {
		return 0, fmt.Errorf("can't inspect %s: %w", dir, err)
	}
	if sockInfo.Mode()&os.ModeSymlink != 0 {
		return 0, fmt.Errorf("%s must not be a symlink", sockPath)
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return 0, fmt.Errorf("can't inspect %s: %w", dir, err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return 0, fmt.Errorf("%s must belong to this user and be closed to others (chmod 700)", dir)
	}
	sockSys, okS := sockInfo.Sys().(*syscall.Stat_t)
	dirSys, okD := dirInfo.Sys().(*syscall.Stat_t)
	if !okS || !okD {
		return 0, fmt.Errorf("can't inspect %s", dir)
	}
	if dirSys.Uid != sockSys.Uid || dirInfo.Mode().Perm()&0o077 != 0 {
		return 0, fmt.Errorf("%s must belong to this user and be closed to others (chmod 700)", dir)
	}
	return sockSys.Uid, nil
}
