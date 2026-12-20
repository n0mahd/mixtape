//go:build darwin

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
		xucred  *unix.Xucred
		sockErr error
	)
	ctrlErr := rawConn.Control(func(fd uintptr) {
		if fd > math.MaxInt {
			sockErr = unix.EBADF
			return
		}
		// Bounds checked against math.MaxInt above.
		xucred, sockErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED) // #nosec G115
	})
	if ctrlErr != nil || sockErr != nil || xucred == nil {
		return 0, false
	}
	return xucred.Uid, true
}
