package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/n0mahd/mixtape/internal/crypto"
)

// OriginAndRP validates a hub URL and returns its canonical origin
// (`scheme://host[:port]`) and WebAuthn relying-party ID (lowercase host without
// IPv6 brackets). Accepts https:// for any valid host and http:// strictly for
// loopback (localhost, 127.0.0.1, [::1]).
func OriginAndRP(hub string) (origin, rpID string, err error) {
	bad := func() error {
		return fmt.Errorf("%q isn't a hub address like https://mixtape.example.ts.net", hub)
	}
	if hub == "" {
		return "", "", bad()
	}
	for _, r := range hub {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\' {
			return "", "", bad()
		}
	}
	_, rest, hasScheme := strings.Cut(hub, "://")
	if !hasScheme {
		return "", "", bad()
	}
	rawAuthority := rest
	if idx := strings.IndexAny(rawAuthority, "/?#"); idx >= 0 {
		rawAuthority = rawAuthority[:idx]
	}
	if rawAuthority == "" || strings.Contains(rawAuthority, "@") || strings.HasSuffix(rawAuthority, ":") {
		return "", "", bad()
	}

	u, parseErr := url.Parse(hub)
	if parseErr != nil {
		return "", "", bad()
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", "", bad()
	}
	if u.User != nil || u.Host == "" {
		return "", "", bad()
	}
	host := u.Hostname()
	if host == "" {
		return "", "", bad()
	}
	port := u.Port()
	if strings.Contains(rawAuthority, ":") {
		// Reject malformed IPv6 or trailing colon or non-numeric port.
		if strings.HasPrefix(rawAuthority, "[") {
			closeIdx := strings.IndexByte(rawAuthority, ']')
			if closeIdx < 0 {
				return "", "", bad()
			}
			after := rawAuthority[closeIdx+1:]
			if after != "" && (!strings.HasPrefix(after, ":") || port == "") {
				return "", "", bad()
			}
		} else if port == "" {
			return "", "", bad()
		}
	}

	var isLoopback bool
	var canonicalHost string
	if addr, addrErr := netip.ParseAddr(host); addrErr == nil {
		isLoopback = addr == netip.MustParseAddr("127.0.0.1") || addr == netip.MustParseAddr("::1")
		rpID = addr.String()
		if addr.Is6() {
			canonicalHost = "[" + addr.String() + "]"
		} else {
			canonicalHost = addr.String()
		}
	} else {
		domain := strings.ToLower(host)
		if strings.ContainsAny(domain, "[]") {
			return "", "", bad()
		}
		isLoopback = domain == "localhost"
		rpID = domain
		canonicalHost = domain
	}

	if scheme == "http" && !isLoopback {
		return "", "", fmt.Errorf("%q uses plaintext http:// for a non-localhost host; use https:// (or http://localhost:<port> for a local hub)", hub)
	}

	defaultPort := (scheme == "https" && port == "443") || (scheme == "http" && port == "80")
	if port != "" && !defaultPort {
		origin = scheme + "://" + canonicalHost + ":" + port
	} else {
		origin = scheme + "://" + canonicalHost
	}
	return origin, rpID, nil
}

// NowSecs returns the current Unix timestamp in seconds (0 before 1970).
func NowSecs() uint64 {
	now := time.Now().Unix()
	if now < 0 {
		return 0
	}
	return uint64(now)
}

// ApplicableRelease wraps a verified or already-applied release for the apply path.
type ApplicableRelease struct {
	signed   crypto.SignedRelease
	manifest crypto.Manifest
	digest   [32]byte
	trust    crypto.TrustLevel
	reapply  bool
}

// Manifest returns a copy of the verified manifest.
func (a ApplicableRelease) Manifest() crypto.Manifest {
	return a.manifest
}

// Number returns the release number.
func (a ApplicableRelease) Number() uint64 {
	return a.manifest.Number
}

// DigestHex returns the lowercase SHA-256 hex digest of the exact manifest bytes.
func (a ApplicableRelease) DigestHex() string {
	return hex.EncodeToString(a.digest[:])
}

// TrustLevel returns how this release was authorized.
func (a ApplicableRelease) TrustLevel() crypto.TrustLevel {
	return a.trust
}

// Signed returns the original wire SignedRelease.
func (a ApplicableRelease) Signed() crypto.SignedRelease {
	return a.signed
}

// CheckedRelease is the result of verifying a SignedRelease against local state.
type CheckedRelease struct {
	Release ApplicableRelease
	Newer   bool
}

// CheckRelease verifies signed against state at the current wall clock.
func CheckRelease(signed crypto.SignedRelease, state State, hub string) (CheckedRelease, error) {
	return CheckReleaseAt(signed, state, hub, NowSecs())
}

// CheckReleaseAt verifies signed against state at Unix timestamp now.
// An already-applied release (same number and SHA-256 manifest digest) is
// accepted without re-checking its signature so it can be re-applied offline
// or after key rotation.
func CheckReleaseAt(signed crypto.SignedRelease, state State, hub string, now uint64) (CheckedRelease, error) {
	origin, _, err := OriginAndRP(hub)
	if err != nil {
		return CheckedRelease{}, err
	}

	if state.LastApplied != nil && state.LastDigest != nil && signed.Number == *state.LastApplied {
		rawBytes, decErr := crypto.DecodeBase64URL(signed.Manifest)
		if decErr == nil {
			digest := sha256.Sum256(rawBytes)
			if hex.EncodeToString(digest[:]) == *state.LastDigest {
				var m crypto.Manifest
				if jsonErr := json.Unmarshal(rawBytes, &m); jsonErr == nil {
					if m.Number != signed.Number {
						return CheckedRelease{}, fmt.Errorf("it is labelled %d but its manifest says %d", signed.Number, m.Number)
					}
					if chkErr := m.Check(origin, nil); chkErr != nil {
						return CheckedRelease{}, chkErr
					}
					return CheckedRelease{
						Release: ApplicableRelease{
							signed:   signed,
							manifest: m,
							digest:   digest,
							trust:    crypto.TrustLevel{Kind: crypto.TrustKindOwner},
							reapply:  true,
						},
						Newer: false,
					}, nil
				}
			}
		}
	}

	verified, err := crypto.VerifyReleaseAt(signed, origin, state.OwnerKeys, state.LastApplied, now, state.DelegationsNotBefore)
	if err != nil {
		return CheckedRelease{}, formatVerifyReleaseError(signed, state, err)
	}
	return CheckedRelease{
		Release: ApplicableRelease{
			signed:   verified.Signed(),
			manifest: verified.Manifest(),
			digest:   verified.Digest(),
			trust:    verified.TrustLevel(),
		},
		Newer: true,
	}, nil
}

func formatVerifyReleaseError(signed crypto.SignedRelease, state State, err error) error {
	if errors.Is(err, crypto.ErrNotNewer) && state.LastApplied != nil {
		if signed.Number < *state.LastApplied {
			return fmt.Errorf("it is older than update %d, which is already applied (no rollbacks)", *state.LastApplied)
		}
		return fmt.Errorf("it reuses the number %d with different contents", *state.LastApplied)
	}
	if errors.Is(err, crypto.ErrLabelMismatch) {
		if rawBytes, decErr := crypto.DecodeBase64URL(signed.Manifest); decErr == nil {
			var header struct {
				Number uint64 `json:"number"`
			}
			if json.Unmarshal(rawBytes, &header) == nil {
				return fmt.Errorf("it is labelled %d but its manifest says %d", signed.Number, header.Number)
			}
		}
	}
	if isSignatureVerifyError(err) {
		return fmt.Errorf("its signature was refused: %w", err)
	}
	return err
}

func isSignatureVerifyError(err error) bool {
	return errors.Is(err, crypto.ErrNoHub) ||
		errors.Is(err, crypto.ErrUnknownKey) ||
		errors.Is(err, crypto.ErrMalformed) ||
		errors.Is(err, crypto.ErrWrongType) ||
		errors.Is(err, crypto.ErrWrongChallenge) ||
		errors.Is(err, crypto.ErrWrongOrigin) ||
		errors.Is(err, crypto.ErrWrongRP) ||
		errors.Is(err, crypto.ErrNotPresent) ||
		errors.Is(err, crypto.ErrNotVerified) ||
		errors.Is(err, crypto.ErrBadSignature) ||
		errors.Is(err, crypto.ErrDelegationExpired) ||
		errors.Is(err, crypto.ErrDelegationRevoked) ||
		errors.Is(err, crypto.ErrDelegationInvalid) ||
		errors.Is(err, crypto.ErrSignCountReplay)
}

// ScopeCheckManifest enforces Decision 0108 client-side invariants on a
// delegated release: trusted owner passkeys and client_builds may never change
// under a delegated signature.
func ScopeCheckManifest(manifest crypto.Manifest, state State) error {
	if !ownerKeysEqual(manifest.OwnerKeys, state.OwnerKeys) {
		return errors.New("delegated updates cannot add, remove, or modify trusted owner passkeys; tap your passkey on the hub to send this update")
	}
	buildsUnchanged := clientBuildsEqual(manifest.ClientBuilds, state.LastClientBuilds) ||
		(state.LastApplied == nil && len(manifest.ClientBuilds) == 0)
	if !buildsUnchanged {
		return errors.New("this delegated update changes mxtp client builds; tap your passkey on the hub to send this update")
	}
	return nil
}

func ownerKeysEqual(a, b []crypto.OwnerKey) bool {
	return slices.Equal(a, b)
}

func clientBuildsEqual(a, b map[string]crypto.ClientBuild) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || va.SHA256 != vb.SHA256 {
			return false
		}
		aVer := ""
		if va.Version != nil {
			aVer = *va.Version
		}
		bVer := ""
		if vb.Version != nil {
			bVer = *vb.Version
		}
		if aVer != bVer {
			return false
		}
	}
	return true
}

// ClockSyncState reports whether the system wall clock is known synchronized.
type ClockSyncState uint8

const (
	// ClockSyncUnknown means synchronization status could not be determined.
	ClockSyncUnknown ClockSyncState = iota
	// ClockSyncYes means NTP/kernel clock sync is confirmed.
	ClockSyncYes
	// ClockSyncNo means the OS explicitly reports an unsynchronized clock.
	ClockSyncNo
)

// Clock provides wall-clock seconds and synchronization status for release checks.
type Clock struct {
	Now          uint64
	Synchronized func() ClockSyncState
}

// SystemClock returns a Clock reading the host wall clock and cached NTP check.
func SystemClock() Clock {
	syncFn := CachedClockSynchronized
	if SkipClockSyncCheck() {
		syncFn = func() ClockSyncState { return ClockSyncUnknown }
	}
	return Clock{
		Now:          NowSecs(),
		Synchronized: syncFn,
	}
}

// ClockAt returns a deterministic Clock at Unix timestamp now (for tests).
func ClockAt(now uint64) Clock {
	return Clock{
		Now:          now,
		Synchronized: func() ClockSyncState { return ClockSyncUnknown },
	}
}

// SkipClockSyncCheck reports whether MIXTAPE_SKIP_CLOCK_SYNC_CHECK is set.
func SkipClockSyncCheck() bool {
	_, ok := os.LookupEnv("MIXTAPE_SKIP_CLOCK_SYNC_CHECK")
	return ok
}

var (
	clockCacheMu    sync.Mutex
	clockCacheAt    time.Time
	clockCacheState ClockSyncState
	clockCacheValid bool
)

// CachedClockSynchronized checks NTP clock synchronization on Linux via
// timedatectl, caching the answer for 60 seconds.
func CachedClockSynchronized() ClockSyncState {
	if runtime.GOOS != "linux" {
		return ClockSyncUnknown
	}
	clockCacheMu.Lock()
	if clockCacheValid && time.Since(clockCacheAt) < time.Minute {
		st := clockCacheState
		clockCacheMu.Unlock()
		return st
	}
	clockCacheMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "timedatectl", "show", "-p", "NTPSynchronized", "--value").Output()
	st := ClockSyncUnknown
	if err == nil {
		switch strings.TrimSpace(string(out)) {
		case "yes":
			st = ClockSyncYes
		case "no":
			st = ClockSyncNo
		}
	}
	clockCacheMu.Lock()
	clockCacheState = st
	clockCacheAt = time.Now()
	clockCacheValid = true
	clockCacheMu.Unlock()
	return st
}
