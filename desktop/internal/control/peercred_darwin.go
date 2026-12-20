//go:build darwin

package control

import (
	"errors"
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// verifyPeerUID checks the kernel-reported peer UID via LOCAL_PEERCRED on macOS.
func verifyPeerUID(conn *net.UnixConn, expectedUID uint32) error {
	rawConn, err := conn.SyscallConn()
	if err != nil {
		return fmt.Errorf("syscall conn: %w", err)
	}
	var cred *unix.Xucred
	var sockErr error
	if ctrlErr := rawConn.Control(func(fd uintptr) {
		cred, sockErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED) // #nosec G115
	}); ctrlErr != nil {
		return fmt.Errorf("control fd: %w", ctrlErr)
	}
	if sockErr != nil {
		return fmt.Errorf("LOCAL_PEERCRED: %w", sockErr)
	}
	if cred == nil {
		return errors.New("LOCAL_PEERCRED returned nil")
	}
	if cred.Uid != expectedUID {
		return fmt.Errorf("peer UID %d does not match expected UID %d", cred.Uid, expectedUID)
	}
	return nil
}

// VerifyUnixPeerUID exports the same-UID LOCAL_PEERCRED check for sibling packages (e.g. IPC).
func VerifyUnixPeerUID(conn *net.UnixConn) error {
	return verifyPeerUID(conn, uint32(os.Geteuid())) // #nosec G115
}
