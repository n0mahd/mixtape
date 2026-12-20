//go:build !linux && !darwin

package tailscale

import "net"

func peerUIDFromUnixConn(_ *net.UnixConn) (uint32, bool) {
	return 0, false
}
