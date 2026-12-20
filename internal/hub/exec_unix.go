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

// checkSocketDirPrivate verifies that the socket's parent directory belongs to
// the same user as the socket and denies all group/other permissions (0700),
// matching crates/mixtape-hub/src/lib.rs check_private().
func checkSocketDirPrivate(sockPath string) (uint32, error) {
	dir := filepath.Dir(sockPath)
	sockInfo, err := os.Stat(sockPath)
	if err != nil {
		return 0, fmt.Errorf("can't inspect %s: %w", dir, err)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		return 0, fmt.Errorf("can't inspect %s: %w", dir, err)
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
