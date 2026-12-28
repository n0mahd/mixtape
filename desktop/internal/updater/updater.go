//go:build unix

// Package updater implements Mixtape Desktop's fail-closed in-app self-updater:
//   - HTTPS-only GitHub releases/latest resolution with strict per-hop redirect validation.
//   - Fail-closed SHA256SUMS verification before inspecting or extracting any archive bytes.
//   - Strict two-pass POSIX/PAX tar.gz validator (zero symlinks, hardlinks, .., absolute
//     paths, PAX linkpath, ._*, duplicates, 150 MiB / 256 MiB / 512-entry caps).
//   - Pre-download writability probe, same-FS 0700 staging, atomic swap + rollback.
//   - Clean control-socket release/rebind and detached relaunch.
package updater

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// MaxArchiveBytes is the hard cap on downloaded Desktop archive size (150 MiB).
	MaxArchiveBytes int64 = 150 * 1024 * 1024
	// MaxExtractedBytes is the hard cap on uncompressed tar payload size (256 MiB).
	MaxExtractedBytes int64 = 256 * 1024 * 1024
	// MaxArchiveEntries caps the total number of tar entries in a Desktop release archive.
	MaxArchiveEntries = 512
	// MaxTextBytes caps downloaded metadata files like SHA256SUMS (256 KiB).
	MaxTextBytes int64 = 256 * 1024
	// MaxSigBytes caps downloaded armored SSHSIG signatures (SHA256SUMS.sig).
	MaxSigBytes int64 = mcrypto.MaxPublicReleaseSigBytes

	// GitHubReleasesLatest is the canonical GitHub Releases latest endpoint.
	GitHubReleasesLatest = "https://github.com/n0mahd/mixtape/releases/latest"
	// GitHubReleaseTagPrefix is the canonical release tag URL prefix.
	GitHubReleaseTagPrefix = "https://github.com/n0mahd/mixtape/releases/tag/"
	// GitHubReleaseDownloadPrefix is the canonical release asset download prefix.
	GitHubReleaseDownloadPrefix = "https://github.com/n0mahd/mixtape/releases/download/"

	metaTimeout    = 20 * time.Second
	archiveTimeout = 180 * time.Second
	maxRedirects   = 5
)

// AppVersion can be stamped at build time via:
// -ldflags "-X github.com/n0mahd/mixtape/desktop/internal/updater.AppVersion=0.1.5"
var AppVersion = "0.1.0"

// CurrentVersion returns the normalized build version string without any leading "v".
func CurrentVersion() string {
	v := strings.TrimSpace(AppVersion)
	v = strings.TrimPrefix(v, "v")
	v = strings.TrimPrefix(v, "V")
	if v == "" {
		return "0.1.0"
	}
	return v
}

// IsBackgroundCheckDisabled reports whether MIXTAPE_DISABLE_UPDATE_CHECK disables background checks.
func IsBackgroundCheckDisabled() bool {
	v := strings.TrimSpace(os.Getenv("MIXTAPE_DISABLE_UPDATE_CHECK"))
	return v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
}

// SemVer is a strict numeric MAJOR.MINOR.PATCH[-prerelease] semantic version.
type SemVer struct {
	Major uint64
	Minor uint64
	Patch uint64
	Pre   string
}

// ParseSemVer parses a strict MAJOR.MINOR.PATCH[-prerelease][+build] string.
func ParseSemVer(raw string) (SemVer, bool) {
	if raw == "" {
		return SemVer{}, false
	}
	for i := range len(raw) {
		b := raw[i]
		if b <= 0x20 || b == 0x7f {
			return SemVer{}, false
		}
	}
	s := raw
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	if head, build, hasBuild := strings.Cut(s, "+"); hasBuild {
		if !validSemVerIdentList(build) {
			return SemVer{}, false
		}
		s = head
	}
	var pre string
	if core, p, hasPre := strings.Cut(s, "-"); hasPre {
		if !validSemVerIdentList(p) {
			return SemVer{}, false
		}
		s = core
		pre = p
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return SemVer{}, false
	}
	maj, ok1 := parseNumericPart(parts[0])
	min, ok2 := parseNumericPart(parts[1])
	pat, ok3 := parseNumericPart(parts[2])
	if !ok1 || !ok2 || !ok3 {
		return SemVer{}, false
	}
	return SemVer{Major: maj, Minor: min, Patch: pat, Pre: pre}, true
}

func validSemVerIdentList(s string) bool {
	if s == "" {
		return false
	}
	for id := range strings.SplitSeq(s, ".") {
		if id == "" {
			return false
		}
		for i := range len(id) {
			b := id[i]
			ok := (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '-'
			if !ok {
				return false
			}
		}
	}
	return true
}

func parseNumericPart(part string) (uint64, bool) {
	if part == "" {
		return 0, false
	}
	for i := range len(part) {
		if part[i] < '0' || part[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(part, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// Compare compares v against other (-1 if v < other, 0 if equal, +1 if v > other).
func (v SemVer) Compare(other SemVer) int {
	if v.Major != other.Major {
		if v.Major < other.Major {
			return -1
		}
		return 1
	}
	if v.Minor != other.Minor {
		if v.Minor < other.Minor {
			return -1
		}
		return 1
	}
	if v.Patch != other.Patch {
		if v.Patch < other.Patch {
			return -1
		}
		return 1
	}
	if v.Pre == "" && other.Pre == "" {
		return 0
	}
	if v.Pre == "" {
		return 1
	}
	if other.Pre == "" {
		return -1
	}
	aParts := strings.Split(v.Pre, ".")
	bParts := strings.Split(other.Pre, ".")
	n := min(len(aParts), len(bParts))
	for i := range n {
		an, aNum := parseNumericPart(aParts[i])
		bn, bNum := parseNumericPart(bParts[i])
		switch {
		case aNum && bNum:
			if an < bn {
				return -1
			}
			if an > bn {
				return 1
			}
		case aNum && !bNum:
			return -1
		case !aNum && bNum:
			return 1
		default:
			if aParts[i] < bParts[i] {
				return -1
			}
			if aParts[i] > bParts[i] {
				return 1
			}
		}
	}
	if len(aParts) < len(bParts) {
		return -1
	}
	if len(aParts) > len(bParts) {
		return 1
	}
	return 0
}

// IsNewer reports whether candidate is strictly newer than current (never offers downgrades).
func IsNewer(current, candidate string) bool {
	cur, ok1 := ParseSemVer(current)
	cand, ok2 := ParseSemVer(candidate)
	if !ok1 || !ok2 {
		return false
	}
	return cand.Compare(cur) > 0
}

// NormalizeVersionDisplay strips an optional leading v/V for consistent display strings.
func NormalizeVersionDisplay(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		return s[1:]
	}
	return s
}

// UpdateState is the lifecycle state of Mixtape Desktop's self-updater.
type UpdateState string

// Standard lifecycle states for Mixtape Desktop's self-updater.
const (
	StateIdle           UpdateState = "idle"
	StateChecking       UpdateState = "checking"
	StateUpToDate       UpdateState = "up_to_date"
	StateAvailable      UpdateState = "available"
	StateDownloading    UpdateState = "downloading"
	StateInstalling     UpdateState = "installing"
	StateReadyToRestart UpdateState = "ready_to_restart"
	StateUnsupported    UpdateState = "unsupported"
	StateError          UpdateState = "error"
)

// UpdateStatus matches desktop/src/updater.rs UpdateStatus JSON wire format verbatim.
type UpdateStatus struct {
	State             UpdateState `json:"state"`
	CurrentVersion    string      `json:"current_version"`
	LatestVersion     *string     `json:"latest_version"`
	ReleaseURL        *string     `json:"release_url"`
	AssetName         *string     `json:"asset_name"`
	CheckedAtUnix     *uint64     `json:"checked_at_unix"`
	Message           *string     `json:"message"`
	Error             *string     `json:"error"`
	CanSelfUpdate     bool        `json:"can_self_update"`
	CanRestart        bool        `json:"can_restart"`
	UnsupportedReason *string     `json:"unsupported_reason"`
}

// DesktopPlatform identifies a supported self-update OS/arch target.
type DesktopPlatform string

// Supported Desktop self-update platforms.
const (
	PlatformLinuxX8664   DesktopPlatform = "linux-x86_64"
	PlatformLinuxAarch64 DesktopPlatform = "linux-aarch64"
	PlatformMacosX8664   DesktopPlatform = "macos-x86_64"
	PlatformMacosAarch64 DesktopPlatform = "macos-aarch64"
)

// CurrentPlatform detects the current OS/arch for Desktop self-updates.
func CurrentPlatform() (DesktopPlatform, error) {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "linux/amd64":
		return PlatformLinuxX8664, nil
	case "linux/arm64":
		return PlatformLinuxAarch64, nil
	case "darwin/amd64":
		return PlatformMacosX8664, nil
	case "darwin/arm64":
		return PlatformMacosAarch64, nil
	default:
		return "", fmt.Errorf("in-app updates aren't available for %s (%s). Download the latest release from GitHub", runtime.GOOS, runtime.GOARCH)
	}
}

// AssetName returns the exact GitHub release archive filename for platform.
func (p DesktopPlatform) AssetName() string {
	switch p {
	case PlatformLinuxX8664:
		return "mixtape-desktop-linux-x86_64.tar.gz"
	case PlatformLinuxAarch64:
		return "mixtape-desktop-linux-aarch64.tar.gz"
	case PlatformMacosX8664:
		return "Mixtape-macos-x86_64.app.tar.gz"
	case PlatformMacosAarch64:
		return "Mixtape-macos-aarch64.app.tar.gz"
	default:
		return ""
	}
}

// IsMacOS reports whether p packages a macOS .app bundle.
func (p DesktopPlatform) IsMacOS() bool {
	return p == PlatformMacosX8664 || p == PlatformMacosAarch64
}

// IsLinux reports whether p packages a Linux desktop tarball.
func (p DesktopPlatform) IsLinux() bool {
	return p == PlatformLinuxX8664 || p == PlatformLinuxAarch64
}

// ResolvedRelease is validated GitHub release metadata.
type ResolvedRelease struct {
	Tag          string
	DownloadBase string
	ReleaseURL   string
}

// InstallTargetKind distinguishes Linux binary installs from macOS .app bundles.
type InstallTargetKind int

// Supported on-disk installation target layouts.
const (
	TargetLinuxBinary InstallTargetKind = iota + 1
	TargetMacosAppBundle
)

// InstallTarget is a validated on-disk installation location eligible for atomic swap.
type InstallTarget struct {
	Kind       InstallTargetKind
	ExePath    string
	InstallDir string
	BundlePath string
	ParentDir  string
	Home       string
}

// StagingParent returns the parent directory on the same filesystem used for 0700 staging.
func (t InstallTarget) StagingParent() string {
	if t.Kind == TargetMacosAppBundle {
		return t.ParentDir
	}
	return t.InstallDir
}

// RelaunchTarget identifies what RestartToUpdate launches after releasing the control socket.
type RelaunchTarget struct {
	IsMacosBundle bool
	Path          string
}

// RelaunchTarget converts InstallTarget into a RelaunchTarget.
func (t InstallTarget) RelaunchTarget() RelaunchTarget {
	if t.Kind == TargetMacosAppBundle {
		return RelaunchTarget{IsMacosBundle: true, Path: t.BundlePath}
	}
	return RelaunchTarget{IsMacosBundle: false, Path: t.ExePath}
}

// SpawnRelaunch launches the updated executable or macOS .app bundle detached.
// Callers MUST release the single-instance Unix control socket BEFORE invoking this.
func SpawnRelaunch(target RelaunchTarget) error {
	if target.IsMacosBundle {
		return runMacosOpen("/usr/bin/open", target.Path)
	}
	cmd := exec.CommandContext(context.Background(), target.Path) // #nosec G204 -- verified installed executable path
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("couldn't relaunch %s: %w", target.Path, err)
	}
	return nil
}

func runMacosOpen(openBin, bundlePath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, openBin, "-n", bundlePath) // #nosec G204 -- fixed /usr/bin/open -n
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			return fmt.Errorf("couldn't relaunch %s: %s", bundlePath, detail)
		}
		return fmt.Errorf("couldn't relaunch %s: %w", bundlePath, err)
	}
	return nil
}

// ProbeDirWritable verifies dir is a regular non-symlink directory writable by this user
// BEFORE downloading a single byte.
func ProbeDirWritable(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("couldn't inspect %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("install folder %s isn't a regular directory", dir)
	}
	probe := randomTmpPath(dir, "mixtape-update-probe")
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- generated temp probe in verified dir
	if err != nil {
		return fmt.Errorf("desktop app is installed in %s, which isn't writable by your account. Update it through your package manager or download the latest release manually", dir)
	}
	if closeErr := f.Close(); closeErr != nil {
		_ = closeErr
	}
	if rmErr := os.Remove(probe); rmErr != nil {
		_ = rmErr
	}
	return nil
}

// DetectInstallTarget validates currentExe's layout and writability on platform.
func DetectInstallTarget(currentExe string, platform DesktopPlatform, home string) (InstallTarget, error) {
	realExe, err := filepath.EvalSymlinks(currentExe)
	if err != nil {
		return InstallTarget{}, fmt.Errorf("couldn't resolve the running Mixtape Desktop binary %s: %w", currentExe, err)
	}
	realExe, err = filepath.Abs(realExe)
	if err != nil {
		return InstallTarget{}, fmt.Errorf("couldn't resolve absolute path of %s: %w", realExe, err)
	}
	exeInfo, err := os.Lstat(realExe)
	if err != nil {
		return InstallTarget{}, fmt.Errorf("couldn't inspect %s: %w", realExe, err)
	}
	if exeInfo.Mode()&os.ModeSymlink != 0 || !exeInfo.Mode().IsRegular() {
		return InstallTarget{}, fmt.Errorf("running executable %s isn't a regular file, so in-app updates are disabled", realExe)
	}

	if platform.IsMacOS() {
		macosDir := filepath.Dir(realExe)
		contentsDir := filepath.Dir(macosDir)
		bundlePath := filepath.Dir(contentsDir)
		isBundle := filepath.Base(macosDir) == "MacOS" &&
			filepath.Base(contentsDir) == "Contents" &&
			strings.EqualFold(filepath.Ext(bundlePath), ".app")
		if !isBundle {
			return InstallTarget{}, errors.New("in-app updates require running Mixtape from a Mixtape.app bundle (not a standalone development binary)")
		}
		if strings.Contains(bundlePath, "/AppTranslocation/") {
			return InstallTarget{}, errors.New("bundle Mixtape.app is running from a read-only macOS App Translocation folder. Move Mixtape.app to /Applications or ~/Applications to enable in-app updates")
		}
		bInfo, bErr := os.Lstat(bundlePath)
		if bErr != nil {
			return InstallTarget{}, fmt.Errorf("couldn't inspect %s: %w", bundlePath, bErr)
		}
		if bInfo.Mode()&os.ModeSymlink != 0 || !bInfo.IsDir() {
			return InstallTarget{}, fmt.Errorf("refusing to replace symlink or non-directory at %s", bundlePath)
		}
		parentDir := filepath.Dir(bundlePath)
		if err := ProbeDirWritable(parentDir); err != nil {
			return InstallTarget{}, fmt.Errorf("bundle Mixtape.app is installed in %s, which isn't writable by your account. Move Mixtape.app to ~/Applications or download the latest release manually", parentDir)
		}
		return InstallTarget{
			Kind:       TargetMacosAppBundle,
			ExePath:    realExe,
			BundlePath: bundlePath,
			ParentDir:  parentDir,
			Home:       home,
		}, nil
	}

	installDir := filepath.Dir(realExe)
	if err := ProbeDirWritable(installDir); err != nil {
		return InstallTarget{}, err
	}
	return InstallTarget{
		Kind:       TargetLinuxBinary,
		ExePath:    realExe,
		InstallDir: installDir,
		Home:       home,
	}, nil
}

// VerifyReleaseFunc verifies SHA256SUMS against SHA256SUMS.sig for expectedTag.
type VerifyReleaseFunc func(sumsBytes, sigBytes []byte, expectedTag string) (string, error)

// ErrReleaseSignature indicates public release signature verification failed.
var ErrReleaseSignature = errors.New("release signature verification failed")

type releaseSigError struct {
	msg   string
	cause error
}

func (e *releaseSigError) Error() string { return e.msg }

func (e *releaseSigError) Unwrap() []error {
	if e.cause == nil {
		return []error{ErrReleaseSignature}
	}
	return []error{ErrReleaseSignature, e.cause}
}

// FormatReleaseSigError returns a plain-English error wrapping ErrReleaseSignature
// and the underlying crypto sentinel error.
func FormatReleaseSigError(tag string, err error) error {
	switch {
	case errors.Is(err, mcrypto.ErrReleaseSigUntrustedKey):
		return &releaseSigError{
			msg:   "Release signature verification failed: SHA256SUMS.sig was not signed by a trusted Mixtape release key. Nothing was changed.",
			cause: err,
		}
	case errors.Is(err, mcrypto.ErrReleaseSigTagMismatch):
		return &releaseSigError{
			msg:   fmt.Sprintf("Release signature verification failed: signed SHA256SUMS does not match expected release %s. Nothing was changed.", tag),
			cause: err,
		}
	case errors.Is(err, mcrypto.ErrReleaseSigExpiredKey):
		return &releaseSigError{
			msg:   "Release signature verification failed: the signing key used for SHA256SUMS.sig has expired. Nothing was changed.",
			cause: err,
		}
	case errors.Is(err, mcrypto.ErrReleaseSigNoTrustedKeys):
		return &releaseSigError{
			msg:   "Release signature verification failed: no trusted Mixtape release keys are configured. Nothing was changed.",
			cause: err,
		}
	default:
		return &releaseSigError{
			msg:   "Release signature verification failed: SHA256SUMS.sig is invalid or SHA256SUMS was modified. Nothing was changed.",
			cause: err,
		}
	}
}

// ParseSHA256SUMSStrict parses a SHA256SUMS manifest into filename -> lowercase
// 64-hex SHA-256 digest, cleanly skipping blank and `#` comment lines (such as
// `# mixtape-release: <tag>`) while rejecting malformed or duplicate lines.
func ParseSHA256SUMSStrict(text string) (map[string]string, error) {
	out := make(map[string]string)
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, errors.New("malformed line in SHA256SUMS")
		}
		digest := fields[0]
		if !isSHA256Hex(digest) {
			return nil, errors.New("invalid SHA-256 digest in SHA256SUMS")
		}
		name := strings.TrimPrefix(strings.TrimPrefix(fields[1], "*"), "./")
		if name == "" {
			return nil, errors.New("empty filename in SHA256SUMS")
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("duplicate SHA256SUMS entry for %s", name)
		}
		out[name] = strings.ToLower(digest)
	}
	return out, nil
}

// ParseSHA256SUMSEntry parses a SHA256SUMS manifest and requires an exact
// "<64-hex>  <assetName>" or "<64-hex> *<assetName>" entry matching assetName.
func ParseSHA256SUMSEntry(text, assetName string) (string, bool) {
	if assetName == "" {
		return "", false
	}
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		digest := fields[0]
		if !isSHA256Hex(digest) {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(fields[1], "*"), "./")
		if name == assetName {
			return strings.ToLower(digest), true
		}
	}
	return "", false
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		ok := (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
		if !ok {
			return false
		}
	}
	return true
}

func isSafeReleaseTag(tag string) bool {
	if tag == "" || tag == "." || tag == ".." {
		return false
	}
	for i := range len(tag) {
		b := tag[i]
		ok := (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '.' || b == '-' || b == '_'
		if !ok {
			return false
		}
	}
	return true
}

// ValidateHTTPSURL enforces strict HTTPS-only URLs without credentials, fragments, or control chars.
func ValidateHTTPSURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("invalid download URL")
	}
	for i := range len(raw) {
		if raw[i] <= 0x20 || raw[i] == 0x7f {
			return nil, errors.New("invalid download URL")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("invalid download URL")
	}
	if u.User != nil || u.Fragment != "" {
		return nil, errors.New("download URL must not include credentials or fragments")
	}
	if u.Hostname() == "" {
		return nil, errors.New("download URL has no host")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, fmt.Errorf("refusing non-HTTPS update URL scheme %q (must use https://)", u.Scheme)
	}
	return u, nil
}

// CanonicalHTTPSAuthority returns the canonical lowercase "host:port" for an HTTPS URL,
// defaulting an omitted port to "443".
func CanonicalHTTPSAuthority(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

func normalizeOverrideAuthority(overrideAuthority string) (string, bool) {
	trimmed := strings.TrimSpace(overrideAuthority)
	if trimmed == "" {
		return "", false
	}
	if host, port, err := net.SplitHostPort(trimmed); err == nil {
		if host == "" || port == "" {
			return "", false
		}
		return net.JoinHostPort(strings.ToLower(host), port), true
	}
	if strings.Contains(trimmed, ":") {
		return "", false
	}
	return net.JoinHostPort(strings.ToLower(trimmed), "443"), true
}

// IsAllowedReleaseHost checks whether host is an allowed GitHub release host or matches overrideHost.
func IsAllowedReleaseHost(host, overrideHost string) bool {
	h := strings.ToLower(host)
	if overrideHost != "" {
		return h == strings.ToLower(overrideHost)
	}
	switch h {
	case "github.com",
		"objects.githubusercontent.com",
		"release-assets.githubusercontent.com",
		"github-releases.githubusercontent.com":
		return true
	default:
		return false
	}
}

// ValidateReleaseURL enforces strict HTTPS-only URLs and pins either:
//   - allowlisted GitHub release hosts on port 443 (empty or "443") when overrideAuthority is empty, or
//   - exact canonical host:port matching when overrideAuthority is configured.
func ValidateReleaseURL(rawURL, overrideAuthority string) (*url.URL, error) {
	u, err := ValidateHTTPSURL(rawURL)
	if err != nil {
		return nil, err
	}
	if overrideAuthority != "" {
		expected, ok := normalizeOverrideAuthority(overrideAuthority)
		if !ok {
			return nil, fmt.Errorf("invalid release override authority %q", overrideAuthority)
		}
		got := CanonicalHTTPSAuthority(u)
		if got != expected {
			return nil, fmt.Errorf("refusing disallowed release host/port %q (expected %q)", got, expected)
		}
		return u, nil
	}
	if port := u.Port(); port != "" && port != "443" {
		return nil, fmt.Errorf("refusing non-443 port %q on GitHub release host %q", port, u.Hostname())
	}
	if !IsAllowedReleaseHost(u.Hostname(), "") {
		return nil, fmt.Errorf("refusing disallowed host %q", u.Hostname())
	}
	return u, nil
}

// ExtractReleaseFromEffectiveURL extracts release metadata strictly pinned to
// https://github.com/n0mahd/mixtape/releases/tag/<tag> (or <overrideBase>/releases/tag/<tag>).
func ExtractReleaseFromEffectiveURL(effective, overrideBase string) (ResolvedRelease, bool) {
	trimmed := strings.TrimSpace(effective)
	if overrideBase != "" {
		base := strings.TrimRight(strings.TrimSpace(overrideBase), "/")
		u, err := ValidateHTTPSURL(base)
		if err != nil || u.RawQuery != "" {
			return ResolvedRelease{}, false
		}
		tagPrefix := base + "/releases/tag/"
		rest, ok := strings.CutPrefix(trimmed, tagPrefix)
		if !ok {
			return ResolvedRelease{}, false
		}
		tag := rest
		if idx := strings.IndexAny(tag, "?/#"); idx != -1 {
			tag = tag[:idx]
		}
		if !isSafeReleaseTag(tag) {
			return ResolvedRelease{}, false
		}
		return ResolvedRelease{
			Tag:          tag,
			DownloadBase: base + "/releases/download/" + tag,
			ReleaseURL:   tagPrefix + tag,
		}, true
	}

	rest, ok := strings.CutPrefix(trimmed, GitHubReleaseTagPrefix)
	if !ok {
		return ResolvedRelease{}, false
	}
	tag := rest
	if idx := strings.IndexAny(tag, "?/#"); idx != -1 {
		tag = tag[:idx]
	}
	if !isSafeReleaseTag(tag) {
		return ResolvedRelease{}, false
	}
	return ResolvedRelease{
		Tag:          tag,
		DownloadBase: GitHubReleaseDownloadPrefix + tag,
		ReleaseURL:   GitHubReleaseTagPrefix + tag,
	}, true
}

// NewStrictHTTPClient constructs an HTTPS-only TLS 1.2+ HTTP client that validates EVERY
// redirect hop against ValidateReleaseURL (port-443 GitHub allowlist or exact override host:port,
// max 5 redirects).
func NewStrictHTTPClient(baseTransport http.RoundTripper, overrideAuthority string, timeout time.Duration) *http.Client {
	tr := baseTransport
	if tr == nil {
		tr = &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
			},
			ForceAttemptHTTP2: true,
		}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return errors.New("too many redirects while fetching update")
			}
			if _, err := ValidateReleaseURL(req.URL.String(), overrideAuthority); err != nil {
				return fmt.Errorf("refusing redirect to %q: %w", req.URL.String(), err)
			}
			return nil
		},
	}
}

// ResolveRelease resolves the latest Mixtape release via HTTPS redirect (or MIXTAPE_RELEASE_URL override).
func ResolveRelease(ctx context.Context, transport http.RoundTripper, overrideURL string) (ResolvedRelease, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(overrideURL), "/")
	if trimmed != "" {
		u, err := ValidateHTTPSURL(trimmed)
		if err != nil {
			return ResolvedRelease{}, errors.New("release URL override (MIXTAPE_RELEASE_URL) must use https://")
		}
		if base, isLatest := strings.CutSuffix(trimmed, "/releases/latest"); isLatest {
			bu, bErr := ValidateHTTPSURL(base)
			if bErr != nil || bu.RawQuery != "" {
				return ResolvedRelease{}, errors.New("release URL override (MIXTAPE_RELEASE_URL) must use https:// without query parameters")
			}
			return resolveViaRedirect(ctx, transport, trimmed, base, CanonicalHTTPSAuthority(bu))
		}
		segs := strings.Split(strings.Trim(u.Path, "/"), "/")
		last := ""
		if len(segs) > 0 {
			last = segs[len(segs)-1]
		}
		tag := ""
		if isSafeReleaseTag(last) {
			tag = last
		}
		relURL := trimmed
		if strings.HasPrefix(trimmed, GitHubReleaseDownloadPrefix) && tag != "" {
			relURL = GitHubReleaseTagPrefix + tag
		}
		return ResolvedRelease{
			Tag:          tag,
			DownloadBase: trimmed,
			ReleaseURL:   relURL,
		}, nil
	}
	return resolveViaRedirect(ctx, transport, GitHubReleasesLatest, "", "")
}

func resolveViaRedirect(ctx context.Context, transport http.RoundTripper, latestURL, overrideBase, overrideAuthority string) (ResolvedRelease, error) {
	u, err := ValidateReleaseURL(latestURL, overrideAuthority)
	if err != nil {
		return ResolvedRelease{}, err
	}
	client := NewStrictHTTPClient(transport, overrideAuthority, 30*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u.String(), nil) // #nosec G704 -- validated HTTPS allowlisted release URL
	if err != nil {
		return ResolvedRelease{}, fmt.Errorf("build release check request: %w", err)
	}
	req.Header.Set("User-Agent", "MixtapeDesktop-Updater")
	resp, err := client.Do(req) // #nosec G704 -- per-hop strict HTTPS/host/port allowlist enforced by CheckRedirect
	if err != nil {
		return ResolvedRelease{}, fmt.Errorf("couldn't reach GitHub to find the latest Mixtape release: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ResolvedRelease{}, fmt.Errorf("release check returned HTTP %d", resp.StatusCode)
	}
	effective := resp.Request.URL.String()
	resolved, ok := ExtractReleaseFromEffectiveURL(effective, overrideBase)
	if !ok {
		return ResolvedRelease{}, fmt.Errorf("refusing unexpected release redirect target %q", effective)
	}
	return resolved, nil
}

func downloadBytes(ctx context.Context, transport http.RoundTripper, rawURL, overrideAuthority string, maxBytes int64) ([]byte, error) {
	u, err := ValidateReleaseURL(rawURL, overrideAuthority)
	if err != nil {
		return nil, err
	}
	client := NewStrictHTTPClient(transport, overrideAuthority, metaTimeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response exceeded %d bytes", maxBytes)
	}
	return data, nil
}

func downloadText(ctx context.Context, transport http.RoundTripper, rawURL, overrideAuthority string, maxBytes int64) (string, error) {
	data, err := downloadBytes(ctx, transport, rawURL, overrideAuthority, maxBytes)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func downloadFileWithSHA256(ctx context.Context, transport http.RoundTripper, rawURL, overrideAuthority, destPath string, maxBytes int64) (int64, string, error) {
	u, err := ValidateReleaseURL(rawURL, overrideAuthority)
	if err != nil {
		return 0, "", err
	}
	client := NewStrictHTTPClient(transport, overrideAuthority, archiveTimeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return 0, "", fmt.Errorf("http %d", resp.StatusCode)
	}

	f, err := os.OpenFile(destPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- private staging file
	if err != nil {
		return 0, "", err
	}
	cleanup := true
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			_ = closeErr
		}
		if cleanup {
			if rmErr := os.Remove(destPath); rmErr != nil {
				_ = rmErr
			}
		}
	}()

	h := sha256.New()
	limited := io.LimitReader(resp.Body, maxBytes+1)
	n, err := io.Copy(io.MultiWriter(f, h), limited)
	if err != nil {
		return 0, "", err
	}
	if n == 0 {
		return 0, "", errors.New("downloaded update archive was empty")
	}
	if n > maxBytes {
		return 0, "", fmt.Errorf("downloaded update exceeded %d MiB safety limit", maxBytes/(1024*1024))
	}
	if err := f.Sync(); err != nil {
		return 0, "", err
	}
	cleanup = false
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// ApplyOutcome describes a successfully verified & installed update ready for restart.
type ApplyOutcome struct {
	Version        string
	AssetName      string
	SHA256         string
	Bytes          int64
	RelaunchTarget RelaunchTarget
}

// DownloadAndApplyFromRelease downloads SHA256SUMS + SHA256SUMS.sig + archive,
// verifies the Ed25519 SSHSIG release signature and tag BEFORE trusting checksums
// or downloading/extracting any archive bytes, validates and extracts into a
// same-FS 0700 staging directory, and atomically swaps target with rollback on any error.
func DownloadAndApplyFromRelease(
	ctx context.Context,
	transport http.RoundTripper,
	overrideAuthority string,
	release ResolvedRelease,
	platform DesktopPlatform,
	target InstallTarget,
	maxBytes int64,
	onStage func(UpdateState),
) (ApplyOutcome, error) {
	return DownloadAndApplyFromReleaseWithVerifier(
		ctx,
		transport,
		overrideAuthority,
		release,
		platform,
		target,
		maxBytes,
		onStage,
		mcrypto.VerifyPublicRelease,
	)
}

// DownloadAndApplyFromReleaseWithVerifier is the testable form of
// DownloadAndApplyFromRelease; a nil verifyRelease defaults to
// crypto.VerifyPublicRelease against Mixtape's embedded trusted keys.
func DownloadAndApplyFromReleaseWithVerifier(
	ctx context.Context,
	transport http.RoundTripper,
	overrideAuthority string,
	release ResolvedRelease,
	platform DesktopPlatform,
	target InstallTarget,
	maxBytes int64,
	onStage func(UpdateState),
	verifyRelease VerifyReleaseFunc,
) (ApplyOutcome, error) {
	if err := ProbeDirWritable(target.StagingParent()); err != nil {
		return ApplyOutcome{}, err
	}
	if strings.TrimSpace(release.Tag) == "" {
		return ApplyOutcome{}, &releaseSigError{
			msg: "Release signature verification failed: release tag is missing. Nothing was changed.",
		}
	}
	assetName := platform.AssetName()
	base := strings.TrimRight(strings.TrimSpace(release.DownloadBase), "/")
	if _, err := ValidateReleaseURL(base, overrideAuthority); err != nil {
		return ApplyOutcome{}, err
	}

	if onStage != nil {
		onStage(StateDownloading)
	}

	sumsURL := base + "/SHA256SUMS"
	sumsBytes, err := downloadBytes(ctx, transport, sumsURL, overrideAuthority, MaxTextBytes)
	if err != nil {
		return ApplyOutcome{}, fmt.Errorf("couldn't download release checksums (SHA256SUMS): %w", err)
	}
	sigURL := base + "/SHA256SUMS.sig"
	sigBytes, err := downloadBytes(ctx, transport, sigURL, overrideAuthority, MaxSigBytes)
	if err != nil {
		return ApplyOutcome{}, &releaseSigError{
			msg:   fmt.Sprintf("Release signature verification failed: couldn't download SHA256SUMS.sig for %s (%v). Nothing was changed.", release.Tag, err),
			cause: err,
		}
	}

	if verifyRelease == nil {
		verifyRelease = mcrypto.VerifyPublicRelease
	}
	if _, vErr := verifyRelease(sumsBytes, sigBytes, release.Tag); vErr != nil {
		return ApplyOutcome{}, FormatReleaseSigError(release.Tag, vErr)
	}

	sumsMap, err := ParseSHA256SUMSStrict(string(sumsBytes))
	if err != nil {
		return ApplyOutcome{}, fmt.Errorf("this release's SHA256SUMS file is invalid (%w). Nothing was changed", err)
	}
	expectedSHA, ok := sumsMap[assetName]
	if !ok {
		return ApplyOutcome{}, fmt.Errorf("this release's SHA256SUMS file has no checksum for %s. Nothing was changed", assetName)
	}

	stageDir, err := createPrivateStagingDir(target.StagingParent(), "mixtape-update-stage")
	if err != nil {
		return ApplyOutcome{}, err
	}
	defer func() {
		if rmErr := os.RemoveAll(stageDir); rmErr != nil {
			_ = rmErr
		}
	}()

	archivePath := filepath.Join(stageDir, assetName)
	assetURL := base + "/" + assetName
	nBytes, actualSHA, err := downloadFileWithSHA256(ctx, transport, assetURL, overrideAuthority, archivePath, maxBytes)
	if err != nil {
		return ApplyOutcome{}, fmt.Errorf("couldn't download Mixtape Desktop update: %w", err)
	}
	if !strings.EqualFold(actualSHA, expectedSHA) {
		return ApplyOutcome{}, fmt.Errorf("sha-256 verification failed for %s: expected %s, got %s. Nothing was changed", assetName, expectedSHA, actualSHA)
	}

	if onStage != nil {
		onStage(StateInstalling)
	}

	extractDir := filepath.Join(stageDir, "extract")
	if mkErr := os.Mkdir(extractDir, 0o700); mkErr != nil {
		return ApplyOutcome{}, fmt.Errorf("couldn't create extraction folder: %w", mkErr)
	}
	if err := ValidateAndExtractArchive(archivePath, extractDir, platform); err != nil {
		return ApplyOutcome{}, err
	}
	if err := applyExtractedToTarget(extractDir, target, os.Rename); err != nil {
		return ApplyOutcome{}, err
	}

	return ApplyOutcome{
		Version:        NormalizeVersionDisplay(release.Tag),
		AssetName:      assetName,
		SHA256:         actualSHA,
		Bytes:          nBytes,
		RelaunchTarget: target.RelaunchTarget(),
	}, nil
}

func applyExtractedToTarget(extractDir string, target InstallTarget, renameFn func(string, string) error) error {
	if target.Kind == TargetMacosAppBundle {
		return applyMacosExtracted(extractDir, target.BundlePath, target.ParentDir, renameFn)
	}
	return applyLinuxExtracted(extractDir, target.ExePath, target.InstallDir, target.Home, renameFn)
}

func applyLinuxExtracted(extractDir, exePath, installDir, home string, renameFn func(string, string) error) error {
	newExeSrc := filepath.Join(extractDir, "mixtape-desktop")
	if !isNonEmptyRegularFile(newExeSrc) {
		return errors.New("extracted Linux archive is missing mixtape-desktop")
	}
	newUISrc := filepath.Join(extractDir, "mixtape-desktop-ui")
	if !isNonEmptyRegularFile(newUISrc) {
		return errors.New("extracted Linux archive is missing the required UI companion binary (mixtape-desktop-ui) and may be an incompatible legacy release archive; nothing was changed")
	}
	if err := ensureRegularOrAbsent(exePath, "mixtape-desktop"); err != nil {
		return err
	}

	// Stage required UI companion (mixtape-desktop-ui) and optional passkey helper alongside primary binary.
	type siblingSwap struct {
		name   string
		dst    string
		staged string
		backup string
	}
	var siblings []siblingSwap
	for _, name := range []string{"mixtape-desktop-ui", "mixtape-passkey-helper"} {
		src := filepath.Join(extractDir, name)
		if !isNonEmptyRegularFile(src) {
			continue
		}
		dst := filepath.Join(installDir, name)
		if err := ensureRegularOrAbsent(dst, name); err != nil {
			for _, prev := range siblings {
				removeQuiet(prev.staged)
			}
			return err
		}
		staged := randomTmpPath(installDir, name+".new")
		if err := copyFileToStaged(src, staged, 0o755); err != nil {
			for _, prev := range siblings {
				removeQuiet(prev.staged)
			}
			return err
		}
		siblings = append(siblings, siblingSwap{name: name, dst: dst, staged: staged})
	}

	exeStaged := randomTmpPath(installDir, "mixtape-desktop.new")
	if err := copyFileToStaged(newExeSrc, exeStaged, 0o755); err != nil {
		for _, s := range siblings {
			removeQuiet(s.staged)
		}
		return err
	}

	rollbackSiblings := func(installedCount int) {
		for i := installedCount - 1; i >= 0; i-- {
			s := siblings[i]
			if s.backup != "" {
				renameQuiet(s.backup, s.dst)
			} else {
				removeQuiet(s.dst)
			}
		}
		for _, s := range siblings {
			removeQuiet(s.staged)
		}
	}

	for i := range siblings {
		s := &siblings[i]
		if _, err := os.Lstat(s.dst); err == nil {
			backup := randomTmpPath(installDir, s.name+".prev")
			if err := renameFn(s.dst, backup); err != nil {
				removeQuiet(exeStaged)
				rollbackSiblings(i)
				return fmt.Errorf("couldn't back up existing %s: %w", s.name, err)
			}
			s.backup = backup
		}
		if err := renameFn(s.staged, s.dst); err != nil {
			removeQuiet(exeStaged)
			if s.backup != "" {
				renameQuiet(s.backup, s.dst)
			}
			rollbackSiblings(i)
			return fmt.Errorf("couldn't install updated %s: %w", s.name, err)
		}
	}

	if err := renameFn(exeStaged, exePath); err != nil {
		removeQuiet(exeStaged)
		rollbackSiblings(len(siblings))
		return fmt.Errorf("couldn't replace %s (restored previous installation): %w", exePath, err)
	}

	for _, s := range siblings {
		if s.backup != "" {
			removeQuiet(s.backup)
		}
	}
	if dirFile, err := os.Open(installDir); err == nil { // #nosec G304 -- verified install dir
		if syncErr := dirFile.Sync(); syncErr != nil {
			_ = syncErr
		}
		if closeErr := dirFile.Close(); closeErr != nil {
			_ = closeErr
		}
	}
	updateLinuxDesktopMetadataBestEffort(extractDir, exePath, home)
	return nil
}

func hasASCIIControlByte(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// rewriteDesktopEntry rewrites Exec=mixtape-desktop %u using Freedesktop two-pass
// escaping (desktop entry string unescaping + Exec quoted-argument unescaping).
// Returns ("", false) when template or exePath is empty or exePath contains any
// ASCII control byte (< 0x20 or 0x7f).
func rewriteDesktopEntry(template, exePath string) (string, bool) {
	if template == "" || exePath == "" || hasASCIIControlByte(exePath) {
		return "", false
	}
	var escaped strings.Builder
	escaped.Grow(len(exePath))
	for _, c := range exePath {
		switch c {
		case '\\':
			escaped.WriteString(`\\\\`)
		case '"':
			escaped.WriteString(`\\"`)
		case '$':
			escaped.WriteString(`\\$`)
		case '`':
			escaped.WriteString("\\\\`")
		case '%':
			escaped.WriteString("%%")
		default:
			escaped.WriteRune(c)
		}
	}
	esc := escaped.String()

	trimmed := strings.TrimSuffix(template, "\n")
	trimmed = strings.TrimSuffix(trimmed, "\r")
	var out strings.Builder
	out.Grow(len(template) + len(esc))
	for rawLine := range strings.SplitSeq(trimmed, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if line == "Exec=mixtape-desktop %u" {
			out.WriteString(`Exec="`)
			out.WriteString(esc)
			out.WriteString("\" %u\n")
		} else {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	return out.String(), true
}

const maxLegacyDesktopEntryBytes int64 = 16 * 1024

func updateLinuxDesktopMetadataBestEffort(extractDir, exePath, home string) {
	var dataHome string
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		dataHome = filepath.Clean(xdg)
	} else if home != "" && filepath.IsAbs(home) {
		dataHome = filepath.Join(filepath.Clean(home), ".local", "share")
	}
	if dataHome == "" {
		return
	}

	desktopSrc := filepath.Join(extractDir, "mixtape.desktop")
	if isNonEmptyRegularFile(desktopSrc) && !hasASCIIControlByte(exePath) {
		if text, err := os.ReadFile(desktopSrc); err == nil { // #nosec G304 -- validated extracted archive file
			if rendered, ok := rewriteDesktopEntry(string(text), exePath); ok {
				appsDir := filepath.Join(dataHome, "applications")
				writeMetadataFileBestEffort(appsDir, "mixtape.desktop", []byte(rendered))
			}
		}
	}

	iconSrc := filepath.Join(extractDir, "icon-512.png")
	if isNonEmptyRegularFile(iconSrc) {
		if data, err := os.ReadFile(iconSrc); err == nil { // #nosec G304 -- validated extracted archive file
			iconsDir := filepath.Join(dataHome, "icons", "hicolor", "512x512", "apps")
			writeMetadataFileBestEffort(iconsDir, "mixtape.png", data)
		}
	}

	cleanupLegacyLinuxDesktopEntries(dataHome)
	refreshLinuxDesktopCachesBestEffort(dataHome)
}

func isLegacyMixtapeDesktopEntry(content string) bool {
	var hasName, hasExec bool
	for raw := range strings.SplitSeq(content, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if line == "Name=Mixtape" {
			hasName = true
		}
		if execVal, ok := strings.CutPrefix(line, "Exec="); ok && strings.Contains(execVal, "mixtape-desktop") {
			hasExec = true
		}
	}
	return hasName && hasExec
}

func isHubGeneratedMixtapeWebappEntry(content string) bool {
	var hasName, hasComment, hasIcon, hasExec bool
	for raw := range strings.SplitSeq(content, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		switch {
		case line == "Name=Mixtape":
			hasName = true
		case line == "Comment=Mixtape":
			hasComment = true
		case strings.HasPrefix(line, "Icon=") && strings.HasSuffix(line, "/icons/Mixtape.png"):
			hasIcon = true
		case strings.HasPrefix(line, "Exec="):
			execVal := strings.TrimPrefix(line, "Exec=")
			if strings.HasPrefix(execVal, "omarchy-launch-webapp ") || strings.HasPrefix(execVal, "xdg-open ") {
				hasExec = true
			}
		}
	}
	return hasName && hasComment && hasIcon && hasExec
}

func rootHasExactEntry(root *safefs.Root, want string) bool {
	dir, err := root.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		return true
	}
	defer func() {
		if closeErr := dir.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return true
	}
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}

func isSameFileAsCanonical(root *safefs.Root, canonicalName, candidateName string) bool {
	if !rootHasExactEntry(root, canonicalName) {
		return false
	}
	canonInfo, cErr := root.Lstat(canonicalName)
	if cErr != nil {
		return false
	}
	candInfo, err := root.Lstat(candidateName)
	if err != nil {
		return false
	}
	return os.SameFile(canonInfo, candInfo)
}

func cleanupLegacyLinuxDesktopEntries(xdgData string) {
	if xdgData == "" || !filepath.IsAbs(xdgData) {
		return
	}
	cleanData := filepath.Clean(xdgData)

	appsDir := filepath.Join(cleanData, "applications")
	if appsRoot, err := safefs.OpenRootNoSymlinkAncestors(appsDir); err == nil {
		defer func() {
			if closeErr := appsRoot.Close(); closeErr != nil {
				_ = closeErr
			}
		}()
		if !isSameFileAsCanonical(appsRoot, "mixtape.desktop", "mixtape-desktop.desktop") {
			if data, rErr := appsRoot.ReadFileCapped("mixtape-desktop.desktop", maxLegacyDesktopEntryBytes); rErr == nil {
				if isLegacyMixtapeDesktopEntry(string(data)) {
					if rmErr := appsRoot.Remove("mixtape-desktop.desktop"); rmErr != nil {
						_ = rmErr
					}
				}
			}
		}
		if !isSameFileAsCanonical(appsRoot, "mixtape.desktop", "Mixtape.desktop") {
			if data, rErr := appsRoot.ReadFileCapped("Mixtape.desktop", maxLegacyDesktopEntryBytes); rErr == nil {
				if isHubGeneratedMixtapeWebappEntry(string(data)) {
					if rmErr := appsRoot.Remove("Mixtape.desktop"); rmErr != nil {
						_ = rmErr
					}
				}
			}
		}
	}

	iconsDir := filepath.Join(cleanData, "icons", "hicolor", "512x512", "apps")
	if iconsRoot, err := safefs.OpenRootNoSymlinkAncestors(iconsDir); err == nil {
		defer func() {
			if closeErr := iconsRoot.Close(); closeErr != nil {
				_ = closeErr
			}
		}()
		if canonInfo, cErr := iconsRoot.Lstat("mixtape.png"); cErr == nil && canonInfo.Mode()&os.ModeSymlink == 0 && canonInfo.Mode().IsRegular() {
			if legInfo, lErr := iconsRoot.Lstat("mixtape-desktop.png"); lErr == nil && legInfo.Mode()&os.ModeSymlink == 0 && legInfo.Mode().IsRegular() && !os.SameFile(canonInfo, legInfo) {
				if rmErr := iconsRoot.Remove("mixtape-desktop.png"); rmErr != nil {
					_ = rmErr
				}
			}
		}
	}
}

func refreshLinuxDesktopCachesBestEffort(xdgData string) {
	if xdgData == "" || !filepath.IsAbs(xdgData) {
		return
	}
	cleanData := filepath.Clean(xdgData)

	appsDir := filepath.Join(cleanData, "applications")
	if root, err := safefs.OpenRootNoSymlinkAncestors(appsDir); err == nil {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
		if bin, err := exec.LookPath("update-desktop-database"); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if runErr := exec.CommandContext(ctx, bin, appsDir).Run(); runErr != nil { // #nosec G204,G702 -- LookPath("update-desktop-database") on symlink-checked XDG dir
				_ = runErr
			}
			cancel()
		}
	}

	hicolorDir := filepath.Join(cleanData, "icons", "hicolor")
	if root, err := safefs.OpenRootNoSymlinkAncestors(hicolorDir); err == nil {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
		if bin, err := exec.LookPath("gtk-update-icon-cache"); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if runErr := exec.CommandContext(ctx, bin, "-f", "-t", hicolorDir).Run(); runErr != nil { // #nosec G204,G702 -- LookPath("gtk-update-icon-cache") on symlink-checked XDG dir
				_ = runErr
			}
			cancel()
		}
	}
}

func writeMetadataFileBestEffort(dir, filename string, data []byte) {
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301,G703 -- symlink-checked XDG applications/icons dir
		return
	}
	root, err := safefs.OpenRootNoSymlinkAncestors(dir)
	if err != nil {
		return
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if info, lErr := root.Lstat(filename); lErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return
	}
	if wErr := root.WriteAtomic(filename, data, 0o644); wErr != nil {
		_ = wErr
	}
}

func removeQuiet(p string) {
	if err := os.Remove(p); err != nil {
		_ = err
	}
}

func renameQuiet(src, dst string) {
	if err := os.Rename(src, dst); err != nil {
		_ = err
	}
}

func applyMacosExtracted(extractDir, bundlePath, parentDir string, renameFn func(string, string) error) error {
	extractedBundle := filepath.Join(extractDir, "Mixtape.app")
	meta, err := os.Lstat(extractedBundle)
	if err != nil || meta.Mode()&os.ModeSymlink != 0 || !meta.IsDir() {
		return errors.New("extracted macOS archive is missing a valid Mixtape.app directory")
	}
	extractedExe := filepath.Join(extractedBundle, "Contents", "MacOS", "mixtape-desktop")
	if !isNonEmptyRegularFile(extractedExe) {
		return errors.New("extracted Mixtape.app is missing Contents/MacOS/mixtape-desktop")
	}
	extractedUI := filepath.Join(extractedBundle, "Contents", "MacOS", "mixtape-desktop-ui")
	if !isNonEmptyRegularFile(extractedUI) {
		return errors.New("extracted Mixtape.app is missing the required UI companion binary (Contents/MacOS/mixtape-desktop-ui) and may be an incompatible legacy release archive; nothing was changed")
	}
	if chErr := os.Chmod(extractedExe, 0o755); chErr != nil { // #nosec G302 -- executable binary
		return fmt.Errorf("couldn't mark Mixtape.app binary executable: %w", chErr)
	}
	if chErr := os.Chmod(extractedUI, 0o755); chErr != nil { // #nosec G302 -- executable binary
		return fmt.Errorf("couldn't mark Mixtape.app UI companion binary executable: %w", chErr)
	}

	existingMeta, err := os.Lstat(bundlePath)
	if err != nil {
		return fmt.Errorf("couldn't inspect %s: %w", bundlePath, err)
	}
	if existingMeta.Mode()&os.ModeSymlink != 0 || !existingMeta.IsDir() {
		return fmt.Errorf("refusing to replace symlink or non-directory at %s", bundlePath)
	}

	stagedBundle := randomTmpPath(parentDir, "Mixtape.app.new")
	if err := os.Rename(extractedBundle, stagedBundle); err != nil {
		return fmt.Errorf("couldn't stage Mixtape.app in %s: %w", parentDir, err)
	}

	if runtime.GOOS == "darwin" {
		if _, statErr := os.Stat("/usr/bin/xattr"); statErr == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if xErr := exec.CommandContext(ctx, "/usr/bin/xattr", "-dr", "com.apple.quarantine", stagedBundle).Run(); xErr != nil { // #nosec G204 -- fixed /usr/bin/xattr
				_ = xErr
			}
			cancel()
		}
	}

	backupBundle := randomTmpPath(parentDir, "Mixtape.app.prev")
	if err := renameFn(bundlePath, backupBundle); err != nil {
		removeAllQuiet(stagedBundle)
		return fmt.Errorf("couldn't prepare %s for replacement: %w", bundlePath, err)
	}
	if err := renameFn(stagedBundle, bundlePath); err != nil {
		removeAllQuiet(stagedBundle)
		if os.Rename(backupBundle, bundlePath) == nil {
			return fmt.Errorf("couldn't replace %s (restored previous version): %w", bundlePath, err)
		}
		return fmt.Errorf("couldn't replace %s or restore previous version (%w). Previous bundle preserved at %s", bundlePath, err, backupBundle)
	}
	removeAllQuiet(backupBundle)
	return nil
}

func removeAllQuiet(p string) {
	if err := os.RemoveAll(p); err != nil {
		_ = err
	}
}

func createPrivateStagingDir(parent, prefix string) (string, error) {
	dir := randomTmpPath(parent, prefix)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", fmt.Errorf("couldn't create staging directory %s: %w", dir, err)
	}
	if info, err := os.Lstat(dir); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		removeAllQuiet(dir)
		return "", fmt.Errorf("refusing symlinked staging directory %s", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- 0700 staging dir
		removeAllQuiet(dir)
		return "", fmt.Errorf("couldn't secure staging directory %s: %w", dir, err)
	}
	return dir, nil
}

func copyFileToStaged(src, staged string, mode os.FileMode) error {
	in, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW, 0) // #nosec G304 -- validated extracted file
	if err != nil {
		return fmt.Errorf("couldn't open extracted %s: %w", src, err)
	}
	defer func() {
		if closeErr := in.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	out, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- random temp path
	if err != nil {
		return fmt.Errorf("couldn't create staged file %s: %w", staged, err)
	}
	cleanup := true
	defer func() {
		if closeErr := out.Close(); closeErr != nil {
			_ = closeErr
		}
		if cleanup {
			removeQuiet(staged)
		}
	}()
	if _, err := io.Copy(out, in); err != nil {
		return fmt.Errorf("couldn't copy staged %s: %w", staged, err)
	}
	if err := out.Chmod(mode); err != nil {
		return fmt.Errorf("couldn't chmod staged %s: %w", staged, err)
	}
	if err := out.Sync(); err != nil {
		return fmt.Errorf("couldn't sync staged %s: %w", staged, err)
	}
	cleanup = false
	return nil
}

func randomTmpPath(dir, prefix string) string {
	var b [8]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		return filepath.Join(dir, fmt.Sprintf(".%s.%d", prefix, time.Now().UnixNano()))
	}
	return filepath.Join(dir, fmt.Sprintf(".%s.%s", prefix, hex.EncodeToString(b[:])))
}

func isNonEmptyRegularFile(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() && info.Size() > 0
}

func ensureRegularOrAbsent(p, label string) error {
	info, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("couldn't inspect %s: %w", label, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to replace symlink or non-regular file at %s", p)
	}
	return nil
}

type localCapability struct {
	platform          DesktopPlatform
	hasPlatform       bool
	target            InstallTarget
	hasTarget         bool
	unsupportedReason string
}

func detectLocalCapability(home string) localCapability {
	p, err := CurrentPlatform()
	if err != nil {
		return localCapability{unsupportedReason: err.Error()}
	}
	exe, err := os.Executable()
	if err != nil {
		return localCapability{
			platform:          p,
			hasPlatform:       true,
			unsupportedReason: fmt.Sprintf("Couldn't locate the running Mixtape Desktop binary: %v", err),
		}
	}
	target, err := DetectInstallTarget(exe, p, home)
	if err != nil {
		return localCapability{
			platform:          p,
			hasPlatform:       true,
			unsupportedReason: err.Error(),
		}
	}
	return localCapability{
		platform:    p,
		hasPlatform: true,
		target:      target,
		hasTarget:   true,
	}
}

func (c localCapability) assetNamePtr() *string {
	if !c.hasPlatform {
		return nil
	}
	s := c.platform.AssetName()
	return &s
}

func (c localCapability) canSelfUpdate() bool {
	return c.hasPlatform && c.hasTarget
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func u64Ptr(v uint64) *uint64 {
	return &v
}

// Manager coordinates single-flight update checks, installs, and relaunch state.
type Manager struct {
	home             string
	transport        http.RoundTripper
	verifyRelease    VerifyReleaseFunc
	onOverlayRestart func(home string)
	inFlight         atomic.Bool
	restarting       atomic.Bool

	mu              sync.Mutex
	status          UpdateStatus
	resolvedRelease *ResolvedRelease
	relaunchTarget  *RelaunchTarget
}

// NewManager initializes a Manager in idle (or unsupported) state.
func NewManager(home string) *Manager {
	return NewManagerWithTransport(home, nil)
}

// NewManagerWithTransport initializes a Manager with an optional custom HTTP RoundTripper (for tests).
func NewManagerWithTransport(home string, transport http.RoundTripper) *Manager {
	cap := detectLocalCapability(home)
	state := StateIdle
	var relURL *string
	var msg *string
	if !cap.hasPlatform {
		state = StateUnsupported
		relURL = strPtr(GitHubReleasesLatest)
		msg = strPtr(cap.unsupportedReason)
	}
	return &Manager{
		home:      home,
		transport: transport,
		status: UpdateStatus{
			State:             state,
			CurrentVersion:    CurrentVersion(),
			ReleaseURL:        relURL,
			AssetName:         cap.assetNamePtr(),
			Message:           msg,
			CanSelfUpdate:     cap.canSelfUpdate(),
			UnsupportedReason: strPtr(cap.unsupportedReason),
		},
	}
}

// Status returns the cached UpdateStatus snapshot (zero network I/O).
func (m *Manager) Status() UpdateStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

func (m *Manager) setStatus(st UpdateStatus, onChange func(UpdateStatus)) {
	m.mu.Lock()
	m.status = st
	m.mu.Unlock()
	if onChange != nil {
		onChange(st)
	}
}

// CheckForUpdates checks GitHub Releases (or MIXTAPE_RELEASE_URL).
func (m *Manager) CheckForUpdates(ctx context.Context, quiet bool, onChange func(UpdateStatus)) (UpdateStatus, error) {
	m.mu.Lock()
	if m.status.State == StateReadyToRestart {
		st := m.status
		m.mu.Unlock()
		return st, nil
	}
	m.mu.Unlock()

	if !m.inFlight.CompareAndSwap(false, true) {
		if quiet {
			return m.Status(), nil
		}
		return UpdateStatus{}, errors.New("an update check or installation is already in progress")
	}
	defer m.inFlight.Store(false)

	m.mu.Lock()
	if m.status.State == StateReadyToRestart {
		st := m.status
		m.mu.Unlock()
		return st, nil
	}
	prev := m.status
	m.mu.Unlock()

	cur := CurrentVersion()
	cap := detectLocalCapability(m.home)
	if !quiet && cap.hasPlatform {
		checking := prev
		checking.State = StateChecking
		checking.Error = nil
		checking.Message = strPtr("Checking for updates…")
		checking.CanSelfUpdate = cap.canSelfUpdate()
		checking.UnsupportedReason = strPtr(cap.unsupportedReason)
		m.setStatus(checking, onChange)
	}

	now := uint64(time.Now().Unix()) // #nosec G115
	release, err := ResolveRelease(ctx, m.transport, os.Getenv("MIXTAPE_RELEASE_URL"))
	if err != nil {
		if quiet {
			return prev, nil
		}
		next := UpdateStatus{
			State:             StateError,
			CurrentVersion:    cur,
			LatestVersion:     prev.LatestVersion,
			ReleaseURL:        prev.ReleaseURL,
			AssetName:         cap.assetNamePtr(),
			CheckedAtUnix:     u64Ptr(now),
			Error:             strPtr(err.Error()),
			CanSelfUpdate:     cap.canSelfUpdate(),
			UnsupportedReason: strPtr(cap.unsupportedReason),
		}
		if next.ReleaseURL == nil {
			next.ReleaseURL = strPtr(GitHubReleasesLatest)
		}
		if !cap.hasPlatform {
			next.State = StateUnsupported
			next.Error = nil
			next.Message = strPtr(cap.unsupportedReason)
		}
		m.setStatus(next, onChange)
		return next, nil
	}

	next := evaluateReleaseStatus(cur, release, cap, now)
	m.mu.Lock()
	m.status = next
	cp := release
	m.resolvedRelease = &cp
	m.mu.Unlock()
	if onChange != nil {
		onChange(next)
	}
	return next, nil
}

// InstallUpdate downloads, verifies via SHA256SUMS, validates, and atomically installs the latest update.
func (m *Manager) InstallUpdate(ctx context.Context, onChange func(UpdateStatus)) (UpdateStatus, error) {
	m.mu.Lock()
	if m.status.State == StateReadyToRestart {
		st := m.status
		m.mu.Unlock()
		return st, nil
	}
	m.mu.Unlock()

	if !m.inFlight.CompareAndSwap(false, true) {
		return UpdateStatus{}, errors.New("an update check or installation is already in progress")
	}
	defer m.inFlight.Store(false)

	m.mu.Lock()
	if m.status.State == StateReadyToRestart {
		st := m.status
		m.mu.Unlock()
		return st, nil
	}
	var cached *ResolvedRelease
	if m.resolvedRelease != nil {
		cp := *m.resolvedRelease
		cached = &cp
	}
	m.mu.Unlock()

	cur := CurrentVersion()
	cap := detectLocalCapability(m.home)
	if !cap.hasPlatform || !cap.hasTarget {
		relURL := GitHubReleasesLatest
		var latest *string
		if cached != nil {
			relURL = cached.ReleaseURL
			if cached.Tag != "" {
				latest = strPtr(NormalizeVersionDisplay(cached.Tag))
			}
		}
		now := uint64(time.Now().Unix()) // #nosec G115
		next := UpdateStatus{
			State:             StateUnsupported,
			CurrentVersion:    cur,
			LatestVersion:     latest,
			ReleaseURL:        strPtr(relURL),
			AssetName:         cap.assetNamePtr(),
			CheckedAtUnix:     u64Ptr(now),
			Message:           strPtr(cap.unsupportedReason),
			CanSelfUpdate:     false,
			UnsupportedReason: strPtr(cap.unsupportedReason),
		}
		m.setStatus(next, onChange)
		return next, nil
	}

	var release ResolvedRelease
	if cached != nil && IsNewer(cur, cached.Tag) {
		release = *cached
	} else {
		fresh, err := ResolveRelease(ctx, m.transport, os.Getenv("MIXTAPE_RELEASE_URL"))
		if err != nil {
			now := uint64(time.Now().Unix()) // #nosec G115
			next := UpdateStatus{
				State:          StateError,
				CurrentVersion: cur,
				ReleaseURL:     strPtr(GitHubReleasesLatest),
				AssetName:      cap.assetNamePtr(),
				CheckedAtUnix:  u64Ptr(now),
				Error:          strPtr(err.Error()),
				CanSelfUpdate:  true,
			}
			m.setStatus(next, onChange)
			return next, nil
		}
		release = fresh
		m.mu.Lock()
		cp := fresh
		m.resolvedRelease = &cp
		m.mu.Unlock()
	}

	now := uint64(time.Now().Unix()) // #nosec G115
	checked := evaluateReleaseStatus(cur, release, cap, now)
	if checked.State != StateAvailable {
		m.setStatus(checked, onChange)
		return checked, nil
	}

	overrideAuthority := ""
	if ov := strings.TrimSpace(os.Getenv("MIXTAPE_RELEASE_URL")); ov != "" {
		if u, err := ValidateHTTPSURL(ov); err == nil {
			overrideAuthority = CanonicalHTTPSAuthority(u)
		}
	}

	latestDisplay := NormalizeVersionDisplay(release.Tag)
	outcome, applyErr := DownloadAndApplyFromReleaseWithVerifier(
		ctx,
		m.transport,
		overrideAuthority,
		release,
		cap.platform,
		cap.target,
		MaxArchiveBytes,
		func(st UpdateState) {
			msg := ""
			switch st {
			case StateDownloading:
				msg = fmt.Sprintf("Downloading Mixtape Desktop v%s…", latestDisplay)
			case StateInstalling:
				msg = fmt.Sprintf("Installing Mixtape Desktop v%s…", latestDisplay)
			case StateIdle, StateChecking, StateUpToDate, StateAvailable, StateReadyToRestart, StateUnsupported, StateError:
			}
			m.setStatus(UpdateStatus{
				State:          st,
				CurrentVersion: cur,
				LatestVersion:  strPtr(latestDisplay),
				ReleaseURL:     strPtr(release.ReleaseURL),
				AssetName:      cap.assetNamePtr(),
				CheckedAtUnix:  u64Ptr(now),
				Message:        strPtr(msg),
				CanSelfUpdate:  false,
			}, onChange)
		},
		m.verifyRelease,
	)
	if applyErr != nil {
		failed := UpdateStatus{
			State:          StateError,
			CurrentVersion: cur,
			LatestVersion:  strPtr(latestDisplay),
			ReleaseURL:     strPtr(release.ReleaseURL),
			AssetName:      cap.assetNamePtr(),
			CheckedAtUnix:  u64Ptr(now),
			Error:          strPtr(applyErr.Error()),
			CanSelfUpdate:  true,
		}
		m.setStatus(failed, onChange)
		return failed, nil
	}

	ready := UpdateStatus{
		State:          StateReadyToRestart,
		CurrentVersion: cur,
		LatestVersion:  strPtr(outcome.Version),
		ReleaseURL:     strPtr(release.ReleaseURL),
		AssetName:      strPtr(outcome.AssetName),
		CheckedAtUnix:  u64Ptr(now),
		Message:        strPtr(fmt.Sprintf("Mixtape Desktop v%s is installed. Restart to finish updating.", outcome.Version)),
		CanSelfUpdate:  false,
		CanRestart:     true,
	}
	m.mu.Lock()
	m.status = ready
	rt := outcome.RelaunchTarget
	m.relaunchTarget = &rt
	m.mu.Unlock()
	m.triggerOverlayRestart()
	if onChange != nil {
		onChange(ready)
	}
	return ready, nil
}

func (m *Manager) triggerOverlayRestart() {
	if m.onOverlayRestart != nil {
		m.onOverlayRestart(m.home)
		return
	}
	home := m.home
	go RestartOverlayServiceIfActiveBestEffort(home)
}

type overlayCmdRunner func(ctx context.Context, name string, args ...string) (int, string, error)

func runOverlayCmd(ctx context.Context, name string, args ...string) (int, string, error) {
	// #nosec G204 -- fixed allowlisted service manager binary/arguments (systemctl/launchctl/id)
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), strings.TrimSpace(string(out)), nil
		}
		return -1, "", err
	}
	return 0, strings.TrimSpace(string(out)), nil
}

// RestartOverlayServiceIfActiveBestEffort triggers a best-effort, non-blocking
// restart of the local mxtp overlay background service when installed and active.
// Kept self-contained here so mixtape-desktop never imports internal/overlay.
func RestartOverlayServiceIfActiveBestEffort(home string) bool {
	if _, skip := os.LookupEnv("MIXTAPE_SKIP_SERVICE_RESTART"); skip {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return restartOverlayServiceIfActiveWith(ctx, home, runtime.GOOS, runOverlayCmd)
}

func restartOverlayServiceIfActiveWith(ctx context.Context, home, goos string, run overlayCmdRunner) bool {
	if strings.TrimSpace(home) == "" || run == nil {
		return false
	}
	if goos == "darwin" {
		plist := filepath.Join(home, "Library", "LaunchAgents", "dev.mxtp.t3-overlay.plist")
		if _, err := os.Stat(plist); err != nil {
			return false
		}
		code, uid, err := run(ctx, "id", "-u")
		if err != nil || code != 0 || uid == "" {
			return false
		}
		for i := range len(uid) {
			if uid[i] < '0' || uid[i] > '9' {
				return false
			}
		}
		for _, domain := range []string{"gui", "user"} {
			target := fmt.Sprintf("%s/%s/dev.mxtp.t3-overlay", domain, uid)
			c, out, rErr := run(ctx, "launchctl", "print", target)
			if rErr != nil {
				return false
			}
			if c == 0 && strings.Contains(out, "state = running") {
				kc, _, kErr := run(ctx, "launchctl", "kickstart", "-k", target)
				return kErr == nil && kc == 0
			}
		}
		return false
	}
	unitPath := filepath.Join(home, ".config", "systemd", "user", "mxtp-t3-overlay.service")
	if _, err := os.Stat(unitPath); err != nil {
		return false
	}
	code, _, err := run(ctx, "systemctl", "--user", "is-active", "--quiet", "mxtp-t3-overlay.service")
	if err != nil || code != 0 {
		return false
	}
	code2, _, err2 := run(ctx, "systemctl", "--user", "try-restart", "--no-block", "mxtp-t3-overlay.service")
	return err2 == nil && code2 == 0
}

// BeginRestart validates that an update is staged and claims the single-flight restart lock.
func (m *Manager) BeginRestart() (RelaunchTarget, error) {
	if !m.restarting.CompareAndSwap(false, true) {
		return RelaunchTarget{}, errors.New("desktop app is already restarting")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status.State != StateReadyToRestart || m.relaunchTarget == nil {
		m.restarting.Store(false)
		return RelaunchTarget{}, errors.New("no installed update is waiting for a restart")
	}
	return *m.relaunchTarget, nil
}

// CancelRestart releases the restart lock if SpawnRelaunch failed.
func (m *Manager) CancelRestart() {
	m.restarting.Store(false)
}

func evaluateReleaseStatus(cur string, release ResolvedRelease, cap localCapability, checkedAt uint64) UpdateStatus {
	var latest *string
	if strings.TrimSpace(release.Tag) != "" {
		latest = strPtr(NormalizeVersionDisplay(release.Tag))
	}
	if !cap.hasPlatform {
		return UpdateStatus{
			State:             StateUnsupported,
			CurrentVersion:    cur,
			LatestVersion:     latest,
			ReleaseURL:        strPtr(release.ReleaseURL),
			CheckedAtUnix:     u64Ptr(checkedAt),
			Message:           strPtr(cap.unsupportedReason),
			UnsupportedReason: strPtr(cap.unsupportedReason),
		}
	}
	if latest == nil {
		return UpdateStatus{
			State:             StateError,
			CurrentVersion:    cur,
			ReleaseURL:        strPtr(release.ReleaseURL),
			AssetName:         cap.assetNamePtr(),
			CheckedAtUnix:     u64Ptr(checkedAt),
			Error:             strPtr("The latest Mixtape release had no version tag."),
			CanSelfUpdate:     cap.canSelfUpdate(),
			UnsupportedReason: strPtr(cap.unsupportedReason),
		}
	}
	if _, ok := ParseSemVer(*latest); !ok {
		return UpdateStatus{
			State:             StateError,
			CurrentVersion:    cur,
			LatestVersion:     latest,
			ReleaseURL:        strPtr(release.ReleaseURL),
			AssetName:         cap.assetNamePtr(),
			CheckedAtUnix:     u64Ptr(checkedAt),
			Error:             strPtr(fmt.Sprintf("Unrecognized release version %q.", *latest)),
			CanSelfUpdate:     cap.canSelfUpdate(),
			UnsupportedReason: strPtr(cap.unsupportedReason),
		}
	}
	if IsNewer(cur, *latest) {
		msg := fmt.Sprintf("Mixtape Desktop v%s is available (manual update required).", *latest)
		if cap.canSelfUpdate() {
			msg = fmt.Sprintf("Mixtape Desktop v%s is available.", *latest)
		}
		return UpdateStatus{
			State:             StateAvailable,
			CurrentVersion:    cur,
			LatestVersion:     latest,
			ReleaseURL:        strPtr(release.ReleaseURL),
			AssetName:         cap.assetNamePtr(),
			CheckedAtUnix:     u64Ptr(checkedAt),
			Message:           strPtr(msg),
			CanSelfUpdate:     cap.canSelfUpdate(),
			UnsupportedReason: strPtr(cap.unsupportedReason),
		}
	}
	return UpdateStatus{
		State:             StateUpToDate,
		CurrentVersion:    cur,
		LatestVersion:     latest,
		ReleaseURL:        strPtr(release.ReleaseURL),
		AssetName:         cap.assetNamePtr(),
		CheckedAtUnix:     u64Ptr(checkedAt),
		Message:           strPtr(fmt.Sprintf("Mixtape Desktop v%s is up to date.", cur)),
		CanSelfUpdate:     cap.canSelfUpdate(),
		UnsupportedReason: strPtr(cap.unsupportedReason),
	}
}
