//go:build linux

package hub

import "golang.org/x/sys/unix"

func termiosIoctls() (getReq, setReq uint, ok bool) {
	return unix.TCGETS, unix.TCSETS, true
}
