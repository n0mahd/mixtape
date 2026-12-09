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
BIN_DST="/usr/local/libexec/mixtape-passkey-helper"
POLICY_DST="/usr/share/polkit-1/actions/dev.mxtp.passkey.policy"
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
  echo "error: policy file not found: $POLICY_SRC" >&2
  exit 1
fi

install -d -o root -g root -m 0755 /usr/local/libexec
install -d -o root -g root -m 0755 /usr/share/polkit-1/actions
install -d -o root -g root -m 0700 "$VAULT_ROOT"
install -o root -g root -m 0755 "$BIN_SRC" "$BIN_DST"
install -o root -g root -m 0644 "$POLICY_SRC" "$POLICY_DST"

echo "Installed Mixtape Linux passkey helper:"
echo "  Binary: $BIN_DST (root:root 0755)"
echo "  Policy: $POLICY_DST (root:root 0644)"
echo "  Vault:  $VAULT_ROOT (root:root 0700)"
echo "Mixtape Desktop will automatically use native Polkit / Touch ID on its next hub window."
