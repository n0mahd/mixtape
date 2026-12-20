//go:build linux

package passkey

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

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
	defer guard.Release()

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
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, pkexec, "/bin/sh", "-c", installHelperSh, "_", string(src.Kind), src.HelperBin, src.ExpectedSHA256, expectedPolicySHA) // #nosec G204 -- allowlisted pkexec & hardcoded recipe
	cmd.Stdin = bytes.NewReader([]byte(EmbeddedPolkitPolicy))
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{buf: &stderr, max: 64 * 1024}

	if runErr := cmd.Run(); runErr != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return ErrNotAllowed("Fingerprint setup timed out.")
		}
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) && (exitErr.ExitCode() == 126 || exitErr.ExitCode() == 127) {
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

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, pkexec, HelperBinPath) // #nosec G204 -- allowlisted pkexec & fixed root helper path
	cmd.Stdin = bytes.NewReader(payload)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return HelperResponse{}, ErrNotAllowed(fmt.Sprintf("Couldn't pipe pkexec stdout: %v", err))
	}
	if startErr := cmd.Start(); startErr != nil {
		return HelperResponse{}, ErrNotAllowed(fmt.Sprintf("Couldn't start pkexec: %v", startErr))
	}
	outBytes, readErr := io.ReadAll(io.LimitReader(stdout, 128*1024))
	waitErr := cmd.Wait()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return HelperResponse{}, ErrNotAllowed("Passkey verification timed out.")
	}
	if waitErr != nil || readErr != nil {
		return HelperResponse{}, ErrNotAllowed("Passkey verification was cancelled or denied.")
	}

	var resp HelperResponse
	if uerr := json.Unmarshal(outBytes, &resp); uerr != nil {
		return HelperResponse{}, ErrStore(fmt.Sprintf("invalid helper response: %v", uerr))
	}
	return resp, nil
}

type limitedWriter struct {
	buf *bytes.Buffer
	max int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	rem := w.max - w.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = w.buf.Write(p)
		} else {
			_, _ = w.buf.Write(p[:rem])
		}
	}
	return len(p), nil
}
