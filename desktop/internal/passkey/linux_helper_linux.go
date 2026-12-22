//go:build linux

package passkey

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

func closePipeQuiet(f *os.File) {
	if f == nil {
		return
	}
	if err := f.Close(); err != nil {
		_ = err
	}
}

var (
	errPipedSpawn    = errors.New("spawn failed")
	errPipedTimedOut = errors.New("command timed out")
)

type pipedResult struct {
	stdout   []byte
	stderr   []byte
	exitCode int
}

func runPipedWithReaper(
	cmd *exec.Cmd,
	stdinBytes []byte,
	maxOut int,
	limit time.Duration,
	onReaped func(),
) (pipedResult, error) {
	return runPipedWithReaperKill(cmd, stdinBytes, maxOut, limit, onReaped, func(p *os.Process) error {
		return p.Kill()
	})
}

func runPipedWithReaperKill(
	cmd *exec.Cmd,
	stdinBytes []byte,
	maxOut int,
	limit time.Duration,
	onReaped func(),
	killFn func(*os.Process) error,
) (pipedResult, error) {
	var releaseOnce sync.Once
	release := func() {
		if onReaped != nil {
			releaseOnce.Do(onReaped)
		}
	}

	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		release()
		return pipedResult{}, fmt.Errorf("%w: %w", errPipedSpawn, err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		closePipeQuiet(stdoutR)
		closePipeQuiet(stdoutW)
		release()
		return pipedResult{}, fmt.Errorf("%w: %w", errPipedSpawn, err)
	}
	var stdinR, stdinW *os.File
	if len(stdinBytes) > 0 {
		stdinR, stdinW, err = os.Pipe()
		if err != nil {
			closePipeQuiet(stdoutR)
			closePipeQuiet(stdoutW)
			closePipeQuiet(stderrR)
			closePipeQuiet(stderrW)
			release()
			return pipedResult{}, fmt.Errorf("%w: %w", errPipedSpawn, err)
		}
		cmd.Stdin = stdinR
	} else {
		cmd.Stdin = nil
	}
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	if startErr := cmd.Start(); startErr != nil {
		closePipeQuiet(stdoutR)
		closePipeQuiet(stdoutW)
		closePipeQuiet(stderrR)
		closePipeQuiet(stderrW)
		closePipeQuiet(stdinR)
		closePipeQuiet(stdinW)
		release()
		return pipedResult{}, fmt.Errorf("%w: %w", errPipedSpawn, startErr)
	}

	// Close child-side pipe ends in parent so reader goroutines observe EOF on child exit.
	closePipeQuiet(stdoutW)
	closePipeQuiet(stderrW)
	closePipeQuiet(stdinR)

	inDone := make(chan struct{})
	if stdinW != nil {
		buf := make([]byte, len(stdinBytes))
		copy(buf, stdinBytes)
		go func() {
			defer close(inDone)
			defer clear(buf)
			if _, wErr := stdinW.Write(buf); wErr != nil {
				_ = wErr
			}
			closePipeQuiet(stdinW)
		}()
	} else {
		close(inDone)
	}

	outCh := make(chan []byte, 1)
	go func() {
		outCh <- readBoundedAndDrain(stdoutR, maxOut)
	}()

	errCh := make(chan []byte, 1)
	go func() {
		errCh <- readBoundedAndDrain(stderrR, maxOut)
	}()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	timer := time.NewTimer(limit)
	defer timer.Stop()

	select {
	case waitErr := <-waitCh:
		<-inDone
		stdout := <-outCh
		stderr := <-errCh
		release()
		code := 0
		if waitErr != nil {
			code = -1
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				code = exitErr.ExitCode()
			}
		}
		return pipedResult{stdout: stdout, stderr: stderr, exitCode: code}, waitErr

	case <-timer.C:
		var killErr error
		if cmd.Process != nil && killFn != nil {
			killErr = killFn(cmd.Process)
		} else {
			killErr = errors.New("no process")
		}
		if killErr == nil || errors.Is(killErr, os.ErrProcessDone) {
			if waitErr := <-waitCh; waitErr != nil {
				_ = waitErr
			}
			<-inDone
			<-outCh
			<-errCh
			release()
		} else {
			// Setuid-root pkexec cannot be signaled by an unprivileged caller (EPERM).
			// Detach a background reaper so the caller gets an immediate timeout error
			// while holding any install guard until the lingering prompt exits.
			go func() {
				defer release()
				if waitErr := <-waitCh; waitErr != nil {
					_ = waitErr
				}
				<-inDone
				<-outCh
				<-errCh
			}()
		}
		return pipedResult{}, errPipedTimedOut
	}
}

func readBoundedAndDrain(r *os.File, maxOut int) []byte {
	defer closePipeQuiet(r)
	if maxOut < 0 {
		maxOut = 0
	}
	data, rErr := io.ReadAll(io.LimitReader(r, int64(maxOut)))
	if rErr != nil {
		_ = rErr
	}
	if _, cErr := io.Copy(io.Discard, r); cErr != nil {
		_ = cErr
	}
	return data
}

var (
	pkexecAllowlist = []string{
		"/usr/bin/pkexec",
		"/bin/pkexec",
		"/run/wrappers/bin/pkexec",
	}
	systemPackageHelperPaths = []string{
		"/usr/lib/mixtape/mixtape-passkey-helper",
		"/usr/libexec/mixtape/mixtape-passkey-helper",
	}
)

// Hardcoded atomic root installer run via:
// pkexec /bin/sh -c <script> _ <mode> <bin_src> <expected_bin_sha> <expected_policy_sha>
// with EmbeddedPolkitPolicy delivered on stdin. Exact parity with desktop/src/linux_helper.rs.
const installHelperSh = `set -eu
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH
umask 077

MODE="$1"
BIN_SRC="$2"
EXPECTED_BIN_SHA="$3"
EXPECTED_POLICY_SHA="$4"

BIN_DIR="/usr/local/libexec"
POLICY_DIR="/usr/share/polkit-1/actions"
BIN_DST="$BIN_DIR/mixtape-passkey-helper"
POLICY_DST="$POLICY_DIR/dev.mxtp.passkey.policy"
VAULT_ROOT="/var/lib/mixtape-passkey"

check_root_safe_dir() {
  d="$1"
  [ ! -L "$d" ]
  if [ -e "$d" ]; then
    [ -d "$d" ]
    uid="$(stat -c '%u' "$d")"
    [ "$uid" = "0" ]
    mode="$(stat -c '%a' "$d")"
    [ "$(( 0$mode & 022 ))" -eq 0 ]
  fi
}

walk_root_ancestors() {
  cur="$(dirname -- "$1")"
  while true; do
    if [ -L "$cur" ]; then
      luid="$(stat -c '%u' "$cur")"
      [ "$luid" = "0" ]
      [ -d "$cur" ]
      tuid="$(stat -Lc '%u' "$cur")"
      tmode="$(stat -Lc '%a' "$cur")"
      [ "$tuid" = "0" ]
      [ "$(( 0$tmode & 022 ))" -eq 0 ]
    else
      check_root_safe_dir "$cur"
    fi
    if [ "$cur" = "/" ]; then
      break
    fi
    cur="$(dirname -- "$cur")"
  done
}

for d in /usr /usr/local /usr/share /usr/share/polkit-1 /var /var/lib; do
  check_root_safe_dir "$d"
done
for p in "$BIN_DIR" "$POLICY_DIR" "$VAULT_ROOT" "$BIN_DST" "$POLICY_DST"; do
  [ ! -L "$p" ]
done

[ -f "$BIN_SRC" ] && [ ! -L "$BIN_SRC" ]

install -d -o root -g root -m 0755 "$BIN_DIR"
install -d -o root -g root -m 0755 "$POLICY_DIR"
if [ -e "$VAULT_ROOT" ] && [ ! -d "$VAULT_ROOT" ]; then
  exit 1
fi
install -d -o root -g root -m 0700 "$VAULT_ROOT"
chown root:root "$VAULT_ROOT"
chmod 0700 "$VAULT_ROOT"

BIN_TMP="$(mktemp "$BIN_DIR/.mixtape-passkey-helper.tmp.XXXXXX")"
POLICY_TMP="$(mktemp "$POLICY_DIR/.dev.mxtp.passkey.policy.tmp.XXXXXX")"
cleanup() { rm -f "$BIN_TMP" "$POLICY_TMP"; }
trap cleanup EXIT INT TERM

if [ "$MODE" = "root-owned" ]; then
  walk_root_ancestors "$BIN_SRC"
  [ -x "$BIN_SRC" ]
  buid="$(stat -c '%u' "$BIN_SRC")"
  bmode="$(stat -c '%a' "$BIN_SRC")"
  [ "$buid" = "0" ]
  [ "$(( 0$bmode & 022 ))" -eq 0 ]
  cp -- "$BIN_SRC" "$BIN_TMP"
  chown root:root "$BIN_TMP"
  chmod 0700 "$BIN_TMP"
elif [ "$MODE" = "pinned" ]; then
  cp -- "$BIN_SRC" "$BIN_TMP"
  chown root:root "$BIN_TMP"
  chmod 0700 "$BIN_TMP"
  ACTUAL_BIN_SHA="$(sha256sum "$BIN_TMP" | awk '{print $1}')"
  [ "$ACTUAL_BIN_SHA" = "$EXPECTED_BIN_SHA" ]
else
  exit 1
fi

cat > "$POLICY_TMP"
chown root:root "$POLICY_TMP"
chmod 0600 "$POLICY_TMP"
ACTUAL_POLICY_SHA="$(sha256sum "$POLICY_TMP" | awk '{print $1}')"
[ "$ACTUAL_POLICY_SHA" = "$EXPECTED_POLICY_SHA" ]

chmod 0755 "$BIN_TMP"
chmod 0644 "$POLICY_TMP"
mv -f "$BIN_TMP" "$BIN_DST"
mv -f "$POLICY_TMP" "$POLICY_DST"
trap - EXIT INT TERM
`

func findPkexec() (string, bool) {
	for _, p := range pkexecAllowlist {
		if VerifyOwnedPathAndAncestors(p, 0, true, true) {
			return p, true
		}
	}
	return "", false
}

// IsHelperInstalled reports whether the root-owned Linux Polkit passkey helper, its
// dedicated policy, and an allowlisted pkexec binary are safely installed.
func IsHelperInstalled() bool {
	if !VerifyOwnedPathAndAncestors(HelperBinPath, 0, true, false) {
		return false
	}
	if !VerifyOwnedPathAndAncestors(HelperPolicyPath, 0, false, false) {
		return false
	}
	_, ok := findPkexec()
	return ok
}

// FindVerifiedHelperSource locates a verified helper binary for the running process.
func FindVerifiedHelperSource() (*StagedHelperSource, bool) {
	uid := uint32(os.Geteuid()) // #nosec G115
	var exeDir string
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		home = ""
	}
	return FindVerifiedHelperSourceIn(exeDir, home, systemPackageHelperPaths, uid, pinnedHelperSHA256)
}

// CanInstallLinuxHelper reports whether 1-click GUI installation via pkexec is available.
func CanInstallLinuxHelper() bool {
	if IsHelperInstalled() {
		return false
	}
	if _, ok := findPkexec(); !ok {
		return false
	}
	if !VerifyOwnedPathAndAncestors("/bin/sh", 0, true, true) {
		return false
	}
	_, ok := FindVerifiedHelperSource()
	return ok
}

// InstallHelperViaPkexec installs the Linux Polkit passkey helper and embedded Polkit policy
// atomically via pkexec using the hardcoded root shell recipe.
func InstallHelperViaPkexec() error {
	guard, err := acquireInstallGuard()
	if err != nil {
		return err
	}
	guardTransferred := false
	defer func() {
		if !guardTransferred {
			guard.Release()
		}
	}()

	if IsHelperInstalled() {
		return nil
	}
	pkexec, ok := findPkexec()
	if !ok {
		return ErrNotAllowed("Polkit (pkexec) is not available on this machine.")
	}
	if !VerifyOwnedPathAndAncestors("/bin/sh", 0, true, true) {
		return ErrStore("System /bin/sh failed ownership verification.")
	}
	src, ok := FindVerifiedHelperSource()
	if !ok {
		return ErrStore("No verified Linux Fingerprint helper binary is available for 1-click install. Install from a system package or run sudo sh desktop/linux/install-passkey-helper.sh.")
	}

	expectedPolicySHA := EmbeddedPolicySHA256Hex()
	cmd := exec.CommandContext(context.Background(), pkexec, "/bin/sh", "-c", installHelperSh, "_", string(src.Kind), src.HelperBin, src.ExpectedSHA256, expectedPolicySHA) // #nosec G204 -- allowlisted pkexec & hardcoded recipe
	guardTransferred = true
	res, runErr := runPipedWithReaper(cmd, []byte(EmbeddedPolkitPolicy), 64*1024, 120*time.Second, guard.Release)
	if runErr != nil {
		if errors.Is(runErr, errPipedSpawn) {
			return ErrNotAllowed(fmt.Sprintf("Couldn't start Polkit prompt: %v", runErr))
		}
		if errors.Is(runErr, errPipedTimedOut) {
			return ErrNotAllowed("Fingerprint setup timed out.")
		}
		if res.exitCode == 126 || res.exitCode == 127 {
			return ErrNotAllowed("Fingerprint setup was cancelled.")
		}
		return ErrNotAllowed("Couldn't enable Fingerprint unlock.")
	}
	if !IsHelperInstalled() {
		return ErrStore("Fingerprint helper installed, but verification failed.")
	}
	return nil
}

// InvokeCreate calls pkexec /usr/local/libexec/mixtape-passkey-helper for webauthn.create.
func InvokeCreate(origin string, opts CreateOptions) (CreateResponse, error) {
	rawOpts, err := json.Marshal(opts)
	if err != nil {
		return CreateResponse{}, ErrInvalidInput("malformed create options")
	}
	resp, err := invokePkexec(HelperRequest{
		Op:      "create",
		Origin:  origin,
		Options: rawOpts,
	})
	if err != nil {
		return CreateResponse{}, err
	}
	switch resp.Status {
	case "created":
		var cred CreateResponse
		if uerr := json.Unmarshal(resp.Credential, &cred); uerr != nil {
			return CreateResponse{}, ErrStore(fmt.Sprintf("invalid helper create response: %v", uerr))
		}
		return cred, nil
	case "error":
		return CreateResponse{}, mapHelperError(resp.Code, resp.Error)
	default:
		return CreateResponse{}, ErrStore("unexpected helper response for create")
	}
}

// InvokeGet calls pkexec /usr/local/libexec/mixtape-passkey-helper for webauthn.get.
func InvokeGet(origin string, opts GetOptions) (GetResponse, error) {
	rawOpts, err := json.Marshal(opts)
	if err != nil {
		return GetResponse{}, ErrInvalidInput("malformed get options")
	}
	resp, err := invokePkexec(HelperRequest{
		Op:      "get",
		Origin:  origin,
		Options: rawOpts,
	})
	if err != nil {
		return GetResponse{}, err
	}
	switch resp.Status {
	case "assertion":
		var cred GetResponse
		if uerr := json.Unmarshal(resp.Credential, &cred); uerr != nil {
			return GetResponse{}, ErrStore(fmt.Sprintf("invalid helper assertion response: %v", uerr))
		}
		return cred, nil
	case "error":
		return GetResponse{}, mapHelperError(resp.Code, resp.Error)
	default:
		return GetResponse{}, ErrStore("unexpected helper response for get")
	}
}

func invokePkexec(req HelperRequest) (HelperResponse, error) {
	payload, err := EncodeHelperRequest(req)
	if err != nil {
		return HelperResponse{}, err
	}
	defer clear(payload)

	if !IsHelperInstalled() {
		return HelperResponse{}, ErrNotAllowed("Linux Polkit passkey helper is not safely installed.")
	}
	pkexec, ok := findPkexec()
	if !ok {
		return HelperResponse{}, ErrNotAllowed("pkexec is not available on this system.")
	}

	cmd := exec.CommandContext(context.Background(), pkexec, HelperBinPath) // #nosec G204 -- allowlisted pkexec & fixed root helper path
	res, runErr := runPipedWithReaper(cmd, payload, 128*1024, 60*time.Second, nil)
	if runErr != nil {
		if errors.Is(runErr, errPipedSpawn) {
			return HelperResponse{}, ErrNotAllowed(fmt.Sprintf("Couldn't start pkexec: %v", runErr))
		}
		if errors.Is(runErr, errPipedTimedOut) {
			return HelperResponse{}, ErrNotAllowed("Passkey verification timed out.")
		}
		return HelperResponse{}, ErrNotAllowed("Passkey verification was cancelled or denied.")
	}

	var resp HelperResponse
	if uerr := json.Unmarshal(res.stdout, &resp); uerr != nil {
		return HelperResponse{}, ErrStore(fmt.Sprintf("invalid helper response: %v", uerr))
	}
	return resp, nil
}
