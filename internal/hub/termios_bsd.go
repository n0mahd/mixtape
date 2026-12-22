//go:build darwin || freebsd || openbsd || netbsd || dragonfly

package hub

import "golang.org/x/sys/unix"

func termiosIoctls() (getReq, setReq uint, ok bool) {
	return unix.TIOCGETA, unix.TIOCSETA, true
}
