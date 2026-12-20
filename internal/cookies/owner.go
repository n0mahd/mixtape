//go:build unix

package cookies

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

const tcpStateListen uint8 = 0x0A

// ProcSocket represents one row from Linux /proc/net/tcp or /proc/net/tcp6.
type ProcSocket struct {
	Local  netip.AddrPort
	Remote netip.AddrPort
	State  uint8
	UID    uint32
}

func parseProcAddr(s string) (netip.AddrPort, bool) {
	ipHex, portHex, ok := strings.Cut(s, ":")
	if !ok {
		return netip.AddrPort{}, false
	}
	portU64, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}
	port := uint16(portU64)

	switch len(ipHex) {
	case 8:
		w, parseErr := strconv.ParseUint(ipHex, 16, 32)
		if parseErr != nil {
			return netip.AddrPort{}, false
		}
		var b [4]byte
		binary.NativeEndian.PutUint32(b[:], uint32(w))
		return netip.AddrPortFrom(netip.AddrFrom4(b), port), true
	case 32:
		var b [16]byte
		for i := range 4 {
			w, parseErr := strconv.ParseUint(ipHex[i*8:i*8+8], 16, 32)
			if parseErr != nil {
				return netip.AddrPort{}, false
			}
			binary.NativeEndian.PutUint32(b[i*4:i*4+4], uint32(w))
		}
		return netip.AddrPortFrom(netip.AddrFrom16(b), port), true
	default:
		return netip.AddrPort{}, false
	}
}

// ParseProcNet parses /proc/net/tcp or /proc/net/tcp6 rows, skipping header and malformed lines.
func ParseProcNet(text string) []ProcSocket {
	lines := strings.Split(text, "\n")
	if len(lines) <= 1 {
		return nil
	}
	var out []ProcSocket
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		local, okL := parseProcAddr(f[1])
		remote, okR := parseProcAddr(f[2])
		stU64, errS := strconv.ParseUint(f[3], 16, 8)
		uidU64, errU := strconv.ParseUint(f[7], 10, 32)
		if !okL || !okR || errS != nil || errU != nil {
			continue
		}
		out = append(out, ProcSocket{
			Local:  local,
			Remote: remote,
			State:  uint8(stU64),
			UID:    uint32(uidU64),
		})
	}
	return out
}

// EffectiveUID extracts the effective UID (second column of "Uid:") from /proc/self/status.
func EffectiveUID(status string) (uint32, bool) {
	for line := range strings.SplitSeq(status, "\n") {
		rest, ok := strings.CutPrefix(line, "Uid:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 2 {
			return 0, false
		}
		uid, err := strconv.ParseUint(fields[1], 10, 32)
		if err != nil {
			return 0, false
		}
		return uint32(uid), true
	}
	return 0, false
}

func v4OrMapped(ip netip.Addr) (netip.Addr, bool) {
	if ip.Is4() {
		return ip, true
	}
	if ip.Is4In6() {
		return ip.Unmap(), true
	}
	return netip.Addr{}, false
}

func reachesLoopback(ip netip.Addr) bool {
	if ip.IsUnspecified() {
		return true
	}
	if a, ok := v4OrMapped(ip); ok {
		return a.IsLoopback() || a.IsUnspecified()
	}
	return false
}

// CheckSockets verifies that every listener on port reachable via 127.0.0.1 and
// (when clientPort is non-nil) the server end of the connection from clientPort
// are owned by me.
func CheckSockets(sockets []ProcSocket, port uint16, clientPort *uint16, me uint32) error {
	otherErr := fmt.Errorf("refusing CDP port %d: owned by another user", port)
	for _, s := range sockets {
		if s.State == tcpStateListen && s.Local.Port() == port && reachesLoopback(s.Local.Addr()) {
			if s.UID != me {
				return otherErr
			}
		}
	}
	if clientPort == nil {
		return nil
	}
	client := *clientPort
	for _, s := range sockets {
		if s.State == tcpStateListen || s.Local.Port() != port || s.Remote.Port() != client {
			continue
		}
		if a, ok := v4OrMapped(s.Remote.Addr()); ok && a.IsLoopback() {
			if s.UID == me {
				return nil
			}
			return otherErr
		}
	}
	return fmt.Errorf("refusing CDP port %d: couldn't tell which user listens on it", port)
}

// LsofUIDs parses UID lines ("u<uid>") from `lsof -F u` output.
func LsofUIDs(out string) []uint32 {
	var uids []uint32
	for line := range strings.SplitSeq(out, "\n") {
		rest, ok := strings.CutPrefix(line, "u")
		if !ok {
			continue
		}
		uid, err := strconv.ParseUint(strings.TrimSpace(rest), 10, 32)
		if err != nil {
			continue
		}
		uids = append(uids, uint32(uid))
	}
	return uids
}

// CheckLsof verifies that lsof reported at least one listener on port and all belong to me.
func CheckLsof(uids []uint32, port uint16, me uint32) error {
	if len(uids) == 0 {
		return fmt.Errorf("refusing CDP port %d: owned by another user", port)
	}
	for _, u := range uids {
		if u != me {
			return fmt.Errorf("refusing CDP port %d: owned by another user", port)
		}
	}
	return nil
}
