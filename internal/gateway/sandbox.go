//go:build unix

package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// SystemDirs are read-only host system directories exposed inside every sandbox when present.
var SystemDirs = []string{
	"/usr", "/etc", "/bin", "/sbin", "/lib", "/lib64", "/lib32", "/opt",
}

// BaseBwrapFlags are the namespaces and security limits applied to every sandbox.
// `--share-net` is added only when the server enables network access.
var BaseBwrapFlags = []string{
	"--unshare-all",
	"--unshare-user",
	"--disable-userns",
	"--die-with-parent",
	"--new-session",
	"--cap-drop",
	"ALL",
}

// BwrapSearchPaths are the system locations probed for bubblewrap (never PATH).
var BwrapSearchPaths = []string{
	"/usr/bin/bwrap",
	"/bin/bwrap",
}

// CredentialPaths are home-relative paths holding credentials that are never
// mounted into a hub-run server sandbox regardless of arguments or symlinks.
var CredentialPaths = []string{
	".ssh",
	".gnupg",
	".pki",
	".aws",
	".azure",
	".kube",
	".docker",
	".netrc",
	".npmrc",
	".pypirc",
	".git-credentials",
	".password-store",
	".config/sops",
	".config/age",
	".config/stripe",
	".config/git",
	".config/1Password",
	".local/share/fish",
	".local/share/atuin",
	".mozilla",
	".cargo/credentials",
	".cargo/credentials.toml",
	".config/gh",
	".config/gcloud",
	".config/op",
	".config/rclone",
	".config/github-copilot",
	".config/chromium",
	".config/google-chrome",
	".config/BraveSoftware",
	".config/mixtape",
	".config/opencode",
	".cloudflared",
	".local/share/keyrings",
	".local/share/opencode",
	".local/share/amp",
	".local/state/mixtape-client",
	".claude",
	".claude.json",
	".codex",
	".gemini",
	".pi",
	".t3",
	".grok",
	".muse",
}

// RuntimePaths are system socket, device, and kernel state locations never shown via arguments.
var RuntimePaths = []string{
	"/run",
	"/var/run",
	"/dev",
	"/proc",
	"/sys",
	"/tmp/.X11-unix",
}

// IsolationKind describes the hub's detected sandbox capability.
type IsolationKind int

const (
	// IsolationMissing means bubblewrap was not found at any trusted path.
	IsolationMissing IsolationKind = iota
	// IsolationBwrap means bubblewrap passed ownership and trial-sandbox checks.
	IsolationBwrap
	// IsolationBroken means bubblewrap exists but failed ownership or trial-sandbox checks.
	IsolationBroken
)

// Isolation is the startup-probed sandbox status for hub-run MCP servers.
type Isolation struct {
	Kind   IsolationKind
	Path   string
	Reason string
}

// Walls specifies how hub-run servers are isolated and which host paths they must never see.
type Walls struct {
	Isolation Isolation
	// Hidden lists additional absolute directories/files never shown to any hub-run server.
	Hidden []string
}

// DetectIsolationFromEnv probes MIXTAPE_HUB_BWRAP if set, or the trusted system bwrap paths.
func DetectIsolationFromEnv() Isolation {
	return DetectIsolation(os.Getenv("MIXTAPE_HUB_BWRAP"))
}

// DetectIsolation probes chosen (if non-empty) or /usr/bin/bwrap and /bin/bwrap
// and verifies ownership and trial sandbox creation.
func DetectIsolation(chosen string) Isolation {
	if chosen != "" {
		return CheckIsolation(chosen)
	}
	for _, p := range BwrapSearchPaths {
		if _, err := os.Stat(p); err == nil {
			return CheckIsolation(p)
		}
	}
	return Isolation{Kind: IsolationMissing}
}

// rootsAlone verifies that p, every symlink/directory ancestor along p, and
// every component of its canonicalized realPath up to / are owned by root
// (uid 0) and not group- or world-writable (mode & 0o022 == 0). It returns the
// canonical realPath to eliminate symlink swap TOCTOU.
func rootsAlone(p string) (string, bool) {
	absInput, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	if !ancestorsRootOwned(filepath.Clean(absInput), true) {
		return "", false
	}
	realPath, err := filepath.EvalSymlinks(absInput)
	if err != nil {
		return "", false
	}
	absReal, err := filepath.Abs(realPath)
	if err != nil {
		return "", false
	}
	absReal = filepath.Clean(absReal)
	// #nosec G703 -- absReal is canonicalized and checked for root ownership below.
	fi, statErr := os.Lstat(absReal)
	if statErr != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	if !ancestorsRootOwned(absReal, false) {
		return "", false
	}
	return absReal, true
}

func ancestorsRootOwned(cleanAbs string, allowSymlink bool) bool {
	cur := cleanAbs
	for {
		// #nosec G703 -- cur walks ancestors of bwrap path to verify root-only ownership.
		fi, statErr := os.Lstat(cur)
		if statErr != nil {
			return false
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return false
		}
		if st.Uid != 0 {
			return false
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			if !allowSymlink {
				return false
			}
		} else if (st.Mode & 0o022) != 0 {
			return false
		}
		if cur == "/" {
			return true
		}
		next := filepath.Dir(cur)
		if next == cur {
			return true
		}
		cur = next
	}
}

// CheckIsolation verifies that bwrapPath is a regular file owned exclusively by
// root on every ancestor (both input and canonicalized) and can launch a trial
// sandbox with all required namespaces. The canonical realPath is executed and
// stored in Isolation.Path.
func CheckIsolation(bwrapPath string) Isolation {
	// #nosec G703 -- bwrapPath is probed from trusted system paths or explicit MIXTAPE_HUB_BWRAP config and verified root-owned below.
	fi, err := os.Stat(bwrapPath)
	if err != nil || !fi.Mode().IsRegular() {
		return Isolation{Kind: IsolationMissing}
	}
	realPath, ok := rootsAlone(bwrapPath)
	if !ok {
		return Isolation{
			Kind:   IsolationBroken,
			Reason: fmt.Sprintf("%s isn't root's alone (it, or a folder above it, can be changed by another user)", bwrapPath),
		}
	}
	args := make([]string, 0, len(BaseBwrapFlags)+24)
	args = append(args, BaseBwrapFlags...)
	systemArgs(&args)
	args = append(args,
		"--share-net",
		"--proc", "/proc",
		"--dev", "/dev",
		"--tmpfs", "/tmp",
		"--",
		"true",
	)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// #nosec G204,G702 -- realPath is canonicalized and verified root-owned on every ancestor above.
	cmd := exec.CommandContext(ctx, realPath, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr == nil {
		return Isolation{Kind: IsolationBwrap, Path: realPath}
	}
	if strings.TrimSpace(stderr.String()) != "" {
		return Isolation{
			Kind:   IsolationBroken,
			Reason: takeRunes(strings.TrimSpace(stderr.String()), 300),
		}
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) && exitErr != nil {
		return Isolation{
			Kind:   IsolationBroken,
			Reason: fmt.Sprintf("bwrap failed (%s)", exitErr.String()),
		}
	}
	return Isolation{
		Kind:   IsolationBroken,
		Reason: fmt.Sprintf("can't run %s: %v", realPath, runErr),
	}
}

// Describe returns a human-readable startup log line describing the sandbox status.
func (iso Isolation) Describe() string {
	switch iso.Kind {
	case IsolationBwrap:
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// #nosec G204 -- iso.Path was verified by CheckIsolation.
		out, err := exec.CommandContext(ctx, iso.Path, "--version").Output()
		ver := strings.TrimSpace(string(out))
		if err != nil || ver == "" {
			ver = "bubblewrap"
		}
		return fmt.Sprintf("hub-run MCP servers are walled off with %s (%s)", ver, iso.Path)
	case IsolationMissing:
		return "hub-run MCP servers won't start: bubblewrap (bwrap) isn't installed where the hub looks"
	case IsolationBroken:
		return fmt.Sprintf("hub-run MCP servers won't start: bubblewrap can't build a sandbox here: %s", iso.Reason)
	}
	return "hub-run MCP servers won't start: bubblewrap isn't available"
}

// Refusal returns the user-facing reason hub-run servers cannot start, or ("", false) when available.
func (iso Isolation) Refusal() (string, bool) {
	switch iso.Kind {
	case IsolationBwrap:
		return "", false
	case IsolationMissing:
		return "Not started: this hub can't isolate servers (install bubblewrap)", true
	case IsolationBroken:
		return "Not started: this hub can't isolate servers (bubblewrap fails here)", true
	}
	return "Not started: this hub can't isolate servers (install bubblewrap)", true
}

// FindExecutable locates the first executable regular file named name in any
// absolute directory of pathEnv, skipping relative PATH entries.
func FindExecutable(name, pathEnv string) (string, bool) {
	for _, dir := range filepath.SplitList(pathEnv) {
		if !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		fi, err := os.Stat(candidate)
		if err == nil && fi.Mode().IsRegular() && (fi.Mode().Perm()&0o111) != 0 {
			return candidate, true
		}
	}
	return "", false
}

func inSystem(p string) bool {
	for _, s := range SystemDirs {
		if pathHasPrefix(p, s) {
			return true
		}
	}
	return false
}

func pathHasPrefix(p, prefix string) bool {
	cp := filepath.Clean(p)
	cpre := filepath.Clean(prefix)
	if cpre == "/" {
		return strings.HasPrefix(cp, "/")
	}
	return cp == cpre || strings.HasPrefix(cp, cpre+"/")
}

func stripPathPrefix(p, prefix string) (string, bool) {
	cp := filepath.Clean(p)
	cpre := filepath.Clean(prefix)
	if !pathHasPrefix(cp, cpre) {
		return "", false
	}
	if cp == cpre {
		return "", true
	}
	if cpre == "/" {
		return strings.TrimPrefix(cp, "/"), true
	}
	return strings.TrimPrefix(cp, cpre+"/"), true
}

func componentCount(rel string) int {
	if rel == "" || rel == "." {
		return 0
	}
	return len(strings.Split(filepath.Clean(rel), "/"))
}

func depthFromRoot(abs string) int {
	c := filepath.Clean(abs)
	if c == "/" {
		return 0
	}
	return componentCount(strings.TrimPrefix(c, "/"))
}

func bothPaths(p string) []string {
	c := filepath.Clean(p)
	out := []string{c}
	if realPath, err := filepath.EvalSymlinks(c); err == nil {
		rc := filepath.Clean(realPath)
		if rc != c {
			out = append(out, rc)
		}
	}
	return out
}

// sandboxRead is one read-only mount: From (links resolved) mounted at At.
type sandboxRead struct {
	From string
	At   string
}

// sandboxRules evaluates which host paths a hub-run server may read.
type sandboxRules struct {
	homes  []string
	walled []string
}

func newSandboxRules(home string, hidden []string) *sandboxRules {
	homes := bothPaths(home)
	aboveHome := func(h string) bool {
		for _, hm := range homes {
			if pathHasPrefix(hm, h) {
				return true
			}
		}
		return false
	}
	var walled []string
	for _, h := range hidden {
		if !filepath.IsAbs(h) {
			continue
		}
		for _, b := range bothPaths(h) {
			if !aboveHome(b) {
				walled = append(walled, b)
			}
		}
	}
	for _, hm := range homes {
		for _, c := range CredentialPaths {
			walled = append(walled, bothPaths(filepath.Join(hm, c))...)
		}
	}
	for _, r := range RuntimePaths {
		walled = append(walled, bothPaths(r)...)
	}
	slices.Sort(walled)
	walled = slices.Compact(walled)
	return &sandboxRules{homes: homes, walled: walled}
}

func (r *sandboxRules) homeOrAbove(p string) bool {
	for _, hm := range r.homes {
		if pathHasPrefix(hm, p) {
			return true
		}
	}
	return false
}

func (r *sandboxRules) isWalled(p string) bool {
	for _, w := range r.walled {
		if pathHasPrefix(p, w) || pathHasPrefix(w, p) {
			return true
		}
	}
	return false
}

func (r *sandboxRules) narrow(dir string) bool {
	if r.homeOrAbove(dir) {
		return false
	}
	for _, hm := range r.homes {
		if rest, ok := stripPathPrefix(dir, hm); ok {
			return componentCount(rest) >= 2
		}
	}
	return depthFromRoot(dir) >= 2
}

func (r *sandboxRules) looseInHome(file string, exe bool) bool {
	c := filepath.Clean(file)
	if c == "/" {
		return true
	}
	dir := filepath.Dir(c)
	if exe {
		for _, hm := range r.homes {
			if hm == dir {
				return true
			}
		}
		return false
	}
	for _, hm := range r.homes {
		if pathHasPrefix(dir, hm) {
			return !r.narrow(dir)
		}
	}
	return false
}

func (r *sandboxRules) showable(path string, exe bool) ([]sandboxRead, bool) {
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, false
	}
	realPath = filepath.Clean(realPath)
	fi, err := os.Stat(realPath)
	if err != nil {
		return nil, false
	}
	isDir := fi.IsDir()
	isFile := fi.Mode().IsRegular()
	if !isDir && !isFile {
		return nil, false
	}
	cleanPath := filepath.Clean(path)
	for _, p := range []string{cleanPath, realPath} {
		if !filepath.IsAbs(p) || r.homeOrAbove(p) || r.isWalled(p) {
			return nil, false
		}
		if isDir && !inSystem(p) && !r.narrow(p) {
			return nil, false
		}
		if isFile && r.looseInHome(p, exe) {
			return nil, false
		}
	}
	var out []sandboxRead
	for _, at := range []string{cleanPath, realPath} {
		if !inSystem(at) {
			out = append(out, sandboxRead{From: realPath, At: at})
		}
	}
	return out, true
}

func (r *sandboxRules) installTree(exe string) []sandboxRead {
	cleanExe := filepath.Clean(exe)
	var candidates []string
	if cleanExe != "/" {
		parent := filepath.Dir(cleanExe)
		if filepath.Base(parent) == "bin" && parent != "/" {
			prefix := filepath.Dir(parent)
			candidates = append(candidates, prefix)
		}
		candidates = append(candidates, parent)
	}
	candidates = append(candidates, cleanExe)
	for _, c := range candidates {
		if reads, ok := r.showable(c, true); ok {
			return reads
		}
	}
	return nil
}

func scriptInterpreter(script, pathEnv string) (string, bool) {
	// #nosec G304 -- reads only the first 256 bytes of a resolved executable path to inspect its shebang.
	f, err := os.Open(script)
	if err != nil {
		return "", false
	}
	defer closeIgnoreErr(f)
	head, err := io.ReadAll(io.LimitReader(f, 256))
	if err != nil {
		return "", false
	}
	rest, ok := bytes.CutPrefix(head, []byte("#!"))
	if !ok {
		return "", false
	}
	if idx := bytes.IndexByte(rest, '\n'); idx >= 0 {
		rest = rest[:idx]
	}
	if !utf8.Valid(rest) {
		return "", false
	}
	parts := strings.Fields(string(rest))
	if len(parts) == 0 {
		return "", false
	}
	first := parts[0]
	if filepath.Base(first) == "env" {
		for _, p := range parts[1:] {
			if strings.HasPrefix(p, "-") || strings.ContainsRune(p, '=') {
				continue
			}
			if strings.HasPrefix(p, "/") {
				return p, true
			}
			return FindExecutable(p, pathEnv)
		}
		return "", false
	}
	return first, true
}

func expandArgPath(home, p string) (string, bool) {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, rest), true
	}
	if strings.HasPrefix(p, "/") {
		return p, true
	}
	return "", false
}

func sandboxReads(exe string, args []string, home, pathEnv string, rules *sandboxRules) []sandboxRead {
	files := []string{exe}
	if realExe, err := filepath.EvalSymlinks(exe); err == nil {
		if interp, ok := scriptInterpreter(realExe, pathEnv); ok {
			if realInterp, rErr := filepath.EvalSymlinks(interp); rErr == nil {
				files = append(files, realInterp)
			}
			files = append(files, interp)
		}
		files = append(files, realExe)
	}
	var out []sandboxRead
	for _, f := range files {
		out = append(out, rules.installTree(f)...)
	}
	for _, a := range args {
		if p, ok := expandArgPath(home, a); ok {
			if reads, ok2 := rules.showable(p, false); ok2 {
				out = append(out, reads...)
			}
		}
	}
	slices.SortFunc(out, func(a, b sandboxRead) int {
		if c := strings.Compare(a.From, b.From); c != 0 {
			return c
		}
		return strings.Compare(a.At, b.At)
	})
	return slices.Compact(out)
}

func visiblePath(pathEnv string, reads []sandboxRead) string {
	var dirs []string
	for _, d := range filepath.SplitList(pathEnv) {
		if !filepath.IsAbs(d) {
			continue
		}
		visible := inSystem(d)
		if !visible {
			for _, rd := range reads {
				if pathHasPrefix(d, rd.At) {
					visible = true
					break
				}
			}
		}
		if visible {
			dirs = append(dirs, d)
		}
	}
	if len(dirs) == 0 {
		return "/usr/bin:/bin"
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

func systemArgs(args *[]string) {
	for _, s := range SystemDirs {
		if target, err := os.Readlink(s); err == nil {
			*args = append(*args, "--symlink", target, s)
		} else if fi, statErr := os.Stat(s); statErr == nil && fi.IsDir() {
			*args = append(*args, "--ro-bind", s, s)
		}
	}
	// /etc/resolv.conf often points into /run (systemd-resolved); mount only that one file.
	if realPath, err := filepath.EvalSymlinks("/etc/resolv.conf"); err == nil && !inSystem(realPath) {
		*args = append(*args, "--ro-bind", realPath, realPath)
	}
}

type bwrapPlan struct {
	Exe     string
	Args    []string
	Home    string
	OwnHome string
	Work    string
	PathEnv string
	Hidden  []string
	Env     map[string]string
	Network bool
}

func bwrapArgs(p *bwrapPlan) []string {
	rules := newSandboxRules(p.Home, p.Hidden)
	reads := sandboxReads(p.Exe, p.Args, p.Home, p.PathEnv, rules)
	args := make([]string, 0, len(BaseBwrapFlags)+48+len(p.Args))
	args = append(args, BaseBwrapFlags...)
	if p.Network {
		args = append(args, "--share-net")
	}
	systemArgs(&args)
	args = append(args, "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp")
	for _, hm := range rules.homes {
		args = append(args, "--tmpfs", hm)
	}
	for _, rd := range reads {
		args = append(args, "--ro-bind", rd.From, rd.At)
	}
	// Cover any walled path that happens to live inside a system directory.
	for _, h := range rules.walled {
		if !inSystem(h) {
			continue
		}
		fi, err := os.Stat(h)
		if err != nil {
			continue
		}
		if fi.IsDir() {
			args = append(args, "--tmpfs", h)
		} else {
			args = append(args, "--ro-bind", "/dev/null", h)
		}
	}
	args = append(args, "--bind", p.OwnHome, p.OwnHome, "--bind", p.Work, p.Work)

	vPath := visiblePath(p.PathEnv, reads)
	args = append(args, "--setenv", "HOME", p.OwnHome, "--setenv", "PATH", vPath)
	envKeys := make([]string, 0, len(p.Env))
	for k := range p.Env {
		envKeys = append(envKeys, k)
	}
	slices.Sort(envKeys)
	for _, k := range envKeys {
		args = append(args, "--setenv", k, p.Env[k])
	}
	args = append(args, "--chdir", p.Work, "--", p.Exe)
	args = append(args, p.Args...)
	return args
}

func takeRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}
