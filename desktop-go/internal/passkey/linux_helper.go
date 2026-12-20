//go:build unix

package passkey

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
)

const (
	// HelperBinPath is the root-owned installed path of the Linux Polkit passkey helper.
	HelperBinPath = "/usr/local/libexec/mixtape-passkey-helper"
	// HelperPolicyPath is the root-owned Polkit action policy path (dev.mxtp.passkey.sign).
	HelperPolicyPath = "/usr/share/polkit-1/actions/dev.mxtp.passkey.policy"
	// HelperVaultRoot is the root-only base directory for per-UID isolated vaults.
	HelperVaultRoot = "/var/lib/mixtape-passkey"
	// MaxHelperRequestBytes caps stdin JSON requests to mixtape-passkey-helper (64 KiB).
	MaxHelperRequestBytes = 64 * 1024
	// maxHelperBinBytes caps staged helper binary hashing/installation (64 MiB).
	maxHelperBinBytes = 64 * 1024 * 1024
)

// EmbeddedPolkitPolicy is the canonical Polkit policy embedded at compile time (never read from user-writable disk).
//
//go:embed dev.mxtp.passkey.policy
var EmbeddedPolkitPolicy string

// pinnedHelperSHA256 is an optional compile-time 64-char lowercase hex SHA-256 digest of
// mixtape-passkey-helper injected via:
// -ldflags "-X github.com/n0mahd/mixtape/desktop-go/internal/passkey.pinnedHelperSHA256=<64-hex>"
var pinnedHelperSHA256 string

// HelperSourceKind identifies how a staged helper binary was verified for 1-click install.
type HelperSourceKind string

const (
	// HelperSourceRootOwned is Source A: root-owned system package or root-owned sibling.
	HelperSourceRootOwned HelperSourceKind = "root-owned"
	// HelperSourceDigestPinned is Source B: staged binary verified against compile-time SHA-256.
	HelperSourceDigestPinned HelperSourceKind = "pinned"
)

// StagedHelperSource is a strictly verified helper binary source eligible for pkexec install.
type StagedHelperSource struct {
	Kind           HelperSourceKind
	HelperBin      string
	ExpectedSHA256 string
}

// HelperRequest matches desktop/src/linux_helper.rs HelperRequest JSON wire format.
type HelperRequest struct {
	Op      string          `json:"op"`
	Origin  string          `json:"origin"`
	Options json.RawMessage `json:"options"`
}

// HelperResponse matches desktop/src/linux_helper.rs HelperResponse JSON wire format.
type HelperResponse struct {
	Status     string          `json:"status"`
	Credential json.RawMessage `json:"credential,omitempty"`
	Error      string          `json:"error,omitempty"`
	Code       string          `json:"code,omitempty"`
	DOMName    string          `json:"domName,omitempty"`
}

var installInProgress atomic.Bool

type installGuard struct{}

func acquireInstallGuard() (*installGuard, error) {
	if !installInProgress.CompareAndSwap(false, true) {
		return nil, ErrNotAllowed("Fingerprint setup is already in progress.")
	}
	return &installGuard{}, nil
}

func (g *installGuard) Release() {
	if g != nil {
		installInProgress.Store(false)
	}
}

// SHA256Hex computes the lowercase SHA-256 hex digest of b.
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// EmbeddedPolicySHA256Hex computes the lowercase SHA-256 hex digest of EmbeddedPolkitPolicy.
func EmbeddedPolicySHA256Hex() string {
	return SHA256Hex([]byte(EmbeddedPolkitPolicy))
}

// ParsePinnedSHA256 validates a compile-time MIXTAPE_PASSKEY_HELPER_SHA256 value:
// must be exact 64 lowercase ASCII hex characters.
func ParsePinnedSHA256(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if len(s) != 64 {
		return "", false
	}
	for i := range len(s) {
		b := s[i]
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return "", false
		}
	}
	return s, true
}

// EncodeHelperRequest serializes req and enforces <= MaxHelperRequestBytes BEFORE spawning pkexec.
func EncodeHelperRequest(req HelperRequest) ([]byte, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, ErrStore(fmt.Sprintf("couldn't encode helper request: %v", err))
	}
	if len(payload) > MaxHelperRequestBytes {
		clear(payload)
		return nil, ErrInvalidInput("Passkey request exceeds 64 KiB limit.")
	}
	return payload, nil
}

// VerifyOwnedPathAndAncestors verifies path and EVERY ancestor directory up to / are owned
// by expectedUID, not group- or world-writable (mode & 0o022 == 0), with no untrusted symlinks.
func VerifyOwnedPathAndAncestors(path string, expectedUID uint32, requireExec, allowOwnedSymlinkLeaf bool) bool {
	return verifyOwnedPathDepth(path, expectedUID, requireExec, allowOwnedSymlinkLeaf, 0)
}

func verifyOwnedPathDepth(path string, expectedUID uint32, requireExec, allowOwnedSymlinkLeaf bool, depth int) bool {
	if depth > 4 || !filepath.IsAbs(path) {
		return false
	}
	cleaned := filepath.Clean(path)

	// Walk every ancestor directory up to "/".
	cur := filepath.Dir(cleaned)
	for {
		symInfo, err := os.Lstat(cur)
		if err != nil {
			return false
		}
		st, ok := symInfo.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != expectedUID {
			return false
		}
		if symInfo.Mode()&os.ModeSymlink != 0 {
			targetInfo, err := os.Stat(cur)
			if err != nil {
				return false
			}
			tst, ok := targetInfo.Sys().(*syscall.Stat_t)
			if !ok || !targetInfo.IsDir() || tst.Uid != expectedUID || targetInfo.Mode().Perm()&0o022 != 0 {
				return false
			}
		} else if !symInfo.IsDir() || symInfo.Mode().Perm()&0o022 != 0 {
			return false
		}
		if cur == "/" {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}

	leafInfo, err := os.Lstat(cleaned)
	if err != nil {
		return false
	}
	lst, ok := leafInfo.Sys().(*syscall.Stat_t)
	if !ok || lst.Uid != expectedUID {
		return false
	}
	if leafInfo.Mode()&os.ModeSymlink != 0 {
		if !allowOwnedSymlinkLeaf {
			return false
		}
		canonical, err := filepath.EvalSymlinks(cleaned)
		if err != nil {
			return false
		}
		return verifyOwnedPathDepth(canonical, expectedUID, requireExec, false, depth+1)
	}
	if !leafInfo.Mode().IsRegular() {
		return false
	}
	perm := leafInfo.Mode().Perm()
	if perm&0o022 != 0 {
		return false
	}
	return !requireExec || perm&0o111 != 0
}

// ValidatePinnedStagedBinary validates a Source B digest-pinned staged helper binary:
// absolute path, safe parent dir owned by currentUID or root, O_NOFOLLOW regular executable
// file <= 64 MiB owned by currentUID or root with exact streamed SHA-256 match.
func ValidatePinnedStagedBinary(path string, currentUID uint32, expectedSHA256 string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	if _, ok := ParsePinnedSHA256(expectedSHA256); !ok {
		return false
	}
	parent := filepath.Dir(path)
	pInfo, err := os.Lstat(parent)
	if err != nil {
		return false
	}
	pst, ok := pInfo.Sys().(*syscall.Stat_t)
	if !ok || pInfo.Mode()&os.ModeSymlink != 0 || !pInfo.IsDir() {
		return false
	}
	if (pst.Uid != currentUID && pst.Uid != 0) || pInfo.Mode().Perm()&0o022 != 0 {
		return false
	}

	lInfo, err := os.Lstat(path)
	if err != nil || lInfo.Mode()&os.ModeSymlink != 0 || !lInfo.Mode().IsRegular() {
		return false
	}

	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0) // #nosec G304 -- validated staged helper path
	if err != nil {
		return false
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxHelperBinBytes {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || (st.Uid != currentUID && st.Uid != 0) {
		return false
	}
	perm := info.Mode().Perm()
	if perm&0o022 != 0 || perm&0o111 == 0 {
		return false
	}

	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxHelperBinBytes+1))
	if err != nil || n == 0 || n > maxHelperBinBytes {
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == expectedSHA256
}

// FindVerifiedHelperSourceIn locates a strictly verified Source A (root-owned) or
// Source B (compile-time SHA-256 pinned) helper binary eligible for 1-click GUI installation.
func FindVerifiedHelperSourceIn(exeDir, home string, systemPkgPaths []string, currentUID uint32, pinnedSHA string) (*StagedHelperSource, bool) {
	// Source A: root-owned system package or root-owned sibling of current executable.
	var rootCandidates []string
	if exeDir != "" {
		rootCandidates = append(rootCandidates, filepath.Join(exeDir, "mixtape-passkey-helper"))
	}
	rootCandidates = append(rootCandidates, systemPkgPaths...)
	for _, p := range rootCandidates {
		if VerifyOwnedPathAndAncestors(p, 0, true, false) {
			return &StagedHelperSource{
				Kind:      HelperSourceRootOwned,
				HelperBin: p,
			}, true
		}
	}

	// Source B: compile-time SHA-256 pinned staged binary.
	expected, ok := ParsePinnedSHA256(pinnedSHA)
	if !ok {
		return nil, false
	}
	var pinnedCandidates []string
	if exeDir != "" {
		pinnedCandidates = append(pinnedCandidates, filepath.Join(exeDir, "mixtape-passkey-helper"))
	}
	if home != "" {
		pinnedCandidates = append(pinnedCandidates, filepath.Join(home, ".local", "lib", "mixtape", "passkey-helper", "mixtape-passkey-helper"))
	}
	for _, p := range pinnedCandidates {
		if ValidatePinnedStagedBinary(p, currentUID, expected) {
			return &StagedHelperSource{
				Kind:           HelperSourceDigestPinned,
				HelperBin:      p,
				ExpectedSHA256: expected,
			}, true
		}
	}
	return nil, false
}

func mapHelperError(code, msg string) *Error {
	switch ErrorCode(code) {
	case CodeSecurity:
		return ErrSecurity(msg)
	case CodeInvalidInput:
		return ErrInvalidInput(msg)
	case CodeNotSupported:
		return ErrNotSupported(msg)
	case CodeInvalidState:
		return ErrInvalidState(msg)
	case CodeNoLocalCredential:
		return ErrNoLocalCredential()
	case CodeNotAllowed:
		return ErrNotAllowed(msg)
	case CodeStoreError:
		return ErrStore(msg)
	default:
		return ErrStore(msg)
	}
}
