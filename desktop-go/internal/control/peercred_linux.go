//go:build linux

package control

import (
	"errors"
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// verifyPeerUID checks the kernel-reported peer UID via SO_PEERCRED on Linux.
func verifyPeerUID(conn *net.UnixConn, expectedUID uint32) error {
	rawConn, err := conn.SyscallConn()
	if err != nil {
		return fmt.Errorf("syscall conn: %w", err)
	}
	var cred *unix.Ucred
	var sockErr error
	if ctrlErr := rawConn.Control(func(fd uintptr) {
		cred, sockErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) // #nosec G115
	}); ctrlErr != nil {
		return fmt.Errorf("control fd: %w", ctrlErr)
	}
	if sockErr != nil {
		return fmt.Errorf("SO_PEERCRED: %w", sockErr)
	}
	if cred == nil {
		return errors.New("SO_PEERCRED returned nil")
	}
	if cred.Uid != expectedUID {
		return fmt.Errorf("peer UID %d does not match expected UID %d", cred.Uid, expectedUID)
	}
	return nil
}

// VerifyUnixPeerUID exports the same-UID SO_PEERCRED check for sibling packages (e.g. IPC).
func VerifyUnixPeerUID(conn *net.UnixConn) error {
	return verifyPeerUID(conn, uint32(os.Geteuid())) // #nosec G115
}
