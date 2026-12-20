#!/usr/bin/env bash
# Real macOS checks that need no VM, for an Apple Silicon Mac or macOS CI runner:
#
#   1. The install script the hub serves, parsed and run (no code) by macOS's own
#      /bin/sh, which is bash 3.2.
#   2. The Go packages a Mac runs, tested on APFS (case-insensitive by default, so links
#      and name collisions behave as on the owner's Mac, not as on ext4).
#   3. mxtp built here and run against an empty home.
#
#   e2e/vm/macos-apfs.sh
#
# Everything runs with HOME, XDG_* and TMPDIR inside a fresh mktemp -d folder, and a fake
# launchctl first on PATH that only records its arguments. The real ~/Library/LaunchAgents
# and launchd (gui/<uid>) are never touched; the script checks that at the end. Written
# for bash 3.2 too.
set -euo pipefail

if [ "$(uname -s)" != Darwin ]; then
  echo "macos-apfs.sh runs on macOS only (this is $(uname -s))." >&2
  exit 1
fi

repo="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$repo"

# Keep Go's caches pointing at the real home so module downloads aren't repeated inside $tmp.
export GOPATH="${GOPATH:-$(go env GOPATH)}"
export GOCACHE="${GOCACHE:-$(go env GOCACHE)}"
export GOMODCACHE="${GOMODCACHE:-$(go env GOMODCACHE)}"
real_agents="$HOME/Library/LaunchAgents"
agents_before="$(ls -la "$real_agents" 2>/dev/null || echo none)"

tmp="$(mktemp -d)"
trap 'chmod -R u+w "$tmp" 2>/dev/null || true; rm -rf "$tmp"' EXIT
export HOME="$tmp/home"
export XDG_CONFIG_HOME="$HOME/.config" XDG_DATA_HOME="$HOME/.local/share"
export XDG_STATE_HOME="$HOME/.local/state" XDG_CACHE_HOME="$HOME/.cache"
export GIT_CONFIG_GLOBAL="$HOME/.gitconfig" GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
export TMPDIR="$tmp/tmp"
mkdir -p "$HOME" "$TMPDIR" "$tmp/bin"
printf '[user]\n\tname = Mixtape Verify\n\temail = verify@example.invalid\n[init]\n\tdefaultBranch = main\n' >"$GIT_CONFIG_GLOBAL"
cat >"$tmp/bin/launchctl" <<EOF
#!/bin/sh
printf '%s\n' "launchctl \$*" >> "$tmp/launchctl.log"
exit 0
EOF
chmod 755 "$tmp/bin/launchctl"
export PATH="$tmp/bin:$PATH"

step() { printf '\n== %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }

step "Filesystem"
touch "$tmp/CaseProbe"
if [ -e "$tmp/caseprobe" ]; then case_note="case-insensitive"; else case_note="case-sensitive"; fi
echo "$(mount | awk '$3 == "/" { print $1, $4 }') - $tmp is $case_note"
rm -f "$tmp/CaseProbe"

step "The install script under macOS's /bin/sh"
/bin/sh --version 2>&1 | head -n 1
MIXTAPE_DUMP_INSTALL_SCRIPT="$tmp/install.sh" go test -count=1 -run TestDumpInstallScript ./internal/hubapi
[ -s "$tmp/install.sh" ] || fail "the install test didn't write the script"
/bin/sh -n "$tmp/install.sh" || fail "/bin/sh -n refused the install script"
status=0
/bin/sh "$tmp/install.sh" >"$tmp/install.out" 2>&1 || status=$?
[ "$status" -eq 1 ] || fail "the script without a code exited $status, not 1: $(cat "$tmp/install.out")"
grep -q "Give the pairing code" "$tmp/install.out" || fail "the script without a code said: $(cat "$tmp/install.out")"
echo "parsed and ran under /bin/sh"

if [ "${MIXTAPE_SKIP_GO_TESTS:-0}" = "1" ]; then
  step "Go package tests on APFS (skipped: MIXTAPE_SKIP_GO_TESTS=1)"
else
  step "Go package tests on APFS"
  go test -race -count=1 ./...
fi

step "mxtp against an empty home"
bin="$tmp/mxtp"
CGO_ENABLED=0 go build -trimpath -o "$bin" ./cmd/mxtp
for args in "status" "run --dry-run" "run"; do
  status=0
  # shellcheck disable=SC2086 # the arguments split on purpose
  "$bin" $args >"$tmp/mxtp.out" 2>&1 || status=$?
  [ "$status" -eq 1 ] || fail "mxtp $args exited $status: $(cat "$tmp/mxtp.out")"
  grep -q "isn't paired with a hub yet" "$tmp/mxtp.out" || fail "mxtp $args said: $(cat "$tmp/mxtp.out")"
  echo "mxtp $args: not paired, as it should say"
done
written="$(find "$HOME" -type f ! -path "$GIT_CONFIG_GLOBAL")"
[ -z "$written" ] || fail "mxtp wrote files while unpaired: $written"
if [ -s "$tmp/launchctl.log" ]; then
  fail "something called launchctl: $(cat "$tmp/launchctl.log")"
fi

step "The real launchd agents are untouched"
agents_after="$(ls -la "$real_agents" 2>/dev/null || echo none)"
[ "$agents_before" = "$agents_after" ] || fail "$real_agents changed during the run"
echo "unchanged"

printf '\nmacOS checks passed.\n'
