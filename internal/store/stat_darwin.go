//go:build darwin

package store

import (
	"io/fs"
	"syscall"
)

func extractStatKey(info fs.FileInfo) (StatKey, bool) {
	if info == nil {
		return StatKey{}, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return StatKey{}, false
	}
	return StatKey{
		Dev:     uint64(max(st.Dev, 0)),
		Ino:     st.Ino,
		Size:    uint64(max(info.Size(), 0)),
		Mode:    uint32(st.Mode),
		MtimeNS: st.Mtimespec.Sec*1_000_000_000 + st.Mtimespec.Nsec,
		CtimeNS: st.Ctimespec.Sec*1_000_000_000 + st.Ctimespec.Nsec,
	}, true
}

func extractNlink(info fs.FileInfo) uint64 {
	if info == nil {
		return 0
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0
	}
	return uint64(st.Nlink)
}

func sameDevIno(a, b fs.FileInfo) bool {
	if a == nil || b == nil {
		return false
	}
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	if !okA || !okB || sa == nil || sb == nil {
		return false
	}
	return sa.Dev == sb.Dev && sa.Ino == sb.Ino
}
