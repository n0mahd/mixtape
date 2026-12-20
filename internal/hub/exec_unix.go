//go:build unix

package hub

import (
	"os"
	"syscall"
)

func execUpdatedBinary(execPath string, origArgs []string) error {
	argv := make([]string, 0, len(origArgs)+1)
	argv = append(argv, execPath)
	argv = append(argv, origArgs...)
	return syscall.Exec(execPath, argv, os.Environ()) // #nosec G204,G702 -- execPath verified via SHA-256 and probe in HubUpdater
}
