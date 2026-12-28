package webauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// GitHubReleasesLatest is the production GitHub Releases latest endpoint.
	GitHubReleasesLatest = "https://github.com/n0mahd/mixtape/releases/latest"
	// GitHubReleaseTagPrefix is the expected redirect prefix for latest tags.
	GitHubReleaseTagPrefix = "https://github.com/n0mahd/mixtape/releases/tag/"
	// GitHubReleaseDownloadPrefix is the expected download prefix for release assets.
	GitHubReleaseDownloadPrefix = "https://github.com/n0mahd/mixtape/releases/download/"

	// MaxSHA256SumsBytes caps downloaded SHA256SUMS manifests (256 KiB).
	MaxSHA256SumsBytes int64 = 256 * 1024
	// MaxBinaryBytes caps each downloaded mxtp-* binary (64 MiB).
	MaxBinaryBytes int64 = 64 * 1024 * 1024
	// MaxUpdateRedirects caps validated HTTP redirect hops.
	MaxUpdateRedirects = 5

	// UpdateConnectTimeout is the TCP/TLS dial timeout for release fetches.
	UpdateConnectTimeout = 15 * time.Second
	// UpdateMetaTimeout is the request timeout for release resolution & SHA256SUMS.
	UpdateMetaTimeout = 20 * time.Second
	// UpdateBinaryTimeout is the request timeout for downloading one mxtp binary.
	UpdateBinaryTimeout = 120 * time.Second
	// UpdateProbeTimeout is the execution timeout for probing `<staged> --version`.
	UpdateProbeTimeout = 5 * time.Second

	// UpdateStartupCheckDelay is the quiet delay before the first background check.
	UpdateStartupCheckDelay = 15 * time.Second
	// UpdateCheckInterval is the cadence for quiet background release checks (6 hours).
	UpdateCheckInterval = 6 * time.Hour
	// UpdateRestartFlushDelay allows HTTP 200 JSON responses to flush before exec.
	UpdateRestartFlushDelay = 300 * time.Millisecond
)

// Self-updater sentinel errors.
var (
	ErrUpdateBusy          = errors.New("webauth: an update is already in progress")
	ErrUpdateUntrustedHost = errors.New("webauth: refusing release URL on untrusted host or scheme")
	ErrUpdateSignature     = errors.New("webauth: release signature verification failed")
	ErrUpdateChecksum      = errors.New("webauth: SHA-256 verification failed")
	ErrUpdateProbe         = errors.New("webauth: staged binary probe failed")
	ErrUpdateNeedsConfirm  = errors.New("webauth: applying a hub update requires a fresh passkey tap grant")
)

type updateSigError struct {
	msg   string
	cause error
}

func (e *updateSigError) Error() string { return e.msg }

func (e *updateSigError) Unwrap() []error {
	if e.cause == nil {
		return []error{ErrUpdateSignature}
	}
	return []error{ErrUpdateSignature, e.cause}
}

func formatPublicReleaseSigError(tag string, err error) error {
	switch {
	case errors.Is(err, mcrypto.ErrReleaseSigUntrustedKey):
		return &updateSigError{
			msg:   "Release signature verification failed: SHA256SUMS.sig was not signed by a trusted Mixtape release key. Nothing was changed.",
			cause: err,
		}
	case errors.Is(err, mcrypto.ErrReleaseSigTagMismatch):
		return &updateSigError{
			msg:   fmt.Sprintf("Release signature verification failed: signed SHA256SUMS does not match expected release %s. Nothing was changed.", tag),
			cause: err,
		}
	case errors.Is(err, mcrypto.ErrReleaseSigExpiredKey):
		return &updateSigError{
			msg:   "Release signature verification failed: the signing key used for SHA256SUMS.sig has expired. Nothing was changed.",
			cause: err,
		}
	case errors.Is(err, mcrypto.ErrReleaseSigNoTrustedKeys):
		return &updateSigError{
			msg:   "Release signature verification failed: no trusted Mixtape release keys are configured. Nothing was changed.",
			cause: err,
		}
	default:
		return &updateSigError{
			msg:   "Release signature verification failed: SHA256SUMS.sig is invalid or SHA256SUMS was modified. Nothing was changed.",
			cause: err,
		}
	}
}

// HubUpdateState is the lifecycle state of the Mixtape Hub self-updater.
type HubUpdateState string

const (
	// HubUpdateIdle indicates no update check has completed yet.
	HubUpdateIdle HubUpdateState = "idle"
	// HubUpdateChecking indicates a release check is in flight.
	HubUpdateChecking HubUpdateState = "checking"
	// HubUpdateUpToDate indicates the running hub is already on the latest version.
	HubUpdateUpToDate HubUpdateState = "up_to_date"
	// HubUpdateAvailable indicates a strictly newer release is available.
	HubUpdateAvailable HubUpdateState = "available"
	// HubUpdateDownloading indicates assets are being downloaded and verified.
	HubUpdateDownloading HubUpdateState = "downloading"
	// HubUpdateApplying indicates verified assets are being atomically swapped in.
	HubUpdateApplying HubUpdateState = "applying"
	// HubUpdateRestarting indicates the hub binary was swapped and restart is latched.
	HubUpdateRestarting HubUpdateState = "restarting"
	// HubUpdateError indicates the last interactive check or apply failed.
	HubUpdateError HubUpdateState = "error"
)

// HubUpdateStatus is the cached read-only snapshot of HubUpdater state.
type HubUpdateStatus struct {
	State            HubUpdateState `json:"state"`
	CurrentVersion   string         `json:"current_version"`
	LatestVersion    *string        `json:"latest_version"`
	CheckedAtUnix    *uint64        `json:"checked_at_unix"`
	CanSelfUpdateHub bool           `json:"can_self_update_hub"`
	CanStageClients  bool           `json:"can_stage_clients"`
	HubManagedReason *string        `json:"hub_managed_reason"`
	StagedTargets    []string       `json:"staged_targets"`
	Error            *string        `json:"error"`
}

// ApplyUpdateOutcome describes the result of a successful HubUpdater.ApplyUpdate.
type ApplyUpdateOutcome struct {
	Restarting       bool
	TargetVersion    string
	StagedTargets    []string
	HubManagedReason string
	ExecPath         string
}

// ResolvedRelease identifies a resolved release tag and its download base URL.
type ResolvedRelease struct {
	Tag          string
	Version      string
	DownloadBase *url.URL
}

// ReleaseSourceKind selects production GitHub Releases vs an explicit override.
type ReleaseSourceKind int

const (
	// ReleaseSourceGitHub fetches strictly from production GitHub Releases allowlist.
	ReleaseSourceGitHub ReleaseSourceKind = iota
	// ReleaseSourceOverride pins fetches to one explicitly configured origin + path prefix.
	ReleaseSourceOverride
)

// ReleaseSource configures and validates release check and asset download URLs.
type ReleaseSource struct {
	Kind      ReleaseSourceKind
	BaseURL   *url.URL
	DirectTag string
}

// GitHubReleaseSource returns the default production GitHub ReleaseSource.
func GitHubReleaseSource() ReleaseSource {
	return ReleaseSource{Kind: ReleaseSourceGitHub}
}

// ReleaseSourceFromEnv parses MIXTAPE_RELEASE_URL when set, falling back to
// GitHubReleaseSource. Production callers pass allowLoopbackHTTP=false.
func ReleaseSourceFromEnv(allowLoopbackHTTP bool) (ReleaseSource, error) {
	raw := strings.TrimSpace(os.Getenv("MIXTAPE_RELEASE_URL"))
	if raw == "" {
		return GitHubReleaseSource(), nil
	}
	return ParseReleaseOverride(raw, allowLoopbackHTTP)
}

// ParseReleaseOverride validates an explicit MIXTAPE_RELEASE_URL override,
// rejecting credentials, queries, fragments, and non-HTTPS schemes (except
// loopback 127.0.0.1/localhost when allowLoopbackHTTP is true).
func ParseReleaseOverride(raw string, allowLoopbackHTTP bool) (ReleaseSource, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ReleaseSource{}, fmt.Errorf("%w: empty override URL", ErrUpdateUntrustedHost)
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ReleaseSource{}, fmt.Errorf("%w: whitespace or control char in override URL", ErrUpdateUntrustedHost)
		}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return ReleaseSource{}, fmt.Errorf("%w: invalid override URL", ErrUpdateUntrustedHost)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return ReleaseSource{}, fmt.Errorf("%w: override URL must not include credentials, queries, or fragments", ErrUpdateUntrustedHost)
	}
	host := parsed.Hostname()
	if host == "" {
		return ReleaseSource{}, fmt.Errorf("%w: override URL has no host", ErrUpdateUntrustedHost)
	}
	schemeOK := parsed.Scheme == "https" || (parsed.Scheme == "http" && allowLoopbackHTTP && isLoopbackHost(host))
	if !schemeOK {
		return ReleaseSource{}, fmt.Errorf("%w: override URL must use https://", ErrUpdateUntrustedHost)
	}

	if stripped, ok := strings.CutSuffix(trimmed, "/releases/latest"); ok {
		root, pErr := url.Parse(stripped)
		if pErr != nil {
			return ReleaseSource{}, fmt.Errorf("%w: invalid override root URL", ErrUpdateUntrustedHost)
		}
		return ReleaseSource{Kind: ReleaseSourceOverride, BaseURL: root}, nil
	}
	if idx := strings.LastIndex(trimmed, "/releases/download/"); idx >= 0 {
		tag := trimmed[idx+len("/releases/download/"):]
		if isSafeReleaseTag(tag) {
			return ReleaseSource{
				Kind:      ReleaseSourceOverride,
				BaseURL:   parsed,
				DirectTag: tag,
			}, nil
		}
	}
	return ReleaseSource{Kind: ReleaseSourceOverride, BaseURL: parsed}, nil
}

// ValidateGitHubDownloadURL enforces the strict production HTTPS allowlist:
//   - https:// only, default port 443 only, no userinfo, no fragment
//   - api.github.com/repos/n0mahd/mixtape/releases...
//   - github.com/n0mahd/mixtape/releases/...
//   - objects.githubusercontent.com/...
//   - release-assets.githubusercontent.com/...
func ValidateGitHubDownloadURL(u *url.URL) error {
	if u == nil {
		return fmt.Errorf("%w: nil URL", ErrUpdateUntrustedHost)
	}
	if u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%w: credentials or fragment not allowed", ErrUpdateUntrustedHost)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("%w: non-HTTPS scheme %q", ErrUpdateUntrustedHost, u.Scheme)
	}
	if port := u.Port(); port != "" && port != "443" {
		return fmt.Errorf("%w: non-standard port %q", ErrUpdateUntrustedHost, port)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return fmt.Errorf("%w: missing host", ErrUpdateUntrustedHost)
	}
	// Reject path traversal segments in release URLs.
	for seg := range strings.SplitSeq(u.Path, "/") {
		if seg == ".." {
			return fmt.Errorf("%w: path traversal in release URL", ErrUpdateUntrustedHost)
		}
	}

	var allowed bool
	switch host {
	case "github.com":
		allowed = strings.HasPrefix(u.Path, "/n0mahd/mixtape/releases/")
	case "api.github.com":
		allowed = u.Path == "/repos/n0mahd/mixtape/releases" ||
			strings.HasPrefix(u.Path, "/repos/n0mahd/mixtape/releases/")
	case "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		allowed = true
	default:
		allowed = false
	}
	if !allowed {
		return fmt.Errorf("%w: %s", ErrUpdateUntrustedHost, host)
	}
	return nil
}

// ValidateDownloadURL validates a download or redirect URL against s.
func (s ReleaseSource) ValidateDownloadURL(u *url.URL) error {
	if u == nil {
		return fmt.Errorf("%w: nil URL", ErrUpdateUntrustedHost)
	}
	if u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%w: credentials or fragment not allowed", ErrUpdateUntrustedHost)
	}
	switch s.Kind {
	case ReleaseSourceGitHub:
		return ValidateGitHubDownloadURL(u)
	case ReleaseSourceOverride:
		return validateOverrideURL(u, s.BaseURL)
	default:
		return fmt.Errorf("%w: unknown release source kind", ErrUpdateUntrustedHost)
	}
}

// ExtractLatestRelease validates the redirect target of /releases/latest and
// returns its safe tag, normalized display version, and download base URL.
func (s ReleaseSource) ExtractLatestRelease(target *url.URL) (ResolvedRelease, error) {
	if target == nil || target.User != nil || target.Fragment != "" {
		return ResolvedRelease{}, fmt.Errorf("%w: invalid redirect target", ErrUpdateUntrustedHost)
	}
	switch s.Kind {
	case ReleaseSourceGitHub:
		if err := ValidateGitHubDownloadURL(target); err != nil {
			return ResolvedRelease{}, err
		}
		rest, ok := strings.CutPrefix(target.String(), GitHubReleaseTagPrefix)
		if !ok {
			return ResolvedRelease{}, fmt.Errorf("%w: unexpected latest redirect %s", ErrUpdateUntrustedHost, target.Host)
		}
		tag := splitFirstDelim(rest)
		if !isSafeReleaseTag(tag) {
			return ResolvedRelease{}, fmt.Errorf("%w: invalid release tag", ErrUpdateUntrustedHost)
		}
		dl, err := url.Parse(GitHubReleaseDownloadPrefix + tag)
		if err != nil {
			return ResolvedRelease{}, err
		}
		return ResolvedRelease{
			Tag:          tag,
			Version:      kernel.NormalizeVersionDisplay(tag),
			DownloadBase: dl,
		}, nil

	case ReleaseSourceOverride:
		if err := validateOverrideURL(target, s.BaseURL); err != nil {
			return ResolvedRelease{}, err
		}
		root := strings.TrimRight(s.BaseURL.String(), "/")
		rest, ok := strings.CutPrefix(target.String(), root+"/releases/tag/")
		if !ok {
			return ResolvedRelease{}, fmt.Errorf("%w: unexpected override redirect", ErrUpdateUntrustedHost)
		}
		tag := splitFirstDelim(rest)
		if !isSafeReleaseTag(tag) {
			return ResolvedRelease{}, fmt.Errorf("%w: invalid release tag", ErrUpdateUntrustedHost)
		}
		dl, err := url.Parse(root + "/releases/download/" + tag)
		if err != nil {
			return ResolvedRelease{}, err
		}
		return ResolvedRelease{
			Tag:          tag,
			Version:      kernel.NormalizeVersionDisplay(tag),
			DownloadBase: dl,
		}, nil

	default:
		return ResolvedRelease{}, fmt.Errorf("%w: unknown release source", ErrUpdateUntrustedHost)
	}
}

func (s ReleaseSource) latestCheckURL() (*url.URL, error) {
	switch s.Kind {
	case ReleaseSourceGitHub:
		return url.Parse(GitHubReleasesLatest)
	case ReleaseSourceOverride:
		if s.BaseURL == nil {
			return nil, fmt.Errorf("%w: missing override base URL", ErrUpdateUntrustedHost)
		}
		return url.Parse(strings.TrimRight(s.BaseURL.String(), "/") + "/releases/latest")
	default:
		return nil, fmt.Errorf("%w: unknown release source", ErrUpdateUntrustedHost)
	}
}

func validateOverrideURL(u, base *url.URL) error {
	if base == nil {
		return fmt.Errorf("%w: missing override base URL", ErrUpdateUntrustedHost)
	}
	if u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) {
		return fmt.Errorf("%w: redirect outside override origin", ErrUpdateUntrustedHost)
	}
	for seg := range strings.SplitSeq(u.Path, "/") {
		if seg == ".." {
			return fmt.Errorf("%w: path traversal in override URL", ErrUpdateUntrustedHost)
		}
	}
	basePath := strings.TrimRight(base.Path, "/")
	if basePath == "" {
		if !strings.HasPrefix(u.Path, "/") {
			return fmt.Errorf("%w: invalid override path", ErrUpdateUntrustedHost)
		}
		return nil
	}
	if u.Path != basePath && !strings.HasPrefix(u.Path, basePath+"/") {
		return fmt.Errorf("%w: redirect outside override path prefix", ErrUpdateUntrustedHost)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	return host == "127.0.0.1" || strings.EqualFold(host, "localhost")
}

func isSafeReleaseTag(tag string) bool {
	if tag == "" || tag == "." || tag == ".." {
		return false
	}
	for i := range len(tag) {
		b := tag[i]
		alnum := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		if !alnum && b != '.' && b != '-' && b != '_' {
			return false
		}
	}
	return true
}

func splitFirstDelim(s string) string {
	idx := strings.IndexAny(s, "?/#")
	if idx < 0 {
		return s
	}
	return s[:idx]
}

// IsBackgroundUpdateCheckDisabled reports whether MIXTAPE_DISABLE_UPDATE_CHECK
// is set to 1, true, or yes.
func IsBackgroundUpdateCheckDisabled() bool {
	v := strings.TrimSpace(os.Getenv("MIXTAPE_DISABLE_UPDATE_CHECK"))
	return v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
}

// ThisTarget returns the current host target string matching mxtp-<target>
// release assets, or ("", false) on unsupported platforms.
func ThisTarget() (string, bool) {
	var osPart string
	switch runtime.GOOS {
	case "linux":
		osPart = "linux"
	case "darwin":
		osPart = "macos"
	default:
		return "", false
	}
	var archPart string
	switch runtime.GOARCH {
	case "amd64":
		archPart = "x86_64"
	case "arm64":
		archPart = "aarch64"
	default:
		return "", false
	}
	target := osPart + "-" + archPart
	if slices.Contains(mcrypto.ClientTargets, target) {
		return target, true
	}
	return "", false
}

// HubSwapKind identifies how the running Hub binary can be updated on disk.
type HubSwapKind int

const (
	// SwapModeVersionedSymlink updates <lib>/versions/<sha16>/<bin> + <lib>/current symlink.
	SwapModeVersionedSymlink HubSwapKind = iota
	// SwapModeAtomicInPlace atomically swaps a standalone writable binary via safefs.
	SwapModeAtomicInPlace
	// SwapModeManagedReadOnly skips hub self-replacement (Docker/system package) while still staging dist/.
	SwapModeManagedReadOnly
)

// HubSwapMode describes the detected swap strategy for the running Hub binary.
type HubSwapMode struct {
	Kind    HubSwapKind
	LibDir  string
	BinName string
	ExePath string
	Reason  string
}

// CanSelfUpdate reports whether the Hub binary itself can be swapped on disk.
func (m HubSwapMode) CanSelfUpdate() bool {
	return m.Kind != SwapModeManagedReadOnly
}

// DetectHubSwapMode inspects exePath and hostTarget without relying on mode
// heuristics, verifying actual directory writability with an exclusive probe file.
func DetectHubSwapMode(exePath, hostTarget string) HubSwapMode {
	if hostTarget == "" {
		return HubSwapMode{
			Kind:   SwapModeManagedReadOnly,
			Reason: "In-place Hub updates aren't supported on this OS or architecture. Client builds for your machines can still be staged.",
		}
	}
	realExe, err := filepath.EvalSymlinks(exePath)
	if err != nil {
		return HubSwapMode{
			Kind:   SwapModeManagedReadOnly,
			Reason: "Couldn't resolve the running Hub binary path; Hub self-restart is disabled. Client builds for your machines will still be staged.",
		}
	}
	info, err := os.Lstat(realExe)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return HubSwapMode{
			Kind:   SwapModeManagedReadOnly,
			Reason: "The running Hub binary isn't a regular file; Hub self-restart is disabled.",
		}
	}

	// Check versioned symlink layout: <lib>/versions/<sha16>/<bin_name> + <lib>/current.
	verDir := filepath.Dir(realExe)
	versionsDir := filepath.Dir(verDir)
	if filepath.Base(versionsDir) == "versions" {
		libDir := filepath.Dir(versionsDir)
		if curInfo, curErr := os.Lstat(filepath.Join(libDir, "current")); curErr == nil && curInfo.Mode()&os.ModeSymlink != 0 {
			if probeDirWritable(versionsDir) == nil && probeDirWritable(libDir) == nil {
				return HubSwapMode{
					Kind:    SwapModeVersionedSymlink,
					LibDir:  libDir,
					BinName: filepath.Base(realExe),
				}
			}
		}
	}

	parent := filepath.Dir(realExe)
	if wErr := probeDirWritable(parent); wErr != nil {
		return HubSwapMode{
			Kind:   SwapModeManagedReadOnly,
			Reason: fmt.Sprintf("Mixtape Hub is installed in %s, which isn't writable by this account (for example, Docker or a system package). Client builds for your machines will still be staged.", parent),
		}
	}
	return HubSwapMode{
		Kind:    SwapModeAtomicInPlace,
		ExePath: realExe,
	}
}

func probeDirWritable(dir string) error {
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return fmt.Errorf("%s isn't a safe writable directory: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s isn't a regular directory", dir)
	}
	probe := filepath.Join(dir, ".mixtape-hub-probe-"+randomHex8())
	f, openErr := os.OpenFile(probe, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- random temp probe in validated dir
	if openErr != nil {
		return fmt.Errorf("directory %s is not writable: %w", dir, openErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		_ = closeErr
	}
	if rmErr := os.Remove(probe); rmErr != nil {
		_ = rmErr
	}
	return nil
}

func canStageInStateDir(stateDir string) bool {
	if stateDir == "" {
		return false
	}
	dist := filepath.Join(stateDir, "dist")
	if _, err := os.Lstat(dist); err == nil {
		return probeDirWritable(dist) == nil
	}
	return probeDirWritable(stateDir) == nil
}

// ParseSHA256Sums parses a SHA256SUMS manifest into filename -> lowercase
// 64-hex SHA-256 digest.
func ParseSHA256Sums(text string) map[string]string {
	out := make(map[string]string)
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		digest, nameTok := fields[0], fields[1]
		if !IsHex64(digest) {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(nameTok, "*"), "./")
		if name != "" {
			out[name] = strings.ToLower(digest)
		}
	}
	return out
}

// ParseSHA256SumsStrict parses a SHA256SUMS manifest into filename -> lowercase
// 64-hex SHA-256 digest, cleanly skipping blank and `#` comment lines (such as
// `# mixtape-release: <tag>`) while rejecting any malformed or duplicate entry.
func ParseSHA256SumsStrict(text string) (map[string]string, error) {
	out := make(map[string]string)
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("%w: malformed line in SHA256SUMS", ErrUpdateChecksum)
		}
		digest, nameTok := fields[0], fields[1]
		if !IsHex64(digest) {
			return nil, fmt.Errorf("%w: invalid SHA-256 digest in SHA256SUMS", ErrUpdateChecksum)
		}
		name := strings.TrimPrefix(strings.TrimPrefix(nameTok, "*"), "./")
		if name == "" {
			return nil, fmt.Errorf("%w: empty filename in SHA256SUMS", ErrUpdateChecksum)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("%w: duplicate SHA256SUMS entry for %s", ErrUpdateChecksum, name)
		}
		out[name] = strings.ToLower(digest)
	}
	return out, nil
}

// ProbeStagedBinary runs `<staged> --version` with UpdateProbeTimeout (retrying
// transient ETXTBSY), requiring exit status 0, valid UTF-8, and output
// starting with "mxtp ".
func ProbeStagedBinary(ctx context.Context, stagedPath string) (string, error) {
	if !filepath.IsAbs(stagedPath) {
		return "", fmt.Errorf("%w: %w: staged binary path must be absolute", ErrUpdateProbe, ErrUnsafePath)
	}
	if err := safefs.CheckNoSymlinksAlong(stagedPath); err != nil {
		return "", fmt.Errorf("%w: %w", ErrUpdateProbe, wrapSafeFSError(err))
	}
	info, err := os.Lstat(stagedPath)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrUpdateProbe, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: %w: staged binary is not a regular file", ErrUpdateProbe, ErrUnsafePath)
	}
	var stdout []byte
	var runErr error
	for attempt := range 6 {
		pctx, cancel := context.WithTimeout(ctx, UpdateProbeTimeout)
		cmd := exec.CommandContext(pctx, stagedPath, "--version") // #nosec G204 -- stagedPath is SHA-256 verified inside private 0700 staging dir
		stdout, runErr = cmd.Output()
		cancel()
		if runErr == nil {
			break
		}
		if errors.Is(runErr, syscall.ETXTBSY) && attempt < 5 {
			select {
			case <-ctx.Done():
				return "", fmt.Errorf("%w: %w", ErrUpdateProbe, ctx.Err())
			case <-time.After(25 * time.Millisecond):
			}
			continue
		}
		return "", fmt.Errorf("%w: %w", ErrUpdateProbe, runErr)
	}
	if !utf8.Valid(stdout) {
		return "", fmt.Errorf("%w: non-UTF-8 --version output", ErrUpdateProbe)
	}
	trimmed := strings.TrimSpace(string(stdout))
	if !strings.HasPrefix(trimmed, "mxtp ") {
		return "", fmt.Errorf("%w: unexpected --version output %q", ErrUpdateProbe, trimmed)
	}
	return trimmed, nil
}

// HubUpdaterConfig configures a HubUpdater instance.
type HubUpdaterConfig struct {
	CurrentVersion string
	HostTarget     string
	StateDir       string
	CurrentExe     string
	Source         ReleaseSource
	SourceErr      error
	UIEvents       *UIEvents
	MaxBinaryBytes int64
	// Transport optionally overrides the HTTP transport (primarily for tests).
	Transport http.RoundTripper
	// RestartFlushDelay optionally overrides UpdateRestartFlushDelay.
	RestartFlushDelay time.Duration
	// VerifyRelease optionally overrides public release signature verification
	// for deterministic unit tests. Production callers MUST leave this nil so
	// crypto.VerifyPublicRelease verifies against Mixtape's embedded keys.
	VerifyRelease func(sumsBytes, sigBytes []byte, expectedTag string) (string, error)
}

// HubUpdater is the fail-closed self-updater for Mixtape Hub and its
// <state_dir>/dist/ client build cache.
type HubUpdater struct {
	currentVersion    string
	hostTarget        string
	stateDir          string
	currentExe        string
	source            ReleaseSource
	sourceErr         error
	uiEvents          *UIEvents
	maxBinaryBytes    int64
	transport         http.RoundTripper
	restartFlushDelay time.Duration
	verifyRelease     func(sumsBytes, sigBytes []byte, expectedTag string) (string, error)

	mu        sync.Mutex
	status    HubUpdateStatus
	onRestart func(execPath string)

	applying atomic.Bool
}

// NewHubUpdater creates a HubUpdater from cfg.
func NewHubUpdater(cfg HubUpdaterConfig) *HubUpdater {
	curVer := kernel.NormalizeVersionDisplay(cfg.CurrentVersion)
	maxBin := cfg.MaxBinaryBytes
	if maxBin <= 0 {
		maxBin = MaxBinaryBytes
	}
	flushDelay := cfg.RestartFlushDelay
	if flushDelay == 0 {
		flushDelay = UpdateRestartFlushDelay
	}
	verifyFn := cfg.VerifyRelease
	if verifyFn == nil {
		verifyFn = mcrypto.VerifyPublicRelease
	}
	u := &HubUpdater{
		currentVersion:    curVer,
		hostTarget:        cfg.HostTarget,
		stateDir:          cfg.StateDir,
		currentExe:        cfg.CurrentExe,
		source:            cfg.Source,
		sourceErr:         cfg.SourceErr,
		uiEvents:          cfg.UIEvents,
		maxBinaryBytes:    maxBin,
		transport:         cfg.Transport,
		restartFlushDelay: flushDelay,
		verifyRelease:     verifyFn,
	}
	swap := u.swapMode()
	var reasonPtr *string
	if !swap.CanSelfUpdate() && swap.Reason != "" {
		r := swap.Reason
		reasonPtr = &r
	}
	u.status = HubUpdateStatus{
		State:            HubUpdateIdle,
		CurrentVersion:   curVer,
		CanSelfUpdateHub: swap.CanSelfUpdate(),
		CanStageClients:  canStageInStateDir(cfg.StateDir),
		HubManagedReason: reasonPtr,
		StagedTargets:    []string{},
	}
	return u
}

// SetRestartHandler registers the callback invoked (after RestartFlushDelay)
// when an in-place Hub binary swap commits a restart.
func (u *HubUpdater) SetRestartHandler(fn func(execPath string)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.onRestart = fn
}

// Status returns a deep-copied snapshot of the current cached update status
// (zero network I/O, zero catalog reads).
func (u *HubUpdater) Status() HubUpdateStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	return cloneUpdateStatus(u.status)
}

// CurrentVersion returns the normalized running Hub version string.
func (u *HubUpdater) CurrentVersion() string {
	return u.currentVersion
}

// IsApplyingOrLatched reports whether an apply is currently running or a
// restart latch has been committed.
func (u *HubUpdater) IsApplyingOrLatched() bool {
	return u.applying.Load()
}

// ConfirmApply enforces the CONFIRM_HUB_UPDATE fresh-tap passkey gate on auth
// before invoking ApplyUpdate.
func (u *HubUpdater) ConfirmApply(ctx context.Context, auth *Auth, sessionKey, grant string) (ApplyUpdateOutcome, error) {
	if auth == nil || !auth.RequiresFreshTap(ConfirmHubUpdate) || !auth.UseGrant(grant, sessionKey, ConfirmHubUpdate) {
		return ApplyUpdateOutcome{}, ErrUpdateNeedsConfirm
	}
	return u.ApplyUpdate(ctx)
}

func (u *HubUpdater) swapMode() HubSwapMode {
	if u.currentExe == "" {
		return HubSwapMode{
			Kind:   SwapModeManagedReadOnly,
			Reason: "Couldn't locate the running Hub binary; Hub self-restart is disabled.",
		}
	}
	return DetectHubSwapMode(u.currentExe, u.hostTarget)
}

func (u *HubUpdater) refreshCapabilitiesLocked() {
	swap := u.swapMode()
	u.status.CanSelfUpdateHub = swap.CanSelfUpdate()
	u.status.CanStageClients = canStageInStateDir(u.stateDir)
	if !swap.CanSelfUpdate() && swap.Reason != "" {
		r := swap.Reason
		u.status.HubManagedReason = &r
	} else {
		u.status.HubManagedReason = nil
	}
}

func isApplyOrRestartState(st HubUpdateState) bool {
	return st == HubUpdateDownloading || st == HubUpdateApplying || st == HubUpdateRestarting
}

func (u *HubUpdater) httpClient(timeout time.Duration) *http.Client {
	tr := u.transport
	if tr == nil {
		tr = &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   UpdateConnectTimeout,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   UpdateConnectTimeout,
			ResponseHeaderTimeout: timeout,
		}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (u *HubUpdater) fetchAllowlisted(ctx context.Context, start *url.URL, timeout time.Duration) (*http.Response, error) {
	if err := u.source.ValidateDownloadURL(start); err != nil {
		return nil, err
	}
	client := u.httpClient(timeout)
	cur := start
	for range MaxUpdateRedirects + 1 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cur.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "mixtape-hub/"+u.currentVersion)
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("reach release server: %w", err)
		}
		if isRedirectStatus(resp.StatusCode) {
			loc := resp.Header.Get("Location")
			if closeErr := resp.Body.Close(); closeErr != nil {
				_ = closeErr
			}
			if loc == "" {
				return nil, fmt.Errorf("%w: redirect missing Location header", ErrUpdateUntrustedHost)
			}
			next, parseErr := cur.Parse(loc)
			if parseErr != nil {
				return nil, fmt.Errorf("%w: invalid redirect URL", ErrUpdateUntrustedHost)
			}
			if valErr := u.source.ValidateDownloadURL(next); valErr != nil {
				return nil, valErr
			}
			cur = next
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			if closeErr := resp.Body.Close(); closeErr != nil {
				_ = closeErr
			}
			return nil, fmt.Errorf("release server returned HTTP %d", resp.StatusCode)
		}
		return resp, nil
	}
	return nil, errors.New("webauth: too many redirects while downloading release")
}

func (u *HubUpdater) resolveLatestRelease(ctx context.Context) (ResolvedRelease, error) {
	if u.sourceErr != nil {
		return ResolvedRelease{}, u.sourceErr
	}
	if u.source.Kind == ReleaseSourceOverride && u.source.DirectTag != "" {
		return ResolvedRelease{
			Tag:          u.source.DirectTag,
			Version:      kernel.NormalizeVersionDisplay(u.source.DirectTag),
			DownloadBase: u.source.BaseURL,
		}, nil
	}
	start, err := u.source.latestCheckURL()
	if err != nil {
		return ResolvedRelease{}, err
	}
	client := u.httpClient(UpdateMetaTimeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, start.String(), nil)
	if err != nil {
		return ResolvedRelease{}, err
	}
	req.Header.Set("User-Agent", "mixtape-hub/"+u.currentVersion)
	resp, err := client.Do(req)
	if err != nil {
		return ResolvedRelease{}, fmt.Errorf("check for Mixtape updates: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if isRedirectStatus(resp.StatusCode) {
		loc := resp.Header.Get("Location")
		if loc == "" {
			return ResolvedRelease{}, fmt.Errorf("%w: redirect missing Location header", ErrUpdateUntrustedHost)
		}
		target, parseErr := start.Parse(loc)
		if parseErr != nil {
			return ResolvedRelease{}, fmt.Errorf("%w: invalid redirect URL", ErrUpdateUntrustedHost)
		}
		return u.source.ExtractLatestRelease(target)
	}
	return ResolvedRelease{}, fmt.Errorf("resolve latest release: HTTP %d", resp.StatusCode)
}

// CheckLatest checks for a newer Mixtape release. When quiet is true
// (background cadence), transient network errors never clobber an existing
// Available status with Error. When a newer version is discovered, UIEvents
// is bumped on UITopicUpdateStatus.
func (u *HubUpdater) CheckLatest(ctx context.Context, quiet bool) HubUpdateStatus {
	prev := u.Status()
	if u.applying.Load() || isApplyOrRestartState(prev.State) {
		return prev
	}
	if !quiet {
		u.mu.Lock()
		if u.applying.Load() || isApplyOrRestartState(u.status.State) {
			st := cloneUpdateStatus(u.status)
			u.mu.Unlock()
			return st
		}
		u.refreshCapabilitiesLocked()
		u.status.State = HubUpdateChecking
		u.status.Error = nil
		u.mu.Unlock()
	}

	resolved, err := u.resolveLatestRelease(ctx)
	checkedAt := unixNow()

	if err != nil {
		u.mu.Lock()
		if u.applying.Load() || isApplyOrRestartState(u.status.State) {
			st := cloneUpdateStatus(u.status)
			u.mu.Unlock()
			return st
		}
		if quiet && u.status.State == HubUpdateAvailable {
			st := cloneUpdateStatus(u.status)
			u.mu.Unlock()
			return st
		}
		u.refreshCapabilitiesLocked()
		ts := checkedAt
		u.status.CheckedAtUnix = &ts
		if !quiet {
			u.status.State = HubUpdateError
			msg := err.Error()
			u.status.Error = &msg
		}
		st := cloneUpdateStatus(u.status)
		u.mu.Unlock()
		return st
	}

	newer := kernel.IsNewer(u.currentVersion, resolved.Version)
	nextState := HubUpdateUpToDate
	if newer {
		nextState = HubUpdateAvailable
	}
	becameAvailable := newer && (prev.State != HubUpdateAvailable || prev.LatestVersion == nil || *prev.LatestVersion != resolved.Version)

	u.mu.Lock()
	updated := false
	if !u.applying.Load() && !isApplyOrRestartState(u.status.State) {
		u.refreshCapabilitiesLocked()
		u.status.State = nextState
		ver := resolved.Version
		u.status.LatestVersion = &ver
		ts := checkedAt
		u.status.CheckedAtUnix = &ts
		u.status.Error = nil
		updated = true
	}
	st := cloneUpdateStatus(u.status)
	u.mu.Unlock()

	if updated && becameAvailable && u.uiEvents != nil {
		u.uiEvents.BumpTopic(UITopicUpdateStatus)
	}
	return st
}

// ApplyUpdate runs the fail-closed download, SHA256SUMS verification,
// `<staged> --version` probe ("mxtp "), atomic `<state_dir>/dist/` staging,
// and (when writable) atomic Hub binary swap + latched restart.
func (u *HubUpdater) ApplyUpdate(ctx context.Context) (ApplyUpdateOutcome, error) {
	if !u.applying.CompareAndSwap(false, true) {
		return ApplyUpdateOutcome{}, ErrUpdateBusy
	}
	latched := false
	defer func() {
		if !latched {
			u.applying.Store(false)
		}
	}()

	outcome, err := u.runApplyInner(ctx)
	if err != nil {
		u.mu.Lock()
		u.refreshCapabilitiesLocked()
		u.status.State = HubUpdateError
		msg := err.Error()
		u.status.Error = &msg
		u.mu.Unlock()
		return ApplyUpdateOutcome{}, err
	}

	if outcome.Restarting {
		latched = true
	}
	if u.uiEvents != nil {
		u.uiEvents.BumpTopic(UITopicUpdateStatus)
	}
	return outcome, nil
}

// ScheduleRestart invokes the registered restart handler after
// RestartFlushDelay so HTTP responses flush cleanly first.
func (u *HubUpdater) ScheduleRestart(execPath string) {
	u.mu.Lock()
	fn := u.onRestart
	u.mu.Unlock()
	if fn == nil || execPath == "" {
		return
	}
	delay := u.restartFlushDelay
	go func() {
		if delay > 0 {
			time.Sleep(delay)
		}
		fn(execPath)
	}()
}

// StartBackgroundCheck launches the quiet background release checker (15s
// startup delay + 6h interval) until ctx is cancelled. Returns false without
// starting if MIXTAPE_DISABLE_UPDATE_CHECK is set.
func (u *HubUpdater) StartBackgroundCheck(ctx context.Context) bool {
	if IsBackgroundUpdateCheckDisabled() {
		return false
	}
	go func() {
		timer := time.NewTimer(UpdateStartupCheckDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		_ = u.CheckLatest(ctx, true)
		ticker := time.NewTicker(UpdateCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = u.CheckLatest(ctx, true)
			}
		}
	}()
	return true
}

func (u *HubUpdater) runApplyInner(ctx context.Context) (ApplyUpdateOutcome, error) {
	if u.stateDir == "" {
		return ApplyUpdateOutcome{}, errors.New("webauth: read-only hub cannot stage updates")
	}
	if u.sourceErr != nil {
		return ApplyUpdateOutcome{}, u.sourceErr
	}

	swapMode := u.swapMode()
	u.mu.Lock()
	u.refreshCapabilitiesLocked()
	u.status.State = HubUpdateDownloading
	u.status.Error = nil
	u.mu.Unlock()

	resolved, err := u.resolveLatestRelease(ctx)
	if err != nil {
		return ApplyUpdateOutcome{}, err
	}
	candVer, okCand := kernel.ParseVersion(resolved.Version)
	if !okCand {
		return ApplyUpdateOutcome{}, fmt.Errorf("webauth: release tag %q isn't valid SemVer", resolved.Tag)
	}
	curVer, okCur := kernel.ParseVersion(u.currentVersion)
	if !okCur {
		return ApplyUpdateOutcome{}, fmt.Errorf("webauth: current version %q isn't valid SemVer", u.currentVersion)
	}
	cmpVer := candVer.Compare(curVer)
	if cmpVer < 0 {
		return ApplyUpdateOutcome{}, fmt.Errorf("webauth: release v%s is older than v%s; refusing downgrade", resolved.Version, u.currentVersion)
	}
	if cmpVer == 0 {
		return ApplyUpdateOutcome{}, fmt.Errorf("webauth: Mixtape Hub is already on v%s", u.currentVersion)
	}

	distDir, err := ensureDistDir(u.stateDir)
	if err != nil {
		return ApplyUpdateOutcome{}, err
	}
	stagingDir, cleanup, err := createPrivateStagingDir(distDir, "update-staging")
	if err != nil {
		return ApplyUpdateOutcome{}, err
	}
	defer cleanup()

	verified, err := u.fetchVerifiedTargets(ctx, resolved, swapMode, stagingDir)
	if err != nil {
		return ApplyUpdateOutcome{}, err
	}

	var hostStaged *verifiedTarget
	for i := range verified {
		if u.hostTarget != "" && verified[i].target == u.hostTarget {
			hostStaged = &verified[i]
			break
		}
	}
	if hostStaged != nil {
		if _, probeErr := ProbeStagedBinary(ctx, hostStaged.stagedPath); probeErr != nil {
			return ApplyUpdateOutcome{}, probeErr
		}
	}

	u.mu.Lock()
	u.status.State = HubUpdateApplying
	verCopy := resolved.Version
	u.status.LatestVersion = &verCopy
	ts := unixNow()
	u.status.CheckedAtUnix = &ts
	u.mu.Unlock()

	stagedTargets := make([]string, 0, len(verified))
	for _, item := range verified {
		dest := filepath.Join(distDir, "mxtp-"+item.target)
		if swapErr := installAtomicExecutable(item.stagedPath, dest, u.maxBinaryBytes); swapErr != nil {
			return ApplyUpdateOutcome{}, swapErr
		}
		stagedTargets = append(stagedTargets, item.target)
	}

	var installedExe string
	if hostStaged != nil {
		var installErr error
		installedExe, installErr = installHubBinary(swapMode, hostStaged.stagedPath, hostStaged.sha256, u.maxBinaryBytes)
		if installErr != nil {
			return ApplyUpdateOutcome{}, installErr
		}
	}

	u.mu.Lock()
	hasRestart := u.onRestart != nil
	u.mu.Unlock()

	installed := installedExe != ""
	restarting := installed && hasRestart
	execPath := ""
	if restarting {
		execPath = installedExe
	}
	managedReason := ""
	if !swapMode.CanSelfUpdate() {
		managedReason = swapMode.Reason
	} else if installed && !restarting {
		managedReason = "Updated Hub binary was installed on disk, but automatic restart isn't configured; restart Mixtape Hub to switch versions."
	}

	u.mu.Lock()
	if restarting {
		u.status.State = HubUpdateRestarting
	} else {
		u.status.State = HubUpdateAvailable
	}
	v2 := resolved.Version
	u.status.LatestVersion = &v2
	ts2 := unixNow()
	u.status.CheckedAtUnix = &ts2
	u.status.CanSelfUpdateHub = swapMode.CanSelfUpdate()
	u.status.CanStageClients = true
	if managedReason != "" {
		mr := managedReason
		u.status.HubManagedReason = &mr
	} else {
		u.status.HubManagedReason = nil
	}
	u.status.StagedTargets = append([]string(nil), stagedTargets...)
	u.status.Error = nil
	u.mu.Unlock()

	return ApplyUpdateOutcome{
		Restarting:       restarting,
		TargetVersion:    resolved.Version,
		StagedTargets:    stagedTargets,
		HubManagedReason: managedReason,
		ExecPath:         execPath,
	}, nil
}

type verifiedTarget struct {
	target     string
	stagedPath string
	sha256     string
}

func (u *HubUpdater) fetchVerifiedTargets(
	ctx context.Context,
	resolved ResolvedRelease,
	swapMode HubSwapMode,
	stagingDir string,
) ([]verifiedTarget, error) {
	if strings.TrimSpace(resolved.Tag) == "" {
		return nil, &updateSigError{
			msg: "Release signature verification failed: release tag is missing. Nothing was changed.",
		}
	}
	dlRoot := strings.TrimRight(resolved.DownloadBase.String(), "/")
	sumsURL, err := url.Parse(dlRoot + "/SHA256SUMS")
	if err != nil {
		return nil, err
	}
	sumsResp, err := u.fetchAllowlisted(ctx, sumsURL, UpdateMetaTimeout)
	if err != nil {
		return nil, err
	}
	sumsBytes, err := readBytesResponseCapped(sumsResp, MaxSHA256SumsBytes, "SHA256SUMS")
	if closeErr := sumsResp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
	if err != nil {
		return nil, err
	}

	sigURL, err := url.Parse(dlRoot + "/SHA256SUMS.sig")
	if err != nil {
		return nil, err
	}
	sigResp, err := u.fetchAllowlisted(ctx, sigURL, UpdateMetaTimeout)
	if err != nil {
		if errors.Is(err, ErrUpdateUntrustedHost) {
			return nil, err
		}
		return nil, &updateSigError{
			msg:   fmt.Sprintf("Release signature verification failed: couldn't download SHA256SUMS.sig for %s (%v). Nothing was changed.", resolved.Tag, err),
			cause: err,
		}
	}
	sigBytes, err := readBytesResponseCapped(sigResp, mcrypto.MaxPublicReleaseSigBytes, "SHA256SUMS.sig")
	if closeErr := sigResp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
	if err != nil {
		return nil, &updateSigError{
			msg:   fmt.Sprintf("Release signature verification failed: couldn't read SHA256SUMS.sig for %s (%v). Nothing was changed.", resolved.Tag, err),
			cause: err,
		}
	}

	verifyFn := u.verifyRelease
	if verifyFn == nil {
		verifyFn = mcrypto.VerifyPublicRelease
	}
	if _, vErr := verifyFn(sumsBytes, sigBytes, resolved.Tag); vErr != nil {
		return nil, formatPublicReleaseSigError(resolved.Tag, vErr)
	}

	sums, err := ParseSHA256SumsStrict(string(sumsBytes))
	if err != nil {
		return nil, err
	}

	type pendingTarget struct {
		target   string
		asset    string
		expected string
	}
	var toFetch []pendingTarget
	for _, target := range mcrypto.ClientTargets {
		asset := "mxtp-" + target
		if digest, ok := sums[asset]; ok {
			toFetch = append(toFetch, pendingTarget{target: target, asset: asset, expected: digest})
		}
	}
	if len(toFetch) == 0 {
		return nil, fmt.Errorf("%w: SHA256SUMS lists no mxtp binaries", ErrUpdateChecksum)
	}
	if swapMode.CanSelfUpdate() && u.hostTarget != "" {
		foundHost := false
		for _, item := range toFetch {
			if item.target == u.hostTarget {
				foundHost = true
				break
			}
		}
		if !foundHost {
			return nil, fmt.Errorf("%w: SHA256SUMS missing host target mxtp-%s", ErrUpdateChecksum, u.hostTarget)
		}
	}

	verified := make([]verifiedTarget, 0, len(toFetch))
	for _, item := range toFetch {
		assetURL, pErr := url.Parse(dlRoot + "/" + item.asset)
		if pErr != nil {
			return nil, pErr
		}
		resp, fErr := u.fetchAllowlisted(ctx, assetURL, UpdateBinaryTimeout)
		if fErr != nil {
			return nil, fErr
		}
		stagedPath := filepath.Join(stagingDir, item.asset)
		dErr := downloadBinaryVerified(resp, stagedPath, item.expected, u.maxBinaryBytes, item.asset)
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
		if dErr != nil {
			return nil, dErr
		}
		verified = append(verified, verifiedTarget{
			target:     item.target,
			stagedPath: stagedPath,
			sha256:     item.expected,
		})
	}
	return verified, nil
}

func readBytesResponseCapped(resp *http.Response, maxBytes int64, label string) ([]byte, error) {
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("%w: %s exceeded %d bytes", ErrTooLarge, label, maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", label, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: %s exceeded %d bytes", ErrTooLarge, label, maxBytes)
	}
	if resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength {
		return nil, fmt.Errorf("webauth: %s download was truncated", label)
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("webauth: %s was not valid UTF-8", label)
	}
	return data, nil
}

func downloadBinaryVerified(resp *http.Response, dest, expectedSHA256 string, maxBytes int64, assetName string) error {
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if resp.ContentLength > maxBytes {
		return fmt.Errorf("%w: %s exceeded %d bytes", ErrTooLarge, assetName, maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return fmt.Errorf("download %s: %w", assetName, err)
	}
	if int64(len(data)) > maxBytes {
		return fmt.Errorf("%w: %s exceeded %d bytes", ErrTooLarge, assetName, maxBytes)
	}
	if len(data) == 0 {
		return fmt.Errorf("%w: %s download was empty", ErrUpdateChecksum, assetName)
	}
	if resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength {
		return fmt.Errorf("%w: %s download was truncated", ErrUpdateChecksum, assetName)
	}

	sum := sha256.Sum256(data)
	actual := hex.EncodeToString(sum[:])
	if !SameSecret(actual, strings.ToLower(expectedSHA256)) {
		return fmt.Errorf("%w: %s digest mismatch", ErrUpdateChecksum, assetName)
	}
	// Atomically write verified executable into the private 0700 staging dir via safefs.
	return safefs.WriteAtomicPath(dest, data, 0o755)
}

func installAtomicExecutable(src, dest string, maxBytes int64) error {
	data, err := safefs.ReadBoundedRegular(src, maxBytes)
	if err != nil {
		return err
	}
	return safefs.WriteAtomicPath(dest, data, 0o755)
}

func installHubBinary(mode HubSwapMode, stagedHostBin, sha256Hex string, maxBytes int64) (string, error) {
	switch mode.Kind {
	case SwapModeManagedReadOnly:
		return "", nil
	case SwapModeAtomicInPlace:
		if err := installAtomicExecutable(stagedHostBin, mode.ExePath, maxBytes); err != nil {
			return "", err
		}
		return mode.ExePath, nil
	case SwapModeVersionedSymlink:
		sha16 := sha256Hex
		if len(sha16) > 16 {
			sha16 = sha16[:16]
		}
		verDir := filepath.Join(mode.LibDir, "versions", sha16)
		if err := os.MkdirAll(verDir, 0o755); err != nil { // #nosec G301 -- versioned executable dir matches Rust self_update
			return "", err
		}
		destBin := filepath.Join(verDir, mode.BinName)
		if err := installAtomicExecutable(stagedHostBin, destBin, maxBytes); err != nil {
			return "", err
		}
		if err := safefs.WriteAtomicPath(filepath.Join(verDir, ".install-complete"), []byte("ok\n"), 0o644); err != nil {
			return "", err
		}
		curLink := filepath.Join(mode.LibDir, "current")
		if prevTarget, err := os.Readlink(curLink); err == nil {
			if prevErr := atomicSymlink(prevTarget, filepath.Join(mode.LibDir, "previous")); prevErr != nil {
				_ = prevErr
			}
		}
		relTarget := filepath.Join("versions", sha16, mode.BinName)
		if err := atomicSymlink(relTarget, curLink); err != nil {
			return "", err
		}
		return curLink, nil
	default:
		return "", nil
	}
}

func atomicSymlink(target, linkPath string) error {
	parent := filepath.Dir(linkPath)
	if err := safefs.CheckNoSymlinksAlong(parent); err != nil {
		return err
	}
	tmp := filepath.Join(parent, ".link.new."+randomHex8())
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, linkPath); err != nil {
		if rmErr := os.Remove(tmp); rmErr != nil {
			_ = rmErr
		}
		return err
	}
	return nil
}

func ensureDistDir(stateDir string) (string, error) {
	distDir := filepath.Join(stateDir, "dist")
	if err := safefs.CheckNoSymlinksAlong(distDir); err != nil {
		return "", err
	}
	info, err := os.Lstat(distDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if mkErr := os.MkdirAll(distDir, 0o755); mkErr != nil { // #nosec G301 -- dist dir matches Rust ensure_dist_dir
			return "", mkErr
		}
		return distDir, nil
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("%w: %s is not a regular directory", ErrUnsafePath, distDir)
	}
	return distDir, nil
}

func createPrivateStagingDir(parent, prefix string) (string, func(), error) {
	if err := safefs.CheckNoSymlinksAlong(parent); err != nil {
		return "", func() {}, err
	}
	path := filepath.Join(parent, "."+prefix+"-"+randomHex8())
	if err := os.Mkdir(path, 0o700); err != nil {
		return "", func() {}, err
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		if rmErr := os.RemoveAll(path); rmErr != nil {
			_ = rmErr
		}
		return "", func() {}, fmt.Errorf("%w: unsafe staging dir", ErrUnsafePath)
	}
	if chErr := os.Chmod(path, 0o700); chErr != nil { // #nosec G302 -- 0700 private staging directory
		if rmErr := os.RemoveAll(path); rmErr != nil {
			_ = rmErr
		}
		return "", func() {}, chErr
	}
	return path, func() {
		if rmErr := os.RemoveAll(path); rmErr != nil {
			_ = rmErr
		}
	}, nil
}

func isRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func randomHex8() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic("webauth: rand failed: " + err.Error())
	}
	return hex.EncodeToString(buf[:])
}

func cloneUpdateStatus(st HubUpdateStatus) HubUpdateStatus {
	cp := st
	if st.LatestVersion != nil {
		v := *st.LatestVersion
		cp.LatestVersion = &v
	}
	if st.CheckedAtUnix != nil {
		v := *st.CheckedAtUnix
		cp.CheckedAtUnix = &v
	}
	if st.HubManagedReason != nil {
		v := *st.HubManagedReason
		cp.HubManagedReason = &v
	}
	if st.Error != nil {
		v := *st.Error
		cp.Error = &v
	}
	cp.StagedTargets = append([]string(nil), st.StagedTargets...)
	return cp
}
