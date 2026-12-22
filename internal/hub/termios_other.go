//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly

package hub

func termiosIoctls() (getReq, setReq uint, ok bool) {
	return 0, 0, false
}
