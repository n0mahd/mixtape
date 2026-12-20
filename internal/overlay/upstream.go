//go:build unix

package overlay

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/n0mahd/mixtape/internal/safefs"
)

// RuntimeRelPath is the default relative path from $HOME to T3 Code's runtime state file.
const RuntimeRelPath = ".t3/userdata/server-runtime.json"

const maxServerRuntimeBytes int64 = 64 * 1024

type serverRuntimeJSON struct {
	Origin string `json:"origin"`
}

type cachedOrigin struct {
	mtime  time.Time
	hasMod bool
	origin string
}

// UpstreamOrigin resolves T3 Code's live stock UI origin dynamically from
// ~/.t3/userdata/server-runtime.json (reading ONLY the `origin` field and never
// leaking unrelated fields in errors), or from an explicit fixed origin in tests.
type UpstreamOrigin struct {
	fixed       string
	runtimePath string
	selfPort    uint16

	mu    sync.Mutex
	cache *cachedOrigin
}

// NewUpstreamFromHome creates a dynamic UpstreamOrigin for home/.t3/userdata/server-runtime.json.
func NewUpstreamFromHome(home string, selfPort uint16) *UpstreamOrigin {
	return NewUpstreamFromPath(filepath.Join(home, RuntimeRelPath), selfPort)
}

// NewUpstreamFromPath creates a dynamic UpstreamOrigin for an explicit server-runtime.json path.
func NewUpstreamFromPath(runtimePath string, selfPort uint16) *UpstreamOrigin {
	return &UpstreamOrigin{
		runtimePath: runtimePath,
		selfPort:    selfPort,
	}
}

// NewFixedUpstream creates a static UpstreamOrigin override (for tests).
func NewFixedUpstream(origin string, selfPort uint16) *UpstreamOrigin {
	return &UpstreamOrigin{
		fixed:    strings.TrimRight(origin, "/"),
		selfPort: selfPort,
	}
}

// SetSelfPort updates the bound overlay port used to reject self-proxy loops.
func (u *UpstreamOrigin) SetSelfPort(port uint16) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.selfPort = port
}

// Get returns the current validated loopback or local-interface origin, reloading
// automatically whenever server-runtime.json's mtime changes.
func (u *UpstreamOrigin) Get() (string, error) {
	if u.fixed != "" {
		return u.fixed, nil
	}
	var mtime time.Time
	hasMod := false
	if info, err := os.Stat(u.runtimePath); err == nil {
		mtime = info.ModTime()
		hasMod = true
	}

	u.mu.Lock()
	if u.cache != nil && u.cache.hasMod && hasMod && u.cache.mtime.Equal(mtime) {
		origin := u.cache.origin
		u.mu.Unlock()
		return origin, nil
	}
	u.mu.Unlock()

	return u.Reload()
}

// Reload forces a fresh read and validation of server-runtime.json.
func (u *UpstreamOrigin) Reload() (string, error) {
	if u.fixed != "" {
		return u.fixed, nil
	}
	var mtime time.Time
	hasMod := false
	if info, err := os.Stat(u.runtimePath); err == nil {
		mtime = info.ModTime()
		hasMod = true
	}

	data, err := safefs.ReadBoundedRegular(u.runtimePath, maxServerRuntimeBytes)
	if err != nil {
		return "", fmt.Errorf("t3 code doesn't appear to be running (missing %s)", u.runtimePath)
	}
	// Never include raw JSON bytes in error messages so unrelated fields can never leak.
	var parsed serverRuntimeJSON
	if unmarshalErr := json.Unmarshal(data, &parsed); unmarshalErr != nil || strings.TrimSpace(parsed.Origin) == "" {
		return "", errors.New("t3 code server-runtime.json is missing a valid origin")
	}

	u.mu.Lock()
	selfPort := u.selfPort
	u.mu.Unlock()

	normalized, err := ValidateOrigin(parsed.Origin, selfPort)
	if err != nil {
		return "", err
	}

	u.mu.Lock()
	u.cache = &cachedOrigin{
		mtime:  mtime,
		hasMod: hasMod,
		origin: normalized,
	}
	u.mu.Unlock()

	return normalized, nil
}

func isDisallowedIP(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return true
	}
	if ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	if ip.Is4() {
		b := ip.As4()
		if b == [4]byte{255, 255, 255, 255} {
			return true
		}
	}
	if ip.Is4In6() {
		v4 := ip.Unmap()
		if v4.IsUnspecified() || v4.IsMulticast() || v4.As4() == [4]byte{255, 255, 255, 255} {
			return true
		}
	}
	return false
}

// IsLocalInterfaceIP reports whether ip is a concrete unicast address assigned to a local
// network interface on this host, verified via an ephemeral UDP bind on (ip, 0).
func IsLocalInterfaceIP(ip netip.Addr) bool {
	if isDisallowedIP(ip) {
		return false
	}
	conn, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
	if err != nil {
		return false
	}
	if closeErr := conn.Close(); closeErr != nil {
		_ = closeErr
	}
	return true
}

// ValidateOrigin validates that raw is a clean http:// origin pointing to loopback
// (localhost, 127.0.0.0/8, [::1]) or an explicit IP literal assigned to a local
// network interface on this host, with an explicit non-zero port != selfPort.
func ValidateOrigin(raw string, selfPort uint16) (string, error) {
	return validateOriginWith(raw, selfPort, IsLocalInterfaceIP)
}

func validateOriginWith(raw string, selfPort uint16, isLocal func(netip.Addr) bool) (string, error) {
	const addrErr = "t3 code upstream origin must be a loopback or local interface address"

	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	rest, ok := strings.CutPrefix(trimmed, "http://")
	if !ok {
		return "", errors.New("t3 code upstream origin must use http:// on loopback or a local interface")
	}
	if strings.ContainsAny(rest, "/?#@\\") || strings.ContainsFunc(rest, unicode.IsSpace) {
		return "", errors.New("t3 code upstream origin must be a bare host:port")
	}

	var (
		parsedIP      netip.Addr
		hasIP         bool
		canonicalHost string
		portStr       string
	)
	if v6, isV6 := strings.CutPrefix(rest, "["); isV6 {
		h, tail, hasBracket := strings.Cut(v6, "]:")
		if !hasBracket {
			return "", errors.New("t3 code upstream IPv6 origin must include a port")
		}
		ip, err := netip.ParseAddr(h)
		if err != nil || !ip.Is6() || isDisallowedIP(ip) {
			return "", errors.New(addrErr)
		}
		parsedIP = ip
		hasIP = true
		canonicalHost = "[" + ip.String() + "]"
		portStr = tail
	} else {
		idx := strings.LastIndexByte(rest, ':')
		if idx < 0 {
			return "", errors.New("t3 code upstream origin must include a port")
		}
		h := strings.ToLower(rest[:idx])
		p := rest[idx+1:]
		if h == "localhost" {
			canonicalHost = "127.0.0.1"
			portStr = p
		} else {
			ip, err := netip.ParseAddr(h)
			if err != nil || !ip.Is4() || isDisallowedIP(ip) {
				return "", errors.New(addrErr)
			}
			parsedIP = ip
			hasIP = true
			canonicalHost = ip.String()
			portStr = p
		}
	}

	portNum, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || portNum == 0 {
		return "", errors.New("t3 code upstream origin has an invalid port")
	}
	port := uint16(portNum)
	if selfPort != 0 && port == selfPort {
		return "", errors.New("t3 code upstream origin points to the Mixtape overlay port itself")
	}

	if hasIP && !parsedIP.IsLoopback() && !isLocal(parsedIP) {
		return "", errors.New(addrErr)
	}

	return fmt.Sprintf("http://%s:%d", canonicalHost, port), nil
}
