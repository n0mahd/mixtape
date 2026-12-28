//go:build unix

package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/updater"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	maxMxtpBinaryBytes int64 = 80 * 1024 * 1024
	maxMxtpTextBytes   int64 = 256 * 1024
)

// InstallOutcome reports a verified mxtp installation into ~/.local/bin/mxtp.
type InstallOutcome struct {
	Path             string `json:"path"`
	Target           string `json:"target"`
	Bytes            int64  `json:"bytes"`
	SHA256           string `json:"sha256"`
	ChecksumVerified bool   `json:"checksum_verified"`
}

// ThisMxtpTarget returns the platform target string matching Mixtape's release filenames.
func ThisMxtpTarget() (string, error) {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "linux/amd64":
		return "linux-x86_64", nil
	case "linux/arm64":
		return "linux-aarch64", nil
	case "darwin/amd64":
		return "macos-x86_64", nil
	case "darwin/arm64":
		return "macos-aarch64", nil
	default:
		return "", fmt.Errorf("automatic mxtp installation is not supported on %s-%s", runtime.GOOS, runtime.GOARCH)
	}
}

func isHTTPAllowedHost(host string) bool {
	h := strings.ToLower(host)
	if h == "127.0.0.1" || h == "localhost" {
		return true
	}
	prefix, ok := strings.CutSuffix(h, ".ts.net")
	if !ok || prefix == "" {
		return false
	}
	for l := range strings.SplitSeq(prefix, ".") {
		if l == "" || len(l) > 63 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return false
		}
		for i := range len(l) {
			b := l[i]
			if (b < 'a' || b > 'z') && (b < '0' || b > '9') && b != '-' {
				return false
			}
		}
	}
	return true
}

func validateMxtpDownloadURL(raw string) (*url.URL, error) {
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
	if u.User != nil || u.Fragment != "" || u.Hostname() == "" {
		return nil, errors.New("download URL must not include credentials or fragments")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return u, nil
	case "http":
		if isHTTPAllowedHost(u.Hostname()) {
			return u, nil
		}
		return nil, errors.New("refusing to download mxtp over unencrypted http:// (use https://, localhost, 127.0.0.1, or .ts.net)")
	default:
		return nil, fmt.Errorf("unsupported download scheme %q", u.Scheme)
	}
}

func newMxtpHTTPClient(initialScheme string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 5 {
				return errors.New("too many redirects")
			}
			if !strings.EqualFold(initialScheme, "https") {
				return errors.New("refusing redirect on cleartext http://")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return errors.New("refusing redirect downgrade from https://")
			}
			return nil
		},
	}
}

func fetchMxtpText(ctx context.Context, rawURL string, maxBytes int64) (string, error) {
	u, err := validateMxtpDownloadURL(rawURL)
	if err != nil {
		return "", err
	}
	return fetchMxtpTextWithClient(ctx, newMxtpHTTPClient(u.Scheme, 20*time.Second), u, maxBytes)
}

func fetchMxtpBytesWithClient(ctx context.Context, client *http.Client, u *url.URL, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil) // #nosec G704 -- URL validated by validateMxtpDownloadURL or updater.ValidateReleaseURL
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req) // #nosec G704 -- strict per-hop redirect validation enforced by client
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

func fetchMxtpTextWithClient(ctx context.Context, client *http.Client, u *url.URL, maxBytes int64) (string, error) {
	data, err := fetchMxtpBytesWithClient(ctx, client, u, maxBytes)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func parseInstallScriptSHA256(script, target string) (string, bool) {
	needle := target + ") sum="
	for line := range strings.SplitSeq(script, "\n") {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, needle); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 && isHex64(fields[0]) {
				return strings.ToLower(fields[0]), true
			}
		}
	}
	return "", false
}

func parseSHA256OrBare(text, filename string) (string, bool) {
	if digest, ok := updater.ParseSHA256SUMSEntry(text, filename); ok {
		return digest, true
	}
	lines := 0
	var bare string
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines++
		fields := strings.Fields(line)
		if len(fields) == 1 && isHex64(fields[0]) {
			bare = strings.ToLower(fields[0])
		}
	}
	if lines == 1 && bare != "" {
		return bare, true
	}
	return "", false
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') && (b < 'A' || b > 'F') {
			return false
		}
	}
	return true
}

func prepareMxtpDestination(home string) (string, error) {
	if !filepath.IsAbs(home) {
		return "", errors.New("home must be an absolute path")
	}
	localDir := filepath.Join(home, ".local")
	binDir := filepath.Join(localDir, "bin")
	for _, d := range []string{localDir, binDir} {
		if info, err := os.Lstat(d); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return "", fmt.Errorf("refusing symlink or non-directory at %s", d)
			}
		} else if errors.Is(err, os.ErrNotExist) {
			if mkErr := os.Mkdir(d, 0o755); mkErr != nil { // #nosec G301 -- ~/.local/bin
				return "", fmt.Errorf("create %s: %w", d, mkErr)
			}
		} else {
			return "", fmt.Errorf("inspect %s: %w", d, err)
		}
	}
	dest := filepath.Join(binDir, "mxtp")
	if info, err := os.Lstat(dest); err == nil {
		if info.IsDir() {
			return "", fmt.Errorf("refusing to replace directory at %s", dest)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			allowedPrefix := filepath.Clean(filepath.Join(localDir, "lib", "mixtape"))
			linkTarget, lErr := os.Readlink(dest)
			if lErr != nil {
				return "", fmt.Errorf("inspect symlink %s: %w", dest, lErr)
			}
			resolved := linkTarget
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(binDir, resolved)
			}
			cleaned := filepath.Clean(resolved)
			if cleaned != allowedPrefix && !strings.HasPrefix(cleaned, allowedPrefix+string(filepath.Separator)) {
				return "", fmt.Errorf("refusing to overwrite symlink at %s pointing outside ~/.local/lib/mixtape", dest)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect %s: %w", dest, err)
	}
	return dest, nil
}

func installVerifiedMxtp(ctx context.Context, home, binaryURL, target, expectedSHA string) (InstallOutcome, error) {
	u, err := validateMxtpDownloadURL(binaryURL)
	if err != nil {
		return InstallOutcome{}, err
	}
	return installVerifiedMxtpWithClient(ctx, newMxtpHTTPClient(u.Scheme, 120*time.Second), home, u, target, expectedSHA)
}

func installVerifiedMxtpWithClient(ctx context.Context, client *http.Client, home string, u *url.URL, target, expectedSHA string) (InstallOutcome, error) {
	if !isHex64(expectedSHA) {
		return InstallOutcome{}, fmt.Errorf("invalid SHA-256 checksum for mxtp-%s. Nothing was installed", target)
	}
	dest, err := prepareMxtpDestination(home)
	if err != nil {
		return InstallOutcome{}, err
	}
	binDir := filepath.Dir(dest)
	var rnd [8]byte
	if _, rErr := io.ReadFull(rand.Reader, rnd[:]); rErr != nil {
		return InstallOutcome{}, fmt.Errorf("random temp suffix: %w", rErr)
	}
	tmpPath := filepath.Join(binDir, ".mxtp.tmp."+hex.EncodeToString(rnd[:]))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil) // #nosec G704 -- URL validated by validateMxtpDownloadURL or updater.ValidateReleaseURL
	if err != nil {
		return InstallOutcome{}, err
	}
	resp, err := client.Do(req) // #nosec G704 -- strict per-hop redirect validation enforced by client
	if err != nil {
		return InstallOutcome{}, fmt.Errorf("download mxtp binary: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return InstallOutcome{}, fmt.Errorf("download mxtp binary: HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- random temp file in verified ~/.local/bin
	if err != nil {
		return InstallOutcome{}, fmt.Errorf("create temp file %s: %w", tmpPath, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			if rmErr := os.Remove(tmpPath); rmErr != nil {
				_ = rmErr
			}
		}
	}()

	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxMxtpBinaryBytes+1))
	syncErr := f.Sync()
	closeErr := f.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		return InstallOutcome{}, errors.New("couldn't write downloaded mxtp binary to disk")
	}
	if n == 0 || n > maxMxtpBinaryBytes {
		return InstallOutcome{}, errors.New("downloaded mxtp binary was empty or exceeded 80 MiB limit")
	}
	actualSHA := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(actualSHA, expectedSHA) {
		return InstallOutcome{}, fmt.Errorf("sha-256 verification failed for mxtp-%s: expected %s, got %s. Nothing was installed", target, expectedSHA, actualSHA)
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil { // #nosec G302 -- executable binary
		return InstallOutcome{}, fmt.Errorf("mark mxtp executable: %w", err)
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return InstallOutcome{}, fmt.Errorf("install mxtp to %s: %w", dest, err)
	}
	cleanup = false
	return InstallOutcome{
		Path:             dest,
		Target:           target,
		Bytes:            n,
		SHA256:           actualSHA,
		ChecksumVerified: true,
	}, nil
}

// InstallMxtpFromHub downloads mxtp for this platform from hubOrigin, verifies SHA-256,
// and installs atomically to ~/.local/bin/mxtp.
func InstallMxtpFromHub(ctx context.Context, home, hubOrigin string) (InstallOutcome, error) {
	target, err := ThisMxtpTarget()
	if err != nil {
		return InstallOutcome{}, err
	}
	base := strings.TrimRight(strings.TrimSpace(hubOrigin), "/")
	if _, err := validateMxtpDownloadURL(base); err != nil {
		return InstallOutcome{}, err
	}
	filename := "mxtp-" + target
	binaryURL := base + "/install/" + filename
	shaURL := binaryURL + ".sha256"
	scriptURL := base + "/install"

	var expectedSHA string
	if shaText, err := fetchMxtpText(ctx, shaURL, 4096); err == nil {
		if d, ok := parseSHA256OrBare(shaText, filename); ok {
			expectedSHA = d
		}
	}
	if expectedSHA == "" {
		scriptText, err := fetchMxtpText(ctx, scriptURL, maxMxtpTextBytes)
		if err != nil {
			return InstallOutcome{}, fmt.Errorf("couldn't fetch a SHA-256 checksum for %s from this hub. Nothing was installed", filename)
		}
		if strings.Contains(scriptText, "No mxtp builds on this hub yet") {
			return InstallOutcome{}, errors.New("this hub has no mxtp builds to hand out yet. Add client builds to your hub first")
		}
		d, ok := parseInstallScriptSHA256(scriptText, target)
		if !ok {
			return InstallOutcome{}, fmt.Errorf("this hub didn't provide a valid SHA-256 checksum for %s. Nothing was installed", filename)
		}
		expectedSHA = d
	}
	return installVerifiedMxtp(ctx, home, binaryURL, target, expectedSHA)
}

// InstallMxtpFromGitHub resolves the latest Mixtape GitHub release, verifies
// SHA256SUMS against its Ed25519 SSHSIG signature (SHA256SUMS.sig) and release
// tag, verifies the downloaded binary's SHA-256, and installs mxtp atomically
// to ~/.local/bin/mxtp.
func InstallMxtpFromGitHub(ctx context.Context, home string) (InstallOutcome, error) {
	return installMxtpFromGitHubWith(
		ctx,
		home,
		nil,
		strings.TrimSpace(os.Getenv("MIXTAPE_RELEASE_URL")),
		mcrypto.VerifyPublicRelease,
	)
}

func installMxtpFromGitHubWith(
	ctx context.Context,
	home string,
	transport http.RoundTripper,
	overrideURL string,
	verifyRelease updater.VerifyReleaseFunc,
) (InstallOutcome, error) {
	target, err := ThisMxtpTarget()
	if err != nil {
		return InstallOutcome{}, err
	}
	rel, err := updater.ResolveRelease(ctx, transport, overrideURL)
	if err != nil {
		return InstallOutcome{}, err
	}
	if strings.TrimSpace(rel.Tag) == "" {
		return InstallOutcome{}, errors.New("release signature verification failed: release tag is missing. Nothing was installed")
	}
	overrideAuthority := ""
	if overrideURL != "" {
		if u, uErr := updater.ValidateHTTPSURL(overrideURL); uErr == nil {
			overrideAuthority = updater.CanonicalHTTPSAuthority(u)
		}
	}
	base := strings.TrimRight(rel.DownloadBase, "/")
	filename := "mxtp-" + target
	sumsURL, err := updater.ValidateReleaseURL(base+"/SHA256SUMS", overrideAuthority)
	if err != nil {
		return InstallOutcome{}, fmt.Errorf("download release checksums (SHA256SUMS): %w", err)
	}
	sigURL, err := updater.ValidateReleaseURL(base+"/SHA256SUMS.sig", overrideAuthority)
	if err != nil {
		return InstallOutcome{}, fmt.Errorf("download release signature (SHA256SUMS.sig): %w", err)
	}
	metaClient := updater.NewStrictHTTPClient(transport, overrideAuthority, 20*time.Second)
	sumsBytes, err := fetchMxtpBytesWithClient(ctx, metaClient, sumsURL, maxMxtpTextBytes)
	if err != nil {
		return InstallOutcome{}, fmt.Errorf("download release checksums (SHA256SUMS): %w", err)
	}
	sigBytes, err := fetchMxtpBytesWithClient(ctx, metaClient, sigURL, mcrypto.MaxPublicReleaseSigBytes)
	if err != nil {
		return InstallOutcome{}, fmt.Errorf("release signature verification failed: couldn't download SHA256SUMS.sig for %s (%w). Nothing was installed", rel.Tag, err)
	}
	if verifyRelease == nil {
		verifyRelease = mcrypto.VerifyPublicRelease
	}
	if _, vErr := verifyRelease(sumsBytes, sigBytes, rel.Tag); vErr != nil {
		return InstallOutcome{}, updater.FormatReleaseSigError(rel.Tag, vErr)
	}
	sumsMap, err := updater.ParseSHA256SUMSStrict(string(sumsBytes))
	if err != nil {
		return InstallOutcome{}, fmt.Errorf("the release SHA256SUMS file is invalid (%w). Nothing was installed", err)
	}
	expectedSHA, ok := sumsMap[filename]
	if !ok {
		return InstallOutcome{}, fmt.Errorf("the release SHA256SUMS file has no checksum for %s. Nothing was installed", filename)
	}
	binURL, err := updater.ValidateReleaseURL(base+"/"+filename, overrideAuthority)
	if err != nil {
		return InstallOutcome{}, fmt.Errorf("download mxtp binary: %w", err)
	}
	binClient := updater.NewStrictHTTPClient(transport, overrideAuthority, 120*time.Second)
	return installVerifiedMxtpWithClient(ctx, binClient, home, binURL, target, expectedSHA)
}

func isSafeSandboxPathLine(line string) bool {
	rest, ok := strings.CutPrefix(line, "ReadWritePaths=-/")
	if !ok || rest == "" {
		return false
	}
	for i := range len(rest) {
		b := rest[i]
		if b <= 0x20 || b == 0x7f || b == '"' || b == '\\' || b == '%' {
			return false
		}
	}
	return true
}

func writeUnitFileAtomic(path string, content []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- systemd/launchd user dir
		return err
	}
	root, err := safefs.OpenRootNoSymlinkAncestors(dir)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	return root.WriteAtomic(filepath.Base(path), content, mode)
}

// EnableBackgroundSync installs and starts mxtp background sync services (systemd on Linux, launchd on macOS).
func EnableBackgroundSync(home, mxtpBin string) RunOutput {
	if runtime.GOOS == "linux" {
		return enableLinuxBackgroundSync(home, mxtpBin)
	}
	if runtime.GOOS == "darwin" {
		return enableMacosBackgroundSync(home)
	}
	return FailedOutput("Background sync setup is supported on Linux and macOS.")
}

func enableLinuxBackgroundSync(home, mxtpBin string) RunOutput {
	systemctl := FindOnPath("systemctl")
	if systemctl == "" {
		return FailedOutput("systemd isn't available here, so background sync wasn't enabled.")
	}
	if check := Run(systemctl, []string{"--user", "show-environment"}, 5*time.Second, nil); !check.OK {
		return FailedOutput("systemd user services aren't active for this session, so updates will only run when you press Sync now.")
	}
	units := systemdUnitsDir(home)
	serviceText := mxtpServiceTemplate
	if sandbox := Run(mxtpBin, []string{"sandbox-paths"}, 10*time.Second, nil); sandbox.OK {
		for line := range strings.SplitSeq(sandbox.Text, "\n") {
			t := strings.TrimSpace(line)
			if isSafeSandboxPathLine(t) {
				serviceText += t + "\n"
			}
		}
	}
	if err := writeUnitFileAtomic(filepath.Join(units, "mxtp.service"), []byte(serviceText), 0o644); err != nil {
		return FailedOutput(err.Error())
	}
	if err := writeUnitFileAtomic(filepath.Join(units, "mxtp.timer"), []byte(mxtpTimerTemplate), 0o644); err != nil {
		return FailedOutput(err.Error())
	}
	if err := writeUnitFileAtomic(filepath.Join(units, "mxtp-wake.service"), []byte(mxtpWakeServiceTemplate), 0o644); err != nil {
		return FailedOutput(err.Error())
	}
	if rel := Run(systemctl, []string{"--user", "daemon-reload"}, 15*time.Second, nil); !rel.OK {
		return FailedOutput("Couldn't reload systemd user units: " + rel.Text)
	}
	if tim := Run(systemctl, []string{"--user", "enable", "--now", "mxtp.timer"}, 15*time.Second, nil); !tim.OK {
		return FailedOutput("Couldn't enable mxtp.timer: " + tim.Text)
	}
	wake := Run(systemctl, []string{"--user", "enable", "--now", "mxtp-wake.service"}, 15*time.Second, nil)
	zero := 0
	if wake.OK {
		return RunOutput{OK: true, Code: &zero, Text: "Background sync enabled (mxtp.timer and mxtp-wake.service)."}
	}
	return RunOutput{OK: true, Code: &zero, Text: "Background sync enabled (mxtp.timer active; instant wake listener couldn't start)."}
}

func enableMacosBackgroundSync(home string) RunOutput {
	launchctl := FindOnPath("launchctl")
	if launchctl == "" {
		return FailedOutput("launchctl isn't available here.")
	}
	uidRaw, ok := Output("id", []string{"-u"})
	if !ok {
		return FailedOutput("Couldn't determine your user ID for launchd.")
	}
	uid := strings.TrimSpace(uidRaw)
	agentsDir := filepath.Join(home, "Library", "LaunchAgents")
	logsDir := filepath.Join(home, "Library", "Logs")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil { // #nosec G301
		return FailedOutput(fmt.Sprintf("Couldn't prepare LaunchAgents folder: %v", err))
	}
	if err := os.MkdirAll(logsDir, 0o755); err != nil { // #nosec G301
		return FailedOutput(fmt.Sprintf("Couldn't prepare Logs folder: %v", err))
	}

	plistPath := filepath.Join(agentsDir, "mxtp.plist")
	wakePath := filepath.Join(agentsDir, "mxtp-wake.plist")
	plist := strings.ReplaceAll(mxtpPlistTemplate, "__HOME__", home)
	wakePlist := strings.ReplaceAll(mxtpWakePlistTemplate, "__HOME__", home)
	if err := writeUnitFileAtomic(plistPath, []byte(plist), 0o644); err != nil {
		return FailedOutput(err.Error())
	}
	if err := writeUnitFileAtomic(wakePath, []byte(wakePlist), 0o644); err != nil {
		return FailedOutput(err.Error())
	}

	guiDom := "gui/" + uid
	userDom := "user/" + uid
	_ = Run(launchctl, []string{"bootout", guiDom + "/dev.mxtp.mxtp"}, 10*time.Second, nil)
	_ = Run(launchctl, []string{"bootout", userDom + "/dev.mxtp.mxtp"}, 10*time.Second, nil)
	timerOK := Run(launchctl, []string{"bootstrap", guiDom, plistPath}, 10*time.Second, nil).OK ||
		Run(launchctl, []string{"bootstrap", userDom, plistPath}, 10*time.Second, nil).OK
	if !timerOK {
		return FailedOutput("Couldn't start the launchd background sync agent.")
	}
	_ = Run(launchctl, []string{"bootout", guiDom + "/dev.mxtp.mxtp-wake"}, 10*time.Second, nil)
	_ = Run(launchctl, []string{"bootout", userDom + "/dev.mxtp.mxtp-wake"}, 10*time.Second, nil)
	wakeOK := Run(launchctl, []string{"bootstrap", guiDom, wakePath}, 10*time.Second, nil).OK ||
		Run(launchctl, []string{"bootstrap", userDom, wakePath}, 10*time.Second, nil).OK
	zero := 0
	if wakeOK {
		return RunOutput{OK: true, Code: &zero, Text: "Background sync enabled (launchd agents active)."}
	}
	return RunOutput{OK: true, Code: &zero, Text: "Background sync enabled (every-minute launchd agent active)."}
}

// EnableLinuxHubService installs and starts mixtape-hub.service via systemd --user.
func EnableLinuxHubService(home string) (string, error) {
	systemctl := FindOnPath("systemctl")
	if systemctl == "" {
		return "", errors.New("systemctl isn't available on this machine")
	}
	if check := Run(systemctl, []string{"--user", "show-environment"}, 5*time.Second, nil); !check.OK {
		return "", errors.New("systemd user services aren't active for this session")
	}
	unitPath := filepath.Join(systemdUnitsDir(home), LinuxHubUnit)
	if err := writeUnitFileAtomic(unitPath, []byte(hubServiceTemplate), 0o644); err != nil {
		return "", err
	}
	if rel := Run(systemctl, []string{"--user", "daemon-reload"}, 15*time.Second, nil); !rel.OK {
		return "", fmt.Errorf("couldn't reload systemd user units: %s", rel.Text)
	}
	if en := Run(systemctl, []string{"--user", "enable", "--now", LinuxHubUnit}, 15*time.Second, nil); !en.OK {
		return "", fmt.Errorf("couldn't start %s: %s", LinuxHubUnit, en.Text)
	}
	return "Started mixtape-hub.service.", nil
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}

// EnableMacosHubService writes ~/Library/LaunchAgents/dev.mxtp.hub.plist and bootstraps it.
func EnableMacosHubService(home, mxtpBin string) (string, error) {
	launchctl := FindOnPath("launchctl")
	if launchctl == "" {
		return "", errors.New("launchctl isn't available on this machine")
	}
	uidRaw, ok := Output("id", []string{"-u"})
	if !ok {
		return "", errors.New("couldn't determine your user ID for launchd")
	}
	uid := strings.TrimSpace(uidRaw)
	homeClean := strings.TrimRight(home, "/")
	hubCfg := filepath.Join(homeClean, ".config", "mixtape", "hub.toml")
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>hub</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>%s</string>
    <key>MIXTAPE_HUB_CONFIG</key>
    <string>%s</string>
    <key>PATH</key>
    <string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>5</integer>
  <key>Umask</key>
  <integer>63</integer>
  <key>ProcessType</key>
  <string>Background</string>
  <key>StandardOutPath</key>
  <string>%s/Library/Logs/mixtape-hub.log</string>
  <key>StandardErrorPath</key>
  <string>%s/Library/Logs/mixtape-hub.log</string>
</dict>
</plist>
`, MacosHubLabel, xmlEscape(mxtpBin), xmlEscape(homeClean), xmlEscape(hubCfg), xmlEscape(homeClean), xmlEscape(homeClean))

	plistPath := filepath.Join(homeClean, "Library", "LaunchAgents", MacosHubPlist)
	if err := os.MkdirAll(filepath.Join(homeClean, "Library", "Logs"), 0o755); err != nil { // #nosec G301
		return "", err
	}
	if err := writeUnitFileAtomic(plistPath, []byte(plist), 0o600); err != nil {
		return "", err
	}
	guiDom := "gui/" + uid
	userDom := "user/" + uid
	_ = Run(launchctl, []string{"bootout", guiDom + "/" + MacosHubLabel}, 10*time.Second, nil)
	_ = Run(launchctl, []string{"bootout", userDom + "/" + MacosHubLabel}, 10*time.Second, nil)
	started := Run(launchctl, []string{"bootstrap", guiDom, plistPath}, 10*time.Second, nil).OK ||
		Run(launchctl, []string{"bootstrap", userDom, plistPath}, 10*time.Second, nil).OK
	if !started {
		return "", errors.New("couldn't start the launchd Hub agent")
	}
	return "Started dev.mxtp.hub launchd agent.", nil
}
