#!/bin/sh
# Installs the optional root-isolated Linux Polkit passkey helper for Mixtape Desktop,
# enabling native Touch ID (pam_fprintd) / desktop Polkit prompts while keeping private
# passkey material out of reach of same-UID local coding agents.
#
# Usage:
#   sudo sh desktop/linux/install-passkey-helper.sh [path/to/mixtape-passkey-helper]

set -eu

SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
POLICY_SRC="$SCRIPT_DIR/dev.mxtp.passkey.policy"
BIN_DIR="/usr/local/libexec"
POLICY_DIR="/usr/share/polkit-1/actions"
BIN_DST="$BIN_DIR/mixtape-passkey-helper"
POLICY_DST="$POLICY_DIR/dev.mxtp.passkey.policy"
VAULT_ROOT="/var/lib/mixtape-passkey"

if [ "$(id -u)" -ne 0 ]; then
  echo "error: run this installer with sudo (as root)." >&2
  exit 1
fi

if [ "${1:-}" != "" ]; then
  BIN_SRC="$1"
elif [ -x "$SCRIPT_DIR/mixtape-passkey-helper" ]; then
  BIN_SRC="$SCRIPT_DIR/mixtape-passkey-helper"
elif [ -x "$SCRIPT_DIR/../target/release/mixtape-passkey-helper" ]; then
  BIN_SRC="$SCRIPT_DIR/../target/release/mixtape-passkey-helper"
else
  echo "error: mixtape-passkey-helper binary not found." >&2
  echo "Build it first with: cargo build --manifest-path desktop/Cargo.toml --release --bin mixtape-passkey-helper" >&2
  echo "Or pass its path: sudo sh $0 /path/to/mixtape-passkey-helper" >&2
  exit 1
fi

if [ ! -f "$BIN_SRC" ] || [ -L "$BIN_SRC" ]; then
  echo "error: helper binary must be a regular file (not a symlink): $BIN_SRC" >&2
  exit 1
fi

if [ ! -f "$POLICY_SRC" ] || [ -L "$POLICY_SRC" ]; then
  echo "error: policy file not found or is a symlink: $POLICY_SRC" >&2
  exit 1
fi

# Refuse symlinks on every destination directory and target path.
for p in "$BIN_DIR" "$POLICY_DIR" "$VAULT_ROOT" "$BIN_DST" "$POLICY_DST"; do
  if [ -L "$p" ]; then
    echo "error: refusing symlink destination path: $p" >&2
    exit 1
  fi
done

install -d -o root -g root -m 0755 "$BIN_DIR"
install -d -o root -g root -m 0755 "$POLICY_DIR"

if [ -e "$VAULT_ROOT" ] && [ ! -d "$VAULT_ROOT" ]; then
  echo "error: vault root exists and is not a directory: $VAULT_ROOT" >&2
  exit 1
fi
install -d -o root -g root -m 0700 "$VAULT_ROOT"
# Enforce strict ownership and mode even when VAULT_ROOT already existed.
chown root:root "$VAULT_ROOT"
chmod 0700 "$VAULT_ROOT"

BIN_TMP=""
POLICY_TMP=""
cleanup() {
  if [ -n "$BIN_TMP" ] && [ -e "$BIN_TMP" ]; then rm -f "$BIN_TMP"; fi
  if [ -n "$POLICY_TMP" ] && [ -e "$POLICY_TMP" ]; then rm -f "$POLICY_TMP"; fi
}
trap cleanup EXIT INT TERM

# Stage both files in their destination directories and atomically rename into place.
BIN_TMP="$(mktemp "$BIN_DIR/.mixtape-passkey-helper.tmp.XXXXXX")"
cp -- "$BIN_SRC" "$BIN_TMP"
chown root:root "$BIN_TMP"
chmod 0755 "$BIN_TMP"

POLICY_TMP="$(mktemp "$POLICY_DIR/.dev.mxtp.passkey.policy.tmp.XXXXXX")"
cp -- "$POLICY_SRC" "$POLICY_TMP"
chown root:root "$POLICY_TMP"
chmod 0644 "$POLICY_TMP"

mv -f "$BIN_TMP" "$BIN_DST"
BIN_TMP=""
mv -f "$POLICY_TMP" "$POLICY_DST"
POLICY_TMP=""

echo "Installed Mixtape Linux passkey helper:"
echo "  Binary: $BIN_DST (root:root 0755)"
echo "  Policy: $POLICY_DST (root:root 0644)"
echo "  Vault:  $VAULT_ROOT (root:root 0700)"
echo "Mixtape Desktop will automatically use native Polkit / Touch ID on its next hub window."
