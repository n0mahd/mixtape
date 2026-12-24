package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/overlay"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// MaxClientBuildBytes caps downloaded mxtp self-update binaries (64 MiB).
	MaxClientBuildBytes int64 = 64 * 1024 * 1024
	// RetryRefusedBuildSecs waits 1 hour before retrying a hash-mismatched download.
	RetryRefusedBuildSecs uint64 = 3600

	probeTimeout       = 5 * time.Second
	installCompleteTag = ".install-complete"
)

// ThisTarget returns the manifest client_builds target name for this OS/arch
// (e.g. "linux-x86_64", "macos-aarch64"), or "" if unsupported.
func ThisTarget() string {
	var osPart string
	switch runtime.GOOS {
	case "linux":
		osPart = "linux"
	case "darwin":
		osPart = "macos"
	default:
		return ""
	}
	var archPart string
	switch runtime.GOARCH {
	case "amd64":
		archPart = "x86_64"
	case "arm64":
		archPart = "aarch64"
	default:
		return ""
	}
	target := osPart + "-" + archPart
	if slices.Contains(crypto.ClientTargets, target) {
		return target
	}
	return ""
}

// UpdateLayout defines the versioned self-update directory structure under HOME.
type UpdateLayout struct {
	Lib     string
	BinLink string
	State   string
}

// NewUpdateLayout constructs the standard ~/.local/{lib,bin,state} layout.
func NewUpdateLayout(home string) UpdateLayout {
	return UpdateLayout{
		Lib:     filepath.Join(home, ".local", "lib", "mixtape"),
		BinLink: filepath.Join(home, ".local", "bin", "mxtp"),
		State:   filepath.Join(home, ".local", "state", "mixtape-client", "update-state.json"),
	}
}

// VersionsDir returns ~/.local/lib/mixtape/versions.
func (l UpdateLayout) VersionsDir() string { return filepath.Join(l.Lib, "versions") }

// CurrentLink returns ~/.local/lib/mixtape/current.
func (l UpdateLayout) CurrentLink() string { return filepath.Join(l.Lib, "current") }

// PreviousLink returns ~/.local/lib/mixtape/previous.
func (l UpdateLayout) PreviousLink() string { return filepath.Join(l.Lib, "previous") }

// BinaryPath returns versions/<prefix>/mxtp.
func (l UpdateLayout) BinaryPath(prefix string) string {
	return filepath.Join(l.VersionsDir(), prefix, "mxtp")
}

// UpdateStatus records the outcome of the last self-update swap.
type UpdateStatus string

const (
	// UpdatePending means the new binary was swapped in and is running its first pass.
	UpdatePending UpdateStatus = "pending"
	// UpdateOK means the new binary passed its first run and settled.
	UpdateOK UpdateStatus = "ok"
	// UpdateRolledBack means the new binary failed probe or first pass and was rolled back.
	UpdateRolledBack UpdateStatus = "rolled_back"
	// UpdateRefused means the downloaded binary SHA-256 did not match the owner-signed digest.
	UpdateRefused UpdateStatus = "refused"
)

// UpdateState is persisted at ~/.local/state/mixtape-client/update-state.json (0600).
type UpdateState struct {
	FromSHA256   string       `json:"from_sha256"`
	TargetSHA256 string       `json:"target_sha256"`
	Status       UpdateStatus `json:"status"`
	Detail       string       `json:"detail,omitempty"`
	At           *uint64      `json:"at,omitempty"`
}

// LoadUpdateState loads update-state.json if present and valid.
func LoadUpdateState(path string) (UpdateState, bool) {
	raw, err := safefs.ReadBoundedRegular(path, 64*1024)
	if err != nil {
		return UpdateState{}, false
	}
	var st UpdateState
	if err := json.Unmarshal(raw, &st); err != nil {
		return UpdateState{}, false
	}
	return st, true
}

// Save writes update-state.json atomically with mode 0600.
func (u UpdateState) Save(path string) error {
	data, err := json.MarshalIndent(u, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writePrivateConfig(path, data)
}

// Problem converts a RolledBack or Refused UpdateState into a typed ReportedProblem.
func (u UpdateState) Problem() (catalog.ReportedProblem, bool) {
	to := shortHex(u.TargetSHA256, 8)
	from := shortHex(u.FromSHA256, 8)
	detail := u.Detail
	if detail == "" {
		detail = "it failed"
	}
	switch u.Status {
	case UpdateRolledBack:
		return catalog.ReportedProblem{
			Kind: catalog.ProblemBuildRolledBack{},
			Text: fmt.Sprintf("the mxtp build %s your passkey signed didn't work here (%s), so this machine went back to build %s; it won't try %s again until an update signs a newer build", to, detail, from, to),
		}, true
	case UpdateRefused:
		return catalog.ReportedProblem{
			Kind: catalog.ProblemBuildRefused{},
			Text: fmt.Sprintf("the hub's mxtp build isn't the one your passkey signed (%s), so this machine stays at build %s; put the signed build back in the hub's dist folder, or send an update to sign the new one", detail, from),
		}, true
	case UpdatePending, UpdateOK:
		return catalog.ReportedProblem{}, false
	default:
		return catalog.ReportedProblem{}, false
	}
}

// BuildSource abstracts downloading a client build binary (Hub or fake in tests).
type BuildSource interface {
	DownloadBuild(ctx context.Context, target string, out io.Writer, limit int64) error
}

// HubBuildSource downloads client builds from `<hub>/install/mxtp-<target>`.
type HubBuildSource struct {
	Hub  string
	HTTP *HubHTTPClient
}

// DownloadBuild fetches the target build via HubHTTPClient.ClientBuild.
func (h HubBuildSource) DownloadBuild(ctx context.Context, target string, out io.Writer, limit int64) error {
	c := h.HTTP
	if c == nil {
		c = defaultHubHTTP
	}
	return c.ClientBuild(ctx, h.Hub, target, out, limit)
}

// UpdateOutcomeKind classifies the result of ConsiderSelfUpdate / ApplySelfUpdate.
type UpdateOutcomeKind uint8

const (
	// UpdateOutcomeIdle means the running binary already matches or self-update is not applicable.
	UpdateOutcomeIdle UpdateOutcomeKind = iota
	// UpdateOutcomeUpdated means the new binary was swapped in and successfully ran the pass.
	UpdateOutcomeUpdated
	// UpdateOutcomeProblem means self-update failed or was refused; the caller reports Problem.
	UpdateOutcomeProblem
)

// UpdateOutcome is returned by ApplySelfUpdate.
type UpdateOutcome struct {
	Kind    UpdateOutcomeKind
	Problem *catalog.ReportedProblem
}

// UpdateRequest holds inputs for ApplySelfUpdate.
type UpdateRequest struct {
	Layout    UpdateLayout
	Target    string
	Expected  crypto.ClientBuild
	ChildArgs []string
	Now       uint64
}

// WantedBuild returns the owner-signed ClientBuild for target (delegated updates
// never modify client_builds, so state.LastClientBuilds stands).
func WantedBuild(rel ApplicableRelease, state State, target string) (crypto.ClientBuild, bool) {
	var builds map[string]crypto.ClientBuild
	if rel.TrustLevel().Kind == crypto.TrustKindOwner {
		builds = rel.Manifest().ClientBuilds
	} else {
		builds = state.LastClientBuilds
	}
	b, ok := builds[target]
	return b, ok
}

// ConsiderSelfUpdate verifies signed against state and runs ApplySelfUpdate if
// an owner-signed client_build for ThisTarget differs from the installed binary.
func ConsiderSelfUpdate(ctx context.Context, layout UpdateLayout, hub string, state State, signed crypto.SignedRelease, childArgs []string, now uint64, source BuildSource) UpdateOutcome {
	target := ThisTarget()
	if target == "" {
		return UpdateOutcome{Kind: UpdateOutcomeIdle}
	}
	checked, err := CheckReleaseAt(signed, state, hub, now)
	if err != nil {
		return UpdateOutcome{Kind: UpdateOutcomeIdle}
	}
	expected, ok := WantedBuild(checked.Release, state, target)
	if !ok {
		return UpdateOutcome{Kind: UpdateOutcomeIdle}
	}
	return ApplySelfUpdate(ctx, UpdateRequest{
		Layout:    layout,
		Target:    target,
		Expected:  expected,
		ChildArgs: childArgs,
		Now:       now,
	}, source, func() {
		restartOverlayIfLiveHome(ctx, layout)
	})
}

// ApplySelfUpdate downloads, verifies SHA-256, probes `--version`, swaps
// symlinks atomically, executes the new binary with ChildArgs, and rolls back
// automatically on any failure.
func ApplySelfUpdate(ctx context.Context, req UpdateRequest, source BuildSource, onSettled func()) UpdateOutcome {
	layout := req.Layout
	running, ok := installedBinary(layout)
	if !ok {
		return UpdateOutcome{Kind: UpdateOutcomeIdle}
	}
	runningSHA, err := sha256File(running)
	if err != nil {
		return UpdateOutcome{Kind: UpdateOutcomeIdle}
	}
	expected := req.Expected.SHA256
	recorded, hasRec := LoadUpdateState(layout.State)
	if hasRec && recorded.TargetSHA256 != expected {
		hasRec = false
	}

	if runningSHA == expected {
		if hasRec && recorded.Status == UpdatePending {
			settleUpdate(layout, recorded, onSettled)
		}
		return UpdateOutcome{Kind: UpdateOutcomeIdle}
	}
	if hasRec {
		wait := recorded.Status == UpdateRolledBack ||
			(recorded.Status == UpdateRefused && recorded.At != nil && req.Now < *recorded.At+RetryRefusedBuildSecs)
		if wait {
			if prob, hasProb := recorded.Problem(); hasProb {
				return UpdateOutcome{Kind: UpdateOutcomeProblem, Problem: &prob}
			}
		}
	}

	if symErr := safefs.CheckNoSymlinksAlong(layout.VersionsDir()); symErr != nil {
		return updateFault(fmt.Sprintf("refusing symlinked versions dir %s: %v", layout.VersionsDir(), symErr))
	}
	if mkErr := os.MkdirAll(layout.VersionsDir(), 0o755); mkErr != nil { //nolint:gosec // standard lib dir
		return updateFault(fmt.Sprintf("couldn't prepare %s: %v", layout.Lib, mkErr))
	}
	lock, lockErr := safefs.OpenFileLock(filepath.Join(layout.Lib, ".lock"))
	if lockErr != nil {
		return updateFault(fmt.Sprintf("couldn't take %s lock: %v", layout.Lib, lockErr))
	}
	defer func() {
		if closeErr := lock.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	acquired, tryErr := lock.TryLockExclusive()
	if tryErr != nil {
		return updateFault(fmt.Sprintf("couldn't lock %s: %v", layout.Lib, tryErr))
	}
	if !acquired {
		return UpdateOutcome{Kind: UpdateOutcomeIdle}
	}

	return swapSelfUpdate(ctx, req, source, running, runningSHA, onSettled)
}

func swapSelfUpdate(ctx context.Context, req UpdateRequest, source BuildSource, running, runningSHA string, onSettled func()) UpdateOutcome {
	layout := req.Layout
	expected := req.Expected.SHA256
	makeRec := func(status UpdateStatus, detail string, at *uint64) UpdateState {
		return UpdateState{
			FromSHA256:   runningSHA,
			TargetSHA256: expected,
			Status:       status,
			Detail:       detail,
			At:           at,
		}
	}

	newBin, gotSHA, instErr := installVerifiedBuild(ctx, layout, source, req.Target, expected)
	if instErr != nil {
		if gotSHA != "" {
			now := req.Now
			rec := makeRec(UpdateRefused, fmt.Sprintf("it has SHA-256 %s…, not %s…", shortHex(gotSHA, 8), shortHex(expected, 8)), &now)
			return recordUpdateProblem(layout, rec)
		}
		return updateFault(fmt.Sprintf("couldn't get the mxtp build %s your passkey signed: %v; this machine stays at build %s", shortHex(expected, 8), instErr, shortHex(runningSHA, 8)))
	}

	if probeErr := probeBinary(ctx, newBin); probeErr != nil {
		if rmErr := os.RemoveAll(filepath.Join(layout.VersionsDir(), shortHex(expected, 16))); rmErr != nil {
			_ = rmErr
		}
		return recordUpdateProblem(layout, makeRec(UpdateRolledBack, fmt.Sprintf("it didn't start: %v", probeErr), nil))
	}

	oldBin, keepErr := keepRunningBuild(layout, running, runningSHA)
	if keepErr != nil {
		return updateFault(fmt.Sprintf("couldn't keep the installed mxtp build %s before replacing it: %v; nothing was changed", shortHex(runningSHA, 8), keepErr))
	}

	if ptErr := pointBuildLinks(layout, shortHex(runningSHA, 16), shortHex(expected, 16)); ptErr != nil {
		if rbErr := pointCurrentLink(layout, shortHex(runningSHA, 16)); rbErr != nil {
			_ = rbErr
		}
		return updateFault(fmt.Sprintf("couldn't swap in the mxtp build %s: %v; this machine stays at build %s", shortHex(expected, 8), ptErr, shortHex(runningSHA, 8)))
	}
	if saveErr := makeRec(UpdatePending, "", nil).Save(layout.State); saveErr != nil {
		if rbErr := pointCurrentLink(layout, shortHex(runningSHA, 16)); rbErr != nil {
			_ = rbErr
		}
		return updateFault(saveErr.Error())
	}

	cmd := exec.CommandContext(ctx, newBin, req.ChildArgs...) //nolint:gosec // SHA-256 verified binary
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if runErr := cmd.Run(); runErr != nil {
		detail := fmt.Sprintf("its first run failed: %v", runErr)
		if rbErr := pointCurrentLink(layout, shortHex(runningSHA, 16)); rbErr != nil {
			return updateFault(fmt.Sprintf("the mxtp build %s failed its first run (%s) and putting back build %s failed too (%v); run %s by hand to fix it",
				shortHex(expected, 8), detail, shortHex(runningSHA, 8), rbErr, oldBin))
		}
		if rmErr := os.RemoveAll(filepath.Join(layout.VersionsDir(), shortHex(expected, 16))); rmErr != nil {
			_ = rmErr
		}
		return recordUpdateProblem(layout, makeRec(UpdateRolledBack, detail, nil))
	}

	settleUpdate(layout, makeRec(UpdatePending, "", nil), onSettled)
	return UpdateOutcome{Kind: UpdateOutcomeUpdated}
}

func installVerifiedBuild(ctx context.Context, layout UpdateLayout, source BuildSource, target, expectedSHA string) (binPath, mismatchSHA string, err error) {
	if symErr := safefs.CheckNoSymlinksAlong(layout.VersionsDir()); symErr != nil {
		return "", "", symErr
	}
	pref := shortHex(expectedSHA, 16)
	binPath = layout.BinaryPath(pref)
	if buildComplete(layout, expectedSHA) {
		return binPath, "", nil
	}
	dir := filepath.Join(layout.VersionsDir(), pref)
	tmp := filepath.Join(layout.VersionsDir(), fmt.Sprintf("%s.tmp.%d", pref, os.Getpid()))
	if rmErr := os.Remove(tmp); rmErr != nil && !os.IsNotExist(rmErr) {
		_ = rmErr
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // temp staging file in user dir
	if err != nil {
		return "", "", err
	}
	h := sha256.New()
	mw := io.MultiWriter(f, h)
	dlErr := source.DownloadBuild(ctx, target, mw, MaxClientBuildBytes)
	syncErr := f.Sync()
	closeErr := f.Close()
	removeTmp := func() {
		if rmErr := os.Remove(tmp); rmErr != nil && !os.IsNotExist(rmErr) {
			_ = rmErr
		}
	}
	if dlErr != nil {
		removeTmp()
		return "", "", dlErr
	}
	if syncErr != nil {
		removeTmp()
		return "", "", syncErr
	}
	if closeErr != nil {
		removeTmp()
		return "", "", closeErr
	}
	gotSHA := hex.EncodeToString(h.Sum(nil))
	if gotSHA != expectedSHA {
		removeTmp()
		return "", gotSHA, errors.New("sha256 mismatch")
	}
	if placeErr := placeCheckedBuild(layout, tmp, dir, gotSHA); placeErr != nil {
		removeTmp()
		return "", "", placeErr
	}
	return binPath, "", nil
}

func placeCheckedBuild(layout UpdateLayout, tmpFile, dir, sha string) error {
	if err := os.Chmod(tmpFile, 0o755); err != nil { //nolint:gosec // verified executable
		return err
	}
	if _, lerr := os.Lstat(dir); lerr == nil {
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			return rmErr
		}
	}
	if err := os.MkdirAll(layout.VersionsDir(), 0o755); err != nil { //nolint:gosec // versions dir
		return err
	}
	if err := os.Mkdir(dir, 0o755); err != nil { //nolint:gosec // version dir
		return err
	}
	if err := os.Rename(tmpFile, filepath.Join(dir, "mxtp")); err != nil {
		return err
	}
	return safefs.WriteAtomicPath(filepath.Join(dir, installCompleteTag), []byte(sha+"\n"), 0o644)
}

func checkRegularNonSymlink(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

func buildComplete(layout UpdateLayout, sha string) bool {
	if err := safefs.CheckNoSymlinksAlong(layout.VersionsDir()); err != nil {
		return false
	}
	dir := filepath.Join(layout.VersionsDir(), shortHex(sha, 16))
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return false
	}
	if err := checkRegularNonSymlink(filepath.Join(dir, installCompleteTag)); err != nil {
		return false
	}
	bin := filepath.Join(dir, "mxtp")
	if err := checkRegularNonSymlink(bin); err != nil {
		return false
	}
	got, err := sha256File(bin)
	return err == nil && got == sha
}

func probeBinary(ctx context.Context, bin string) error {
	if err := safefs.CheckNoSymlinksAlong(bin); err != nil {
		return err
	}
	if err := checkRegularNonSymlink(bin); err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, bin, "--version") //nolint:gosec // SHA-256 verified binary
	out, err := cmd.Output()
	if err != nil {
		if errors.Is(probeCtx.Err(), context.DeadlineExceeded) {
			return errors.New("`mxtp --version` didn't answer within 5 seconds")
		}
		return fmt.Errorf("`mxtp --version` failed: %w", err)
	}
	if !strings.HasPrefix(string(out), "mxtp ") {
		return errors.New("`mxtp --version` didn't say it is mxtp")
	}
	return nil
}

func keepRunningBuild(layout UpdateLayout, running, sha string) (string, error) {
	pref := shortHex(sha, 16)
	bin := layout.BinaryPath(pref)
	if buildComplete(layout, sha) {
		return bin, nil
	}
	dir := filepath.Join(layout.VersionsDir(), pref)
	tmp := filepath.Join(layout.VersionsDir(), fmt.Sprintf("%s.tmp.%d", pref, os.Getpid()))
	if rmErr := os.Remove(tmp); rmErr != nil && !os.IsNotExist(rmErr) {
		_ = rmErr
	}
	srcData, err := safefs.ReadBoundedRegular(running, MaxClientBuildBytes)
	if err != nil {
		return "", err
	}
	if wErr := safefs.WriteAtomicPath(tmp, srcData, 0o600); wErr != nil {
		return "", wErr
	}
	got, shaErr := sha256File(tmp)
	if shaErr != nil || got != sha {
		if rmErr := os.Remove(tmp); rmErr != nil && !os.IsNotExist(rmErr) {
			_ = rmErr
		}
		return "", errors.New("the copy doesn't match the installed binary")
	}
	if pErr := placeCheckedBuild(layout, tmp, dir, sha); pErr != nil {
		if rmErr := os.Remove(tmp); rmErr != nil && !os.IsNotExist(rmErr) {
			_ = rmErr
		}
		return "", pErr
	}
	return bin, nil
}

func pointBuildLinks(layout UpdateLayout, oldPrefix, newPrefix string) error {
	if err := applySymlink(layout.PreviousLink(), filepath.Join("versions", oldPrefix, "mxtp")); err != nil {
		return err
	}
	if err := pointCurrentLink(layout, newPrefix); err != nil {
		return err
	}
	curTarget, err := os.Readlink(layout.BinLink)
	if err != nil || curTarget != layout.CurrentLink() {
		if err := applySymlink(layout.BinLink, layout.CurrentLink()); err != nil {
			return err
		}
	}
	return nil
}

func pointCurrentLink(layout UpdateLayout, prefix string) error {
	return applySymlink(layout.CurrentLink(), filepath.Join("versions", prefix, "mxtp"))
}

func installedBinary(layout UpdateLayout) (string, bool) {
	info, err := os.Lstat(layout.BinLink)
	if err != nil {
		return "", false
	}
	if info.Mode().IsRegular() {
		resolved, rErr := filepath.EvalSymlinks(layout.BinLink)
		if rErr != nil {
			return "", false
		}
		return resolved, true
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return "", false
	}
	target, err := filepath.EvalSymlinks(layout.BinLink)
	if err != nil {
		return "", false
	}
	versions, err := filepath.EvalSymlinks(layout.VersionsDir())
	if err != nil {
		return "", false
	}
	tInfo, err := os.Stat(target)
	if err != nil || !tInfo.Mode().IsRegular() {
		return "", false
	}
	if !hasPathPrefix(target, versions) {
		return "", false
	}
	return target, true
}

func settleUpdate(layout UpdateLayout, rec UpdateState, onSettled func()) {
	rec.Status = UpdateOK
	rec.Detail = ""
	if err := rec.Save(layout.State); err == nil {
		pruneOldBuilds(layout)
	}
	refreshHerdrOverlayIfLiveHome(layout)
	if onSettled != nil {
		onSettled()
	}
}

func pruneOldBuilds(layout UpdateLayout) {
	keep := make(map[string]struct{})
	for _, link := range []string{layout.CurrentLink(), layout.PreviousLink()} {
		if target, err := os.Readlink(link); err == nil {
			pref := filepath.Base(filepath.Dir(target))
			if pref != "" && pref != "." {
				keep[pref] = struct{}{}
			}
		}
	}
	if len(keep) == 0 {
		return
	}
	entries, err := os.ReadDir(layout.VersionsDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		if _, ok := keep[e.Name()]; ok {
			continue
		}
		full := filepath.Join(layout.VersionsDir(), e.Name())
		if rmErr := os.RemoveAll(full); rmErr != nil {
			_ = rmErr
		}
	}
}

func refreshHerdrOverlayIfLiveHome(layout UpdateLayout) {
	home := os.Getenv("HOME")
	if home == "" || NewUpdateLayout(home).Lib != layout.Lib {
		return
	}
	if _, err := overlay.RefreshHerdrOverlayIfInstalled(overlay.NewPaths(home)); err != nil {
		_ = err
	}
}

func restartOverlayIfLiveHome(ctx context.Context, layout UpdateLayout) {
	if _, skip := os.LookupEnv("MIXTAPE_SKIP_SERVICE_RESTART"); skip {
		return
	}
	home := os.Getenv("HOME")
	if home == "" || NewUpdateLayout(home).Lib != layout.Lib {
		return
	}
	_ = overlay.RestartOverlayServiceIfActive(ctx, home)
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // verified local binary path
	if err != nil {
		return "", err
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func shortHex(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func updateFault(text string) UpdateOutcome {
	p := catalog.ReportedProblem{Kind: catalog.ProblemOther{}, Text: text}
	return UpdateOutcome{Kind: UpdateOutcomeProblem, Problem: &p}
}

func recordUpdateProblem(layout UpdateLayout, rec UpdateState) UpdateOutcome {
	prob, ok := rec.Problem()
	if !ok {
		return updateFault(rec.Detail)
	}
	if err := rec.Save(layout.State); err != nil {
		prob.Text = fmt.Sprintf("%s (%v)", prob.Text, err)
	}
	return UpdateOutcome{Kind: UpdateOutcomeProblem, Problem: &prob}
}
