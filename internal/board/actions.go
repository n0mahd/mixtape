//go:build unix

package board

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"

	coreboard "github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Local t3 CLI action runner defaults and bounds.
const (
	// DefaultActionTimeout is the default wall-clock timeout for a local native t3 CLI action.
	DefaultActionTimeout = 15 * time.Second
	// DesktopShimActionTimeout is the default wall-clock timeout when running a T3 Code Desktop
	// bundled shim (<t3Dir>/bin/t3) that may invoke AppImage mount/extract on a cold start.
	DesktopShimActionTimeout = 45 * time.Second
	maxActionStdoutBytes     = 64 * 1024
	maxActionStderrBytes     = 32 * 1024
	maxT3MetadataBytes       = 64 * 1024
	maxRuntimeVersionEntries = 256
)

var (
	defaultSystemT3Bins = []string{
		"/opt/homebrew/bin/t3",
		"/usr/local/bin/t3",
		"/usr/bin/t3",
	}
	defaultPlatformAppBundlesFn = func(home string) []string {
		return platformAppBundleCandidates(runtime.GOOS, home)
	}
)

// ActionRunnerConfig configures the strictly allowlisted local t3 CLI action runner.
type ActionRunnerConfig struct {
	// Home is the user's home directory (used to locate T3 Code runtimes and user bin dirs).
	Home string
	// T3Bin optionally overrides the t3 CLI binary path.
	T3Bin string
	// BaseDir optionally passes --base-dir=<dir> to t3 and is searched first for T3 Code runtimes.
	BaseDir string
	// MachineName optionally names this machine in error messages when the t3 CLI is missing.
	MachineName string
	// Timeout is the wall-clock timeout before killing the t3 child process.
	// When zero, native binaries default to DefaultActionTimeout (15s) and Desktop shims
	// (<t3Dir>/bin/t3) default to DesktopShimActionTimeout (45s).
	Timeout time.Duration
}

// DefaultActionRunnerConfig returns default runner configuration for home.
func DefaultActionRunnerConfig(home string) ActionRunnerConfig {
	return ActionRunnerConfig{
		Home: home,
	}
}

// ActionErrorKind categorizes local t3 CLI action execution failures.
type ActionErrorKind uint8

const (
	// ActionErrValidation means the Action failed strict coreboard.Action.Validate checks.
	ActionErrValidation ActionErrorKind = iota + 1
	// ActionErrUnavailable means the t3 CLI binary is missing or not executable.
	ActionErrUnavailable
	// ActionErrExecution means spawning or communicating with t3 failed.
	ActionErrExecution
)

// ActionError reports why a BoardAction could not be executed.
type ActionError struct {
	Kind    ActionErrorKind
	Message string
	Err     error
}

func (e *ActionError) Error() string {
	return e.Message
}

func (e *ActionError) Unwrap() error {
	return e.Err
}

// FindT3Binary locates the t3 CLI binary using default T3 Code locations under home,
// system PATH, and platform application bundles, preferring native standalone binaries
// over Desktop AppImage/launcher shims.
func FindT3Binary(home string) string {
	return FindT3BinaryIn(home, "")
}

// FindT3BinaryIn locates the t3 CLI binary, checking custom baseDir (e.g. T3CODE_HOME)
// before ~/.t3, and preferring native standalone runtime binaries over Desktop shims.
func FindT3BinaryIn(home, baseDir string) string {
	return findT3BinaryWith(home, baseDir, defaultSystemT3Bins, defaultPlatformAppBundlesFn(home))
}

func findT3BinaryWith(home, baseDir string, systemBins, appBundles []string) string {
	t3Dirs := candidateT3Dirs(home, baseDir)

	// Tiers 2-5: Native managed runtimes and T3-recorded launchers under <t3Dir>.
	for _, t3Dir := range t3Dirs {
		if p := findServerRuntimeBinary(t3Dir); p != "" {
			return p
		}
		if p := findActiveRuntimeBinary(t3Dir); p != "" {
			return p
		}
		if p := findNewestRuntimeBinary(t3Dir); p != "" {
			return p
		}
		if p := findLaunchersBinary(t3Dir, home, baseDir); p != "" {
			return p
		}
	}

	// Tier 6: ~/.local/bin/t3 (created by `t3 install`).
	if isCleanHomeDir(home) {
		localBin := filepath.Join(home, ".local", "bin", "t3")
		if isExecutableFile(localBin) {
			return localBin
		}
	}

	// Tier 7: Non-shim PATH match + common system/user bin directories (stripped systemd/launchd PATH).
	if p := lookPathNonShim(home, baseDir); p != "" {
		return p
	}
	for _, cand := range systemBins {
		if isExecutableFile(cand) {
			return cand
		}
	}
	if isCleanHomeDir(home) {
		userBins := []string{
			filepath.Join(home, ".bun", "bin", "t3"),
			filepath.Join(home, ".npm-global", "bin", "t3"),
			filepath.Join(home, ".local", "share", "mise", "shims", "t3"),
			filepath.Join(home, ".volta", "bin", "t3"),
		}
		for _, cand := range userBins {
			if isExecutableFile(cand) {
				return cand
			}
		}
	}

	// Tier 8: T3 Code Desktop bundled shim (<t3Dir>/bin/t3), checked after native binaries.
	for _, t3Dir := range t3Dirs {
		shim := filepath.Join(t3Dir, "bin", "t3")
		if isExecutableFile(shim) {
			return shim
		}
	}

	// Tier 9: Platform app-bundle standalone CLI fallback (no app.asar internals).
	for _, cand := range appBundles {
		if isExecutableFile(cand) {
			return cand
		}
	}

	return ""
}

func isCleanHomeDir(home string) bool {
	return home != "" && !strings.ContainsRune(home, 0)
}

func candidateT3Dirs(home, baseDir string) []string {
	dirs := make([]string, 0, 2)
	if baseDir != "" && !strings.ContainsRune(baseDir, 0) && filepath.IsAbs(baseDir) {
		dirs = append(dirs, filepath.Clean(baseDir))
	}
	if isCleanHomeDir(home) {
		defaultDir := filepath.Clean(filepath.Join(home, ".t3"))
		if !slices.Contains(dirs, defaultDir) {
			dirs = append(dirs, defaultDir)
		}
	}
	return dirs
}

func isValidRuntimeVersion(v string) bool {
	if v == "" || len(v) > 128 {
		return false
	}
	if v[0] == '.' || strings.Contains(v, "..") {
		return false
	}
	for i := range len(v) {
		b := v[i]
		ok := (b >= 'a' && b <= 'z') ||
			(b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') ||
			b == '.' || b == '_' || b == '+' || b == '-'
		if !ok {
			return false
		}
	}
	return true
}

func runtimeVersionBinary(t3Dir, version string) string {
	if !isValidRuntimeVersion(version) {
		return ""
	}
	versionsDir := filepath.Clean(filepath.Join(t3Dir, "runtime", "versions"))
	versionDir := filepath.Clean(filepath.Join(versionsDir, version))
	binPath := filepath.Clean(filepath.Join(versionDir, "t3"))

	rel, err := filepath.Rel(versionsDir, binPath)
	if err != nil || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) ||
		filepath.Dir(rel) != version || filepath.Base(rel) != "t3" {
		return ""
	}
	if err := safefs.CheckNoSymlinksAlong(versionDir); err != nil {
		return ""
	}
	if !isExecutableFile(binPath) {
		return ""
	}
	return binPath
}

func findServerRuntimeBinary(t3Dir string) string {
	path := filepath.Join(t3Dir, "userdata", "server-runtime.json")
	data, err := safefs.ReadBoundedRegular(path, maxT3MetadataBytes)
	if err != nil {
		return ""
	}
	var meta struct {
		ServerVersion string `json:"serverVersion"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return ""
	}
	return runtimeVersionBinary(t3Dir, meta.ServerVersion)
}

func findActiveRuntimeBinary(t3Dir string) string {
	path := filepath.Join(t3Dir, "runtime", "service-state.json")
	data, err := safefs.ReadBoundedRegular(path, maxT3MetadataBytes)
	if err != nil {
		return ""
	}
	var meta struct {
		ActiveVersion string `json:"activeVersion"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return ""
	}
	return runtimeVersionBinary(t3Dir, meta.ActiveVersion)
}

func findNewestRuntimeBinary(t3Dir string) string {
	versionsDir := filepath.Clean(filepath.Join(t3Dir, "runtime", "versions"))
	if err := safefs.CheckNoSymlinksAlong(versionsDir); err != nil {
		return ""
	}
	root, _, err := openNonSymlinkDir(versionsDir)
	if err != nil {
		return ""
	}
	defer closeQuiet(root)

	dirFile, err := root.Open(".")
	if err != nil {
		return ""
	}
	defer closeQuiet(dirFile)

	entries, readErr := dirFile.ReadDir(maxRuntimeVersionEntries)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return ""
	}

	type candidate struct {
		version  string
		binPath  string
		complete bool
		modTime  time.Time
	}
	candidates := make([]candidate, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !isValidRuntimeVersion(name) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		binPath := runtimeVersionBinary(t3Dir, name)
		if binPath == "" {
			continue
		}
		info, statErr := os.Stat(binPath)
		if statErr != nil || info.IsDir() || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			continue
		}
		complete := false
		if cInfo, cErr := root.Lstat(filepath.Join(name, ".install-complete")); cErr == nil &&
			cInfo.Mode()&os.ModeSymlink == 0 && cInfo.Mode().IsRegular() {
			complete = true
		}
		candidates = append(candidates, candidate{
			version:  name,
			binPath:  binPath,
			complete: complete,
			modTime:  info.ModTime(),
		})
	}
	if len(candidates) == 0 {
		return ""
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		if a.complete != b.complete {
			if a.complete {
				return -1
			}
			return 1
		}
		if !a.modTime.Equal(b.modTime) {
			if a.modTime.After(b.modTime) {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.version, a.version)
	})
	return candidates[0].binPath
}

func isSafeLauncherPath(line string) bool {
	if line == "" || !filepath.IsAbs(line) {
		return false
	}
	if strings.ContainsFunc(line, unicode.IsControl) {
		return false
	}
	for seg := range strings.SplitSeq(line, "/") {
		if seg == ".." {
			return false
		}
	}
	return filepath.Clean(line) == line
}

func findLaunchersBinary(t3Dir, home, baseDir string) string {
	path := filepath.Join(t3Dir, "runtime", "launchers")
	data, err := safefs.ReadBoundedRegular(path, maxT3MetadataBytes)
	if err != nil {
		return ""
	}
	for rawLine := range strings.SplitSeq(string(data), "\n") {
		line := strings.Trim(rawLine, " \t\r")
		if !isSafeLauncherPath(line) {
			continue
		}
		if isDesktopShimPathFor(line, home, baseDir) {
			continue
		}
		if isExecutableFile(line) {
			return line
		}
	}
	return ""
}

func lookPathNonShim(home, baseDir string) string {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		cand := filepath.Join(dir, "t3")
		if isDesktopShimPathFor(cand, home, baseDir) {
			continue
		}
		if isExecutableFile(cand) {
			return cand
		}
	}
	return ""
}

func platformAppBundleCandidates(goos, home string) []string {
	switch goos {
	case "darwin":
		cands := []string{
			"/Applications/T3 Code.app/Contents/Resources/bin/t3",
			"/Applications/T3 Code (Nightly).app/Contents/Resources/bin/t3",
		}
		if isCleanHomeDir(home) {
			cands = append(cands,
				filepath.Join(home, "Applications", "T3 Code.app", "Contents", "Resources", "bin", "t3"),
				filepath.Join(home, "Applications", "T3 Code (Nightly).app", "Contents", "Resources", "bin", "t3"),
			)
		}
		return cands
	case "linux":
		return []string{
			"/opt/T3 Code/resources/bin/t3",
			"/opt/T3 Code (Nightly)/resources/bin/t3",
		}
	default:
		return nil
	}
}

func isDesktopShimPath(binPath string) bool {
	if binPath == "" {
		return false
	}
	cleaned := filepath.Clean(binPath)
	if filepath.Base(cleaned) != "t3" {
		return false
	}
	binDir := filepath.Dir(cleaned)
	if filepath.Base(binDir) != "bin" {
		return false
	}
	return filepath.Base(filepath.Dir(binDir)) == ".t3"
}

func isDesktopShimPathFor(binPath, home, baseDir string) bool {
	if isDesktopShimPath(binPath) {
		return true
	}
	if binPath == "" {
		return false
	}
	cleaned := filepath.Clean(binPath)
	for _, t3Dir := range candidateT3Dirs(home, baseDir) {
		if cleaned == filepath.Clean(filepath.Join(t3Dir, "bin", "t3")) {
			return true
		}
	}
	return false
}

func effectiveActionTimeout(cfg ActionRunnerConfig, resolvedBin string) time.Duration {
	if cfg.Timeout > 0 {
		return cfg.Timeout
	}
	if isDesktopShimPathFor(resolvedBin, cfg.Home, cfg.BaseDir) {
		return DesktopShimActionTimeout
	}
	return DefaultActionTimeout
}

func augmentSubprocessEnv(baseEnv []string, home string) []string {
	out := make([]string, len(baseEnv), len(baseEnv)+1)
	copy(out, baseEnv)

	extraDirs := make([]string, 0, 6)
	if isCleanHomeDir(home) {
		extraDirs = append(extraDirs,
			filepath.Clean(filepath.Join(home, ".local", "bin")),
			filepath.Clean(filepath.Join(home, ".t3", "bin")),
		)
	}
	extraDirs = append(extraDirs,
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/usr/bin",
		"/bin",
	)

	pathIdx := -1
	pathVal := ""
	for i, entry := range out {
		if v, ok := strings.CutPrefix(entry, "PATH="); ok {
			pathIdx = i
			pathVal = v
		}
	}

	existing := filepath.SplitList(pathVal)
	parts := make([]string, 0, len(existing)+len(extraDirs))
	seen := make(map[string]bool, len(existing)+len(extraDirs))
	for _, p := range existing {
		if p == "" {
			continue
		}
		parts = append(parts, p)
		seen[filepath.Clean(p)] = true
	}
	for _, d := range extraDirs {
		clean := filepath.Clean(d)
		if seen[clean] {
			continue
		}
		parts = append(parts, clean)
		seen[clean] = true
	}

	newPath := strings.Join(parts, string(os.PathListSeparator))
	if pathIdx >= 0 {
		out[pathIdx] = "PATH=" + newPath
	} else {
		out = append(out, "PATH="+newPath)
	}
	return out
}

// BuildT3CommandSpec constructs the exact allowlisted argv and optional stdin payload for
// a validated coreboard.Action. Caller MUST validate action first via action.Validate().
func BuildT3CommandSpec(action coreboard.Action, baseDir string) (args []string, stdinPayload string, hasStdin bool) {
	args = make([]string, 0, 12)
	appendBaseDir := func() {
		if baseDir != "" {
			args = append(args, "--base-dir="+baseDir)
		}
	}
	appendReason := func(reason *string) {
		if reason == nil {
			return
		}
		if strings.HasPrefix(*reason, "-") {
			args = append(args, "--reason="+*reason)
		} else {
			args = append(args, "--reason", *reason)
		}
	}

	switch v := action.Value.(type) {
	case coreboard.ActionReplyThread:
		args = append(args, "thread", "send")
		appendBaseDir()
		args = append(args, "--json", v.ThreadID, "-")
		return args, v.Message, true
	case coreboard.ActionSignalWorkflow:
		args = append(args, "workflow", "signal")
		appendBaseDir()
		args = append(args, "--run", v.RunID, "--wait", v.WaitName)
		if v.IdempotencyKey != nil {
			args = append(args, "--id", *v.IdempotencyKey)
		}
		// Terminate option parsing so negative JSON numbers (e.g. "-1") are never parsed as flags.
		args = append(args, "--", v.ValueJSON)
		return args, "", false
	case coreboard.ActionWithdrawWorkflow:
		args = append(args, "workflow", "withdraw")
		appendBaseDir()
		args = append(args, "--run", v.RunID, "--wait", v.WaitName)
		appendReason(v.Reason)
		args = append(args, "--json")
		return args, "", false
	case coreboard.ActionResumeWorkflow:
		args = append(args, "workflow", "resume")
		appendBaseDir()
		args = append(args, v.RunID, "--json")
		return args, "", false
	case coreboard.ActionCancelWorkflow:
		args = append(args, "workflow", "cancel")
		appendBaseDir()
		args = append(args, v.RunID)
		appendReason(v.Reason)
		args = append(args, "--json")
		return args, "", false
	}
	return args, "", false
}

func resolveT3Binary(cfg ActionRunnerConfig) (string, error) {
	if cfg.T3Bin != "" {
		if !isExecutableFile(cfg.T3Bin) {
			return "", &ActionError{
				Kind:    ActionErrUnavailable,
				Message: "Configured t3 CLI binary is not executable.",
			}
		}
		return cfg.T3Bin, nil
	}
	bin := FindT3BinaryIn(cfg.Home, cfg.BaseDir)
	if bin == "" {
		machine := strings.TrimSpace(cfg.MachineName)
		msg := "Couldn't find T3 Code's CLI on this machine. Open T3 Code once (or install the t3 CLI) and try again."
		if machine != "" {
			msg = "Couldn't find T3 Code's CLI on " + machine + ". Open T3 Code once on " + machine + " (or install the t3 CLI) and try again."
		}
		return "", &ActionError{
			Kind:    ActionErrUnavailable,
			Message: msg,
		}
	}
	return bin, nil
}

// ExecuteBoardAction validates and executes a single allowlisted coreboard.Action via the
// local t3 CLI with zero shell, stdin piping for reply messages, explicit timeout, bounded
// output capture, and secret redaction on the returned ActionResult.
func ExecuteBoardAction(ctx context.Context, cfg ActionRunnerConfig, actionID string, action coreboard.Action) (coreboard.ActionResult, error) {
	if err := action.Validate(); err != nil {
		return coreboard.ActionResult{}, &ActionError{
			Kind:    ActionErrValidation,
			Message: err.Error(),
			Err:     err,
		}
	}
	t3Bin, err := resolveT3Binary(cfg)
	if err != nil {
		return coreboard.ActionResult{}, err
	}
	timeout := effectiveActionTimeout(cfg, t3Bin)

	args, stdinPayload, hasStdin := BuildT3CommandSpec(action, cfg.BaseDir)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	//nolint:gosec // G204: t3Bin is verified executable and args are constructed solely by BuildT3CommandSpec from validated IDs.
	cmd := exec.CommandContext(runCtx, t3Bin, args...)
	cmd.Env = augmentSubprocessEnv(os.Environ(), cfg.Home)
	cmd.WaitDelay = 200 * time.Millisecond
	if hasStdin {
		cmd.Stdin = strings.NewReader(stdinPayload)
	}
	stdout := &boundedBuffer{maxBytes: maxActionStdoutBytes}
	stderr := &boundedBuffer{maxBytes: maxActionStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := cmd.Run()
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		res := coreboard.ActionResult{
			ID:         actionID,
			OK:         false,
			Message:    fmt.Sprintf("t3 CLI timed out after %s.", formatTimeout(timeout)),
			FinishedAt: nowUnixSecs(),
		}
		res.Sanitize()
		return res, nil
	}

	if runErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return coreboard.ActionResult{}, &ActionError{
				Kind:    ActionErrExecution,
				Message: fmt.Sprintf("failed to start t3 CLI: %v", runErr),
				Err:     runErr,
			}
		}
		res := coreboard.ActionResult{
			ID:         actionID,
			OK:         false,
			Message:    summarizeFailure(exitErr.ExitCode(), stderr.buf.Bytes(), stdout.buf.Bytes()),
			FinishedAt: nowUnixSecs(),
		}
		res.Sanitize()
		return res, nil
	}

	res := coreboard.ActionResult{
		ID:         actionID,
		OK:         true,
		Message:    summarizeSuccess(stdout.buf.Bytes()),
		FinishedAt: nowUnixSecs(),
	}
	res.Sanitize()
	return res, nil
}

func summarizeSuccess(stdout []byte) string {
	trimmed := strings.TrimSpace(string(stdout))
	if trimmed == "" {
		return "Action completed."
	}
	var obj map[string]any
	if json.Unmarshal([]byte(trimmed), &obj) == nil {
		if p := firstNonEmptyMapKey(obj, "message", "status"); p != nil {
			return *p
		}
	}
	return trimmed
}

func summarizeFailure(exitCode int, stderr, stdout []byte) string {
	if errTrimmed := strings.TrimSpace(string(stderr)); errTrimmed != "" {
		if msg, ok := extractJSONError(errTrimmed); ok {
			return msg
		}
		return errTrimmed
	}
	if outTrimmed := strings.TrimSpace(string(stdout)); outTrimmed != "" {
		if msg, ok := extractJSONError(outTrimmed); ok {
			return msg
		}
		return outTrimmed
	}
	if exitCode >= 0 {
		return fmt.Sprintf("t3 CLI exited with status %d.", exitCode)
	}
	return "t3 CLI terminated by signal."
}

func extractJSONError(raw string) (string, bool) {
	var obj map[string]any
	if json.Unmarshal([]byte(raw), &obj) != nil {
		return "", false
	}
	if e, ok := obj["error"]; ok {
		switch v := e.(type) {
		case string:
			if t := strings.TrimSpace(v); t != "" {
				return t, true
			}
		case map[string]any:
			if p := firstNonEmptyMapKey(v, "message"); p != nil {
				return *p, true
			}
		}
	}
	if p := firstNonEmptyMapKey(obj, "message"); p != nil {
		return *p, true
	}
	return "", false
}

func formatTimeout(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d%time.Second == 0 {
		return fmt.Sprintf("%ds", int64(d/time.Second))
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

func nowUnixSecs() uint64 {
	s := time.Now().Unix()
	if s < 0 {
		return 0
	}
	return uint64(s)
}
