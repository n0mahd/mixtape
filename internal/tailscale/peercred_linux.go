//go:build linux

package tailscale

import (
	"math"
	"net"

	"golang.org/x/sys/unix"
)

func peerUIDFromUnixConn(uc *net.UnixConn) (uint32, bool) {
	rawConn, err := uc.SyscallConn()
	if err != nil {
		return 0, false
	}
	var (
		ucred   *unix.Ucred
		sockErr error
	)
	ctrlErr := rawConn.Control(func(fd uintptr) {
		if fd > math.MaxInt {
			sockErr = unix.EBADF
			return
		}
		// Bounds checked against math.MaxInt above.
		ucred, sockErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) // #nosec G115
	})
	if ctrlErr != nil || sockErr != nil || ucred == nil {
		return 0, false
	}
	return ucred.Uid, true
}
