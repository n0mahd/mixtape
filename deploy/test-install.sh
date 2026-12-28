#!/usr/bin/env bash
# shellcheck disable=SC2016 # the stubs are single-quoted on purpose: they expand when run
# Runs deploy/install.sh in throwaway homes, with stand-ins for tailscale, systemctl,
# loginctl, journalctl, sudo, and go first (and only) on PATH, so nothing
# touches this machine's services, Tailscale or Go builds. Takes about half a minute.
#
#   deploy/test-install.sh
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
root="$(mktemp -d)"
trap 'rc=$?; rm -rf "$root"; exit "$rc"' EXIT
real_git="$(command -v git)"
failures=0

# Host tools the script may use; everything else is a stub or missing.
host_tools=(bash sh env dirname id cat sed awk grep head tail mkdir touch rm ln install
  cp mv chmod mktemp sleep git ls sha256sum tar gzip find ssh-keygen)

# Generate ephemeral test-only Ed25519 signing keys (primary, backup, untrusted)
# and create test-patched copies of the three shell installers with ONLY those
# test pubkeys substituted. Production scripts never accept key-override env vars.
keys_dir="$root/keys"
mkdir -p "$keys_dir"
chmod 700 "$keys_dir"
ssh-keygen -q -t ed25519 -N "" -C "test-primary" -f "$keys_dir/primary"
ssh-keygen -q -t ed25519 -N "" -C "test-backup" -f "$keys_dir/backup"
ssh-keygen -q -t ed25519 -N "" -C "test-untrusted" -f "$keys_dir/untrusted"
test_primary_key="$keys_dir/primary"
test_backup_key="$keys_dir/backup"
test_untrusted_key="$keys_dir/untrusted"
test_primary_pub="$(awk '{print $1, $2}' "$keys_dir/primary.pub")"
test_backup_pub="$(awk '{print $1, $2}' "$keys_dir/backup.pub")"

prod_primary_pub="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILMmndox+/fMAG8SmLoqKFPq7qyUBqy8fsBgd5UL+27a"
prod_backup_pub="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMS6j/oKdOh6Fx5WmuTodg3tIfJKChyrQy4/xpDhKA+3"

test_repo="$root/test-repo"
mkdir -p "$test_repo/deploy" "$test_repo/site/public"
cp "$repo/go.mod" "$test_repo/go.mod"
cp "$repo/deploy/mixtape-hub.service" "$repo/deploy/hub.example.toml" "$test_repo/deploy/"
patch_test_script() {
  local src="$1" dst="$2"
  awk -v p1="$prod_primary_pub" -v t1="$test_primary_pub" -v p2="$prod_backup_pub" -v t2="$test_backup_pub" '{
    while ((idx = index($0, p1)) > 0) { $0 = substr($0, 1, idx - 1) t1 substr($0, idx + length(p1)) }
    while ((idx = index($0, p2)) > 0) { $0 = substr($0, 1, idx - 1) t2 substr($0, idx + length(p2)) }
    print
  }' "$src" >"$dst"
  chmod +x "$dst"
}
patch_test_script "$repo/deploy/get.sh" "$test_repo/deploy/get.sh"
patch_test_script "$repo/deploy/install.sh" "$test_repo/deploy/install.sh"
patch_test_script "$repo/site/public/install.sh" "$test_repo/site/public/install.sh"

stub() { # name body
  rm -f "$bin/$1"
  printf '#!/usr/bin/env bash\n%s\n' "$2" >"$bin/$1"
  chmod +x "$bin/$1"
}

sign_sums() { # dir [key_file]
  local dir="$1" key="${2:-$test_primary_key}"
  rm -f "$dir/SHA256SUMS.sig"
  ssh-keygen -Y sign -f "$key" -n mixtape-release "$dir/SHA256SUMS" </dev/null >/dev/null 2>&1
}

resign_desktop_release() { # dir tag [key_file]
  local dir="$1" tag="$2" key="${3:-$test_primary_key}"
  (
    cd "$dir"
    {
      printf '# mixtape-release: %s\n' "$tag"
      LC_ALL=C sha256sum \
        Mixtape-macos-aarch64.app.tar.gz \
        Mixtape-macos-x86_64.app.tar.gz \
        mixtape-deploy.tar.gz \
        mixtape-desktop-linux-aarch64.tar.gz \
        mixtape-desktop-linux-x86_64.tar.gz \
        mxtp-linux-aarch64 \
        mxtp-linux-x86_64 \
        mxtp-macos-aarch64 \
        mxtp-macos-x86_64
    } >SHA256SUMS
  )
  sign_sums "$dir" "$key"
}

# Build a fake GitHub release directory with binaries, deploy archive, signed SHA256SUMS and SHA256SUMS.sig.
make_release() { # dir [tag] [key_file]
  local dir="$1" tag="${2:-v0.1.0}" key="${3:-$test_primary_key}"
  mkdir -p "$dir"
  local f
  for f in mxtp-linux-x86_64 mxtp-linux-aarch64 mxtp-macos-x86_64 mxtp-macos-aarch64; do
    printf '#!/usr/bin/env bash\n# prebuilt %s\necho "Open this link to add a passkey (works once, for 15 minutes):"\necho\necho "  https://hub.example.ts.net:7443/setup/0123abcd"\n' "$f" >"$dir/$f"
    chmod +x "$dir/$f"
  done
  tar -C "$test_repo" -czf "$dir/mixtape-deploy.tar.gz" deploy/install.sh deploy/mixtape-hub.service deploy/hub.example.toml
  (
    cd "$dir"
    {
      printf '# mixtape-release: %s\n' "$tag"
      LC_ALL=C sha256sum mixtape-deploy.tar.gz mxtp-linux-x86_64 mxtp-linux-aarch64 mxtp-macos-x86_64 mxtp-macos-aarch64
    } >SHA256SUMS
  )
  sign_sums "$dir" "$key"
}

# Build a full release directory including Mixtape.app (macOS) and mixtape-desktop (Linux).
make_release_with_desktop() { # dir [tag] [key_file]
  local dir="$1" tag="${2:-v0.2.0}" key="${3:-$test_primary_key}" stage a
  make_release "$dir" "$tag" "$key"
  stage="$(mktemp -d "$root/desktop-stage.XXXXXX")"
  for a in aarch64 x86_64; do
    rm -rf "$stage/mac"
    mkdir -p "$stage/mac/Mixtape.app/Contents/MacOS" "$stage/mac/Mixtape.app/Contents/Resources"
    printf '#!/usr/bin/env bash\n# prebuilt mixtape-desktop-macos-%s\n' "$a" \
      >"$stage/mac/Mixtape.app/Contents/MacOS/mixtape-desktop"
    printf '#!/usr/bin/env bash\n# prebuilt mixtape-desktop-ui-macos-%s\n' "$a" \
      >"$stage/mac/Mixtape.app/Contents/MacOS/mixtape-desktop-ui"
    chmod 755 "$stage/mac/Mixtape.app/Contents/MacOS/mixtape-desktop" \
      "$stage/mac/Mixtape.app/Contents/MacOS/mixtape-desktop-ui"
    printf '<plist><dict><key>CFBundleIdentifier</key><string>dev.mxtp.desktop</string></dict></plist>\n' \
      >"$stage/mac/Mixtape.app/Contents/Info.plist"
    printf 'ICNS-STUB-%s\n' "$a" >"$stage/mac/Mixtape.app/Contents/Resources/icon.icns"
    tar -C "$stage/mac" -czf "$dir/Mixtape-macos-${a}.app.tar.gz" Mixtape.app

    rm -rf "$stage/lin"
    mkdir -p "$stage/lin"
    printf '#!/usr/bin/env bash\n# prebuilt mixtape-desktop-linux-%s\n' "$a" \
      >"$stage/lin/mixtape-desktop"
    printf '#!/usr/bin/env bash\n# prebuilt mixtape-desktop-ui-linux-%s\n' "$a" \
      >"$stage/lin/mixtape-desktop-ui"
    printf '#!/usr/bin/env bash\n# prebuilt mixtape-passkey-helper-linux-%s\n' "$a" \
      >"$stage/lin/mixtape-passkey-helper"
    chmod 755 "$stage/lin/mixtape-desktop" "$stage/lin/mixtape-desktop-ui" "$stage/lin/mixtape-passkey-helper"
    printf '[Desktop Entry]\nType=Application\nName=Mixtape\nExec=mixtape-desktop %%u\nIcon=mixtape\n' \
      >"$stage/lin/mixtape.desktop"
    printf 'PNG-STUB-%s\n' "$a" >"$stage/lin/icon-512.png"
    tar -C "$stage/lin" -czf "$dir/mixtape-desktop-linux-${a}.tar.gz" \
      icon-512.png mixtape-desktop mixtape-desktop-ui mixtape-passkey-helper mixtape.desktop
  done
  resign_desktop_release "$dir" "$tag" "$key"
}

# A fresh world: $home, $bin, $log. Pass tool names to leave out.
world() {
  local name="$1"
  shift
  w="$root/$name"
  home="$w/home" bin="$w/bin" log="$w/calls.log"
  mkdir -p "$home" "$bin" "$w/state" "$w/run" "$w/target"
  : >"$log"
  printf '[user]\n\tname = Test\n\temail = test@example.com\n' >"$home/.gitconfig"
  local t
  for t in "${host_tools[@]}"; do ln -s "$(command -v "$t")" "$bin/$t"; done
  stub uname '[[ "$1" == -s && -n "${STUB_OS:-}" ]] && { echo "$STUB_OS"; exit; }
[[ "$1" == -m && -n "${STUB_ARCH:-}" ]] && { echo "$STUB_ARCH"; exit; }
exec '"$(command -v uname)"' "$@"'
  # Stand-in curl: simulates GitHub's /releases/latest redirect and serves files from
  # STUB_RELEASE_DIR by basename.
  stub curl 'echo "curl $*" >>"$STUB_LOG"
out=""; url=""; write_out=""
while (($#)); do
  case "$1" in
    -o) out="$2"; shift ;;
    -w) write_out="$2"; shift ;;
    --proto|--connect-timeout|--max-time|--speed-limit|--speed-time) shift ;;
    -*) ;;
    *) url="$1" ;;
  esac
  shift
done
[[ -z "${STUB_CURL_FAIL:-}" ]] || { echo "curl: (7) Failed to connect" >&2; exit 7; }
if [[ "$url" == */releases/latest ]]; then
  if [[ -n "${STUB_RELEASE_DIR:-}" ]]; then
    eff="https://github.com/n0mahd/mixtape/releases/tag/${STUB_RELEASE_TAG:-v0.1.0}"
  else
    eff="https://github.com/n0mahd/mixtape/releases"
  fi
  [[ -n "$write_out" ]] && printf "%s" "$eff"
  exit 0
fi
[[ -n "${STUB_RELEASE_DIR:-}" ]] || { echo "curl: (22) The requested URL returned error: 404" >&2; exit 22; }
file="$STUB_RELEASE_DIR/${url##*/}"
[[ -f "$file" ]] || { echo "curl: (22) The requested URL returned error: 404" >&2; exit 22; }
if [[ -n "$out" ]]; then cp "$file" "$out"; else cat "$file"; fi'
  stub tailscale 'echo "tailscale $*" >>"$STUB_LOG"
case "$1" in
  ip) [[ -n "${STUB_LOGGED_OUT:-}" ]] && { echo "no current Tailscale IPs; state: NeedsLogin" >&2; exit 1; }; echo 100.64.0.1 ;;
  whois) printf "Machine:\n  Name:          hub.example.ts.net.\n  ID:            1\nUser:\n  Name:     you@example\n  ID:       2\n" ;;
  serve) [[ -n "${STUB_SERVE_FAIL:-}" ]] && { echo "Serve is not enabled on your tailnet. To enable, visit: https://login.tailscale.com/f/serve?node=x" >&2; exit 1; }
         echo "Available within your tailnet: https://hub.example.ts.net:7443/" ;;
esac'
  stub systemctl 'echo "systemctl $*" >>"$STUB_LOG"
case "$*" in
  "--user show-environment") [[ -z "${STUB_NO_USER_BUS:-}" ]] || { echo "Failed to connect to bus" >&2; exit 1; } ;;
  "--user is-active"*) [[ -z "${STUB_INACTIVE:-}" ]] ;;
esac'
  stub journalctl 'echo "mixtape-hub: allowed_logins is empty, so nobody could get in"'
  stub loginctl 'echo "loginctl $*" >>"$STUB_LOG"; [[ -z "${STUB_NO_LINGER:-}" ]]'
  stub sudo 'echo "sudo $*" >>"$STUB_LOG"; exec "$@"'
  # Writes a stand-in binary where `go build -o <path>` would; `mxtp hub setup` prints a link.
  stub go 'echo "go $*" >>"$STUB_LOG"
out=""
while (($#)); do
  case "$1" in
    -o) out="$2"; shift ;;
  esac
  shift
done
[[ -n "$out" ]] || { echo "stub go: missing -o" >&2; exit 2; }
mkdir -p "$(dirname "$out")"
printf "#!/usr/bin/env bash\n# mxtp static cgo=%s\necho \"Open this link to add a passkey (works once, for 15 minutes):\"\necho\necho \"  https://hub.example.ts.net:7443/setup/0123abcd\"\n" "${CGO_ENABLED:-}" >"$out"
chmod +x "$out"'
  for t in "$@"; do rm -f "$bin/$t"; done
}

# Runs install.sh in the current world; sets $out and $status. Extra args: VAR=value.
run() {
  status=0
  out="$(env -i HOME="$home" PATH="$bin" USER=tester STUB_LOG="$log" \
    XDG_STATE_HOME="$w/state" XDG_RUNTIME_DIR="$w/run" XDG_CONFIG_HOME="$home/.config" \
    GIT_CONFIG_NOSYSTEM=1 CARGO_TARGET_DIR="$w/target" "$@" \
    bash "$test_repo/deploy/install.sh" https://hub.example.ts.net:7443 </dev/null 2>&1)" || status=$?
}

check() { # description command...
  local what="$1"
  shift
  if "$@"; then
    echo "ok   $case_name: $what"
  else
    echo "FAIL $case_name: $what"
    printf '%s\n' "$out" | sed 's/^/     | /'
    failures=$((failures + 1))
  fi
}
says() { grep -qF -- "$1" <<<"$out"; }
not() { ! "$@"; }
failed() { ((status != 0)); }
no_build() { ! grep -q '^go ' "$log"; }

refuses() { # case, phrase, world args, -- env args
  case_name="$1"
  local phrase="$2"
  shift 2
  local leave=()
  while (($#)) && [[ "$1" != -- ]]; do leave+=("$1") && shift; done
  (($#)) && shift
  world "$case_name" ${leave[@]+"${leave[@]}"}
  run "$@"
  check "exits non-zero" failed
  check "says: $phrase" says "$phrase"
  check "nothing built" no_build
}

refuses not-linux "runs on Linux only" -- STUB_OS=Darwin
refuses no-go "go isn't installed" go
refuses no-git "git isn't installed" git
refuses no-tailscale "tailscale isn't installed" tailscale
refuses tailscale-signed-out "Tailscale isn't signed in" -- STUB_LOGGED_OUT=1
refuses no-user-bus "systemd user services aren't available" -- STUB_NO_USER_BUS=1
case_name=no-git-identity
world "$case_name"
rm "$home/.gitconfig"
run
check "exits non-zero" failed
check "asks for a git name and email" says "git has no name and email"
check "nothing built" no_build

case_name=fresh-home
world "$case_name"
run
k="$home/Knowledge"
check "succeeds" test "$status" -eq 0
check "lists what it will create first" says "This will:"
check "starter repo has one commit" test "$("$real_git" -C "$k" rev-list --count HEAD 2>/dev/null)" = 1
check "starter repo is on main" test "$("$real_git" -C "$k" branch --show-current 2>/dev/null)" = main
check "starter repo has the layout" test -f "$k/AGENTS.md" -a -d "$k/skills" -a -d "$k/memory" -a -d "$k/hooks"
check "says a remote is optional" says "needs no remote"
check "still shows how to add one" says "push -u origin main"
check "config lets in the Tailscale login" grep -q 'allowed_logins = \["you@example"\]' "$home/.config/mixtape/hub.toml"
check "says the machine's own login is let in" says "can open the hub through this machine's own Tailscale login"
check "config has no public_skills" bash -c "! grep -q public_skills '$home/.config/mixtape/hub.toml'"
check "config has no projects_dir" bash -c "! grep -q projects_dir '$home/.config/mixtape/hub.toml'"
check "unit is a copy, not a link" test -f "$home/.config/systemd/user/mixtape-hub.service" -a ! -L "$home/.config/systemd/user/mixtape-hub.service"
check "mxtp build is where the hub serves it" test -x "$w/state/mixtape-hub/dist/mxtp-linux-$(uname -m)"
check "builds static pure-Go mxtp" says "Building mxtp (static, pure Go)"
check "shows tailscale serve's output" says "Available within your tailnet"
check "prints the setup link" says "/setup/0123abcd"
check "no Skills or Projects folders made" test ! -e "$home/Skills" -a ! -e "$home/Projects"

case_name=optional-folders
world "$case_name"
mkdir "$home/Skills" "$home/Projects"
run
check "config names ~/Skills" grep -q 'public_skills = "~/Skills"' "$home/.config/mixtape/hub.toml"
check "config names ~/Projects" grep -q 'projects_dir = "~/Projects"' "$home/.config/mixtape/hub.toml"

case_name=existing-knowledge
world "$case_name"
k="$home/Knowledge"
mkdir -p "$k/skills/mine"
echo "# Mine" >"$k/AGENTS.md"
echo "x" >"$k/skills/mine/SKILL.md"
"$real_git" -C "$k" init -q -b main && "$real_git" -C "$k" add -A
HOME="$home" "$real_git" -C "$k" commit -q -m mine
before="$(cd "$k" && find . -type f -print0 | sort -z | xargs -0 sha256sum)"
run
check "succeeds" test "$status" -eq 0
check "knowledge repo left byte-for-byte alone" test "$(cd "$k" && find . -type f -print0 | sort -z | xargs -0 sha256sum)" = "$before"
check "a repo without a remote needs nothing more" not says "track it yet"

case_name=existing-remote
world "$case_name"
k="$home/Knowledge"
mkdir -p "$k/skills"
echo "# Mine" >"$k/AGENTS.md"
"$real_git" -C "$k" init -q -b main && "$real_git" -C "$k" add -A
HOME="$home" "$real_git" -C "$k" commit -q -m mine
"$real_git" -C "$k" remote add origin "$w/nowhere.git"
run
check "succeeds" test "$status" -eq 0
check "notes a remote that isn't tracked yet" says "doesn't track it yet"

case_name=existing-config
world "$case_name"
mkdir -p "$home/.config/mixtape" "$home/Knowledge"
printf 'allowed_logins = ["someone@else"]\nknowledge = "~/Knowledge"\npublic_url = "https://hub.example.ts.net:7443"\n' >"$home/.config/mixtape/hub.toml"
before="$(cat "$home/.config/mixtape/hub.toml")"
run
check "succeeds" test "$status" -eq 0
check "config untouched" test "$(cat "$home/.config/mixtape/hub.toml")" = "$before"
check "says it keeps the config" says "keep your existing"

case_name=serve-fails
world "$case_name"
run STUB_SERVE_FAIL=1
check "exits non-zero" failed
check "shows Tailscale's own message" says "Serve is not enabled on your tailnet"
check "retried with sudo" grep -q '^sudo tailscale serve' "$log"

case_name=service-inactive
world "$case_name"
run STUB_INACTIVE=1
check "exits non-zero" failed
check "says the service isn't running" says "isn't running"
check "shows the journal" says "allowed_logins is empty"
check "no setup link" bash -c "! grep -q /setup/ <<<\"\$0\"" "$out"

case_name=no-linger
world "$case_name"
run STUB_NO_LINGER=1
check "still succeeds" test "$status" -eq 0
check "warns the hub stops at log out" says "the hub stops when you do"

case_name=static-go-build
world "$case_name"
run
check "succeeds" test "$status" -eq 0
check "builds static mxtp via go build" grep -q '^go build -trimpath ' "$log"
check "static build is served" grep -q 'static cgo=0' "$w/state/mixtape-hub/dist/mxtp-linux-$(uname -m)"

case_name=bad-url
world "$case_name"
status=0
out="$(env -i HOME="$home" PATH="$bin" STUB_LOG="$log" bash "$repo/deploy/install.sh" hub 2>&1)" || status=$?
check "exits 2" test "$status" -eq 2
check "suggests this machine's address" says "https://hub.example.ts.net:7443"

# --- Prebuilt release download paths -------------------------------------------------

run_install() { # extra_env... -- extra_install_args...
  local env_args=() install_args=()
  while (($#)) && [[ "$1" != -- ]]; do env_args+=("$1"); shift; done
  (($#)) && shift
  install_args=("$@")
  status=0
  out="$(env -i HOME="$home" PATH="$bin" USER=tester STUB_LOG="$log" \
    XDG_STATE_HOME="$w/state" XDG_RUNTIME_DIR="$w/run" XDG_CONFIG_HOME="$home/.config" \
    GIT_CONFIG_NOSYSTEM=1 CARGO_TARGET_DIR="$w/target" ${env_args[@]+"${env_args[@]}"} \
    bash "$test_repo/deploy/install.sh" ${install_args[@]+"${install_args[@]}"} https://hub.example.ts.net:7443 </dev/null 2>&1)" || status=$?
}

run_get() { # [shell_cmd] env_args...
  local sh_bin="sh"
  if [[ "${1:-}" == --sh ]]; then
    sh_bin="$2"
    shift 2
  fi
  status=0
  out="$(env -i HOME="$home" PATH="$bin" USER=tester STUB_LOG="$log" \
    XDG_STATE_HOME="$w/state" XDG_RUNTIME_DIR="$w/run" XDG_CONFIG_HOME="$home/.config" \
    GIT_CONFIG_NOSYSTEM=1 "$@" \
    $sh_bin "$test_repo/deploy/get.sh" https://hub.example.ts.net:7443 </dev/null 2>&1)" || status=$?
}

all_curl_https() {
  local total https
  total="$(grep -c '^curl ' "$log" || true)"
  https="$(grep -c '^curl --proto =https --tlsv1.2 ' "$log" || true)"
  ((total > 0 && total == https))
}

# Build a throwaway git checkout tagged at $2 so we can test tag-matched auto-download.
make_tagged_clone() {
  local dir="$1" tag="$2"
  mkdir -p "$dir/deploy"
  touch "$dir/go.mod"
  cp "$test_repo/deploy/install.sh" "$test_repo/deploy/mixtape-hub.service" "$test_repo/deploy/hub.example.toml" "$dir/deploy/"
  "$real_git" -C "$dir" init -q -b main
  "$real_git" -C "$dir" add -A
  HOME="$home" "$real_git" -C "$dir" commit -q -m "release $tag"
  "$real_git" -C "$dir" tag "$tag"
}

case_name=clone-defaults-to-build
world "$case_name"
rel="$w/release"
make_release "$rel"
run STUB_RELEASE_DIR="$rel"
check "succeeds" test "$status" -eq 0
check "builds from source by default in a clone" grep -q '^go build' "$log"
check "did not curl" bash -c "! grep -q '^curl' '$log'"

case_name=clone-matching-tag-downloads
world "$case_name" go
rel="$w/release"
make_release "$rel"
clone="$w/clone"
make_tagged_clone "$clone" v0.1.0
status=0
out="$(env -i HOME="$home" PATH="$bin" USER=tester STUB_LOG="$log" \
  XDG_STATE_HOME="$w/state" XDG_RUNTIME_DIR="$w/run" XDG_CONFIG_HOME="$home/.config" \
  GIT_CONFIG_NOSYSTEM=1 CARGO_TARGET_DIR="$w/target" STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.1.0 \
  bash "$clone/deploy/install.sh" https://hub.example.ts.net:7443 </dev/null 2>&1)" || status=$?
check "succeeds on matching tag without go" test "$status" -eq 0
check "did not build" no_build
check "hub binary installed" test -x "$home/.local/bin/mxtp"
check "all four mxtp builds installed" test \
  -x "$w/state/mixtape-hub/dist/mxtp-linux-x86_64" \
  -a -x "$w/state/mixtape-hub/dist/mxtp-linux-aarch64" \
  -a -x "$w/state/mixtape-hub/dist/mxtp-macos-x86_64" \
  -a -x "$w/state/mixtape-hub/dist/mxtp-macos-aarch64"

case_name=clone-matching-tag-falls-back
world "$case_name"
clone="$w/clone"
make_tagged_clone "$clone" v0.1.0
status=0
out="$(env -i HOME="$home" PATH="$bin" USER=tester STUB_LOG="$log" \
  XDG_STATE_HOME="$w/state" XDG_RUNTIME_DIR="$w/run" XDG_CONFIG_HOME="$home/.config" \
  GIT_CONFIG_NOSYSTEM=1 CARGO_TARGET_DIR="$w/target" \
  bash "$clone/deploy/install.sh" https://hub.example.ts.net:7443 </dev/null 2>&1)" || status=$?
check "falls back to build when tag has no release" test "$status" -eq 0
check "explains why it fell back" says "No published release matches tag v0.1.0"
check "ran go build" grep -q '^go build' "$log"

case_name=download-without-go
world "$case_name" go
rel="$w/release"
make_release "$rel"
run_install STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.1.0 -- --download
check "succeeds without go" test "$status" -eq 0
check "did not build" no_build
check "resolves latest tag once" test "$(grep -c '/releases/latest' "$log")" -eq 1
check "uses resolved tag URL for downloads" grep -q '/releases/download/v0.1.0/SHA256SUMS' "$log"
check "all curl calls enforce https/tls1.2" all_curl_https
check "hub binary installed" test -x "$home/.local/bin/mxtp"
check "all four mxtp builds installed" test \
  -x "$w/state/mixtape-hub/dist/mxtp-linux-x86_64" \
  -a -x "$w/state/mixtape-hub/dist/mxtp-linux-aarch64" \
  -a -x "$w/state/mixtape-hub/dist/mxtp-macos-x86_64" \
  -a -x "$w/state/mixtape-hub/dist/mxtp-macos-aarch64"
check "prints the setup link" says "/setup/0123abcd"

case_name=build-flag-ignores-release
world "$case_name"
rel="$w/release"
make_release "$rel"
run_install STUB_RELEASE_DIR="$rel" -- --build
check "succeeds" test "$status" -eq 0
check "ran go build" grep -q '^go build' "$log"
check "did not curl" bash -c "! grep -q '^curl' '$log'"

case_name=download-bad-hub-checksum
world "$case_name" go
rel="$w/release"
make_release "$rel"
printf 'tampered\n' >>"$rel/mxtp-linux-$(uname -m)"
run_install STUB_RELEASE_DIR="$rel" -- --download
check "exits non-zero" failed
check "reports checksum mismatch" says "Checksum mismatch"
check "hub not installed" test ! -e "$home/.local/bin/mxtp"
check "config not written" test ! -e "$home/.config/mixtape/hub.toml"
check "knowledge repo not created" test ! -e "$home/Knowledge"
check "dist not populated" test ! -e "$w/state/mixtape-hub/dist"
check "tailscale serve not called" bash -c "! grep -q '^tailscale serve' '$log'"

case_name=download-bad-client-checksum
world "$case_name" go
rel="$w/release"
make_release "$rel"
printf 'tampered\n' >>"$rel/mxtp-macos-aarch64"
run_install STUB_RELEASE_DIR="$rel" -- --download
check "exits non-zero" failed
check "reports checksum mismatch" says "Checksum mismatch"
check "hub not installed when client build fails" test ! -e "$home/.local/bin/mxtp"
check "dist not populated" test ! -e "$w/state/mixtape-hub/dist"
check "service not written" test ! -e "$home/.config/systemd/user/mixtape-hub.service"

case_name=removes-legacy-mixtaped-dist-builds
world "$case_name" go
rel="$w/release"
make_release "$rel"
mkdir -p "$w/state/mixtape-hub/dist"
touch "$w/state/mixtape-hub/dist/mixtaped-linux-x86_64" "$w/state/mixtape-hub/dist/mixtaped-macos-aarch64"
run_install STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.1.0 -- --download
check "succeeds" test "$status" -eq 0
check "removes legacy mixtaped dist builds" test ! -e "$w/state/mixtape-hub/dist/mixtaped-linux-x86_64" -a ! -e "$w/state/mixtape-hub/dist/mixtaped-macos-aarch64"
check "installs mxtp builds" test -x "$w/state/mixtape-hub/dist/mxtp-linux-x86_64" -a -x "$w/state/mixtape-hub/dist/mxtp-macos-aarch64"

case_name=empty-sha256sums-install
world "$case_name" go
rel="$w/release"
make_release "$rel"
printf '# mixtape-release: v0.1.0\n' >"$rel/SHA256SUMS"
sign_sums "$rel"
run_install STUB_RELEASE_DIR="$rel" -- --download
check "exits non-zero" failed
check "says SHA256SUMS has no entry" says "SHA256SUMS has no entry"
check "hub not installed" test ! -e "$home/.local/bin/mxtp"

case_name=missing-hub-line-sha256sums
world "$case_name" go
rel="$w/release"
make_release "$rel"
grep -v "mxtp-linux-$(uname -m)" "$rel/SHA256SUMS" >"$rel/SHA256SUMS.new"
mv "$rel/SHA256SUMS.new" "$rel/SHA256SUMS"
sign_sums "$rel"
run_install STUB_RELEASE_DIR="$rel" -- --download
check "exits non-zero" failed
check "says SHA256SUMS has no entry for hub" says "SHA256SUMS has no entry for mxtp-linux-$(uname -m)"
check "hub not installed" test ! -e "$home/.local/bin/mxtp"

case_name=non-https-release-url-install
world "$case_name" go
run_install MIXTAPE_RELEASE_URL="http://example.com/rel" -- --download
check "exits non-zero" failed
check "refuses non-https URL" says "must start with https://"
check "did not curl" bash -c "! grep -q '^curl' '$log'"

case_name=get-sh-install
world "$case_name" go
rel="$w/release"
make_release "$rel"
run_get STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.1.0
check "succeeds without a clone or go" test "$status" -eq 0
check "resolves latest release only once across get.sh and install.sh" test "$(grep -c '/releases/latest' "$log")" -eq 1
check "uses resolved tag URL for archive and binaries" grep -q '/releases/download/v0.1.0/mixtape-deploy.tar.gz' "$log"
check "all curl calls enforce https/tls1.2" all_curl_https
check "hub binary installed" test -x "$home/.local/bin/mxtp"
check "all four mxtp builds installed" test \
  -x "$w/state/mixtape-hub/dist/mxtp-linux-x86_64" \
  -a -x "$w/state/mixtape-hub/dist/mxtp-linux-aarch64" \
  -a -x "$w/state/mixtape-hub/dist/mxtp-macos-x86_64" \
  -a -x "$w/state/mixtape-hub/dist/mxtp-macos-aarch64"
check "unit installed" test -f "$home/.config/systemd/user/mixtape-hub.service"
check "prints the setup link" says "/setup/0123abcd"

case_name=get-sh-no-release-yet
world "$case_name" go
run_get
check "exits non-zero" failed
check "says no release published yet" says "No Mixtape release has been published yet"
check "tells user to run deploy/install.sh --build" says "deploy/install.sh --build"
check "hub not installed" test ! -e "$home/.local/bin/mxtp"

case_name=get-sh-bad-checksum
world "$case_name" go
rel="$w/release"
make_release "$rel"
printf 'tampered\n' >>"$rel/mixtape-deploy.tar.gz"
run_get STUB_RELEASE_DIR="$rel"
check "exits non-zero" failed
check "reports checksum mismatch" says "Checksum mismatch"
check "hub not installed" test ! -e "$home/.local/bin/mxtp"
check "config not written" test ! -e "$home/.config/mixtape/hub.toml"

case_name=get-sh-empty-sha256sums
world "$case_name" go
rel="$w/release"
make_release "$rel"
printf '# mixtape-release: v0.1.0\n' >"$rel/SHA256SUMS"
sign_sums "$rel"
run_get STUB_RELEASE_DIR="$rel"
check "exits non-zero" failed
check "says SHA256SUMS has no entry" says "SHA256SUMS has no entry for mixtape-deploy.tar.gz"
check "hub not installed" test ! -e "$home/.local/bin/mxtp"

case_name=get-sh-missing-archive-line
world "$case_name" go
rel="$w/release"
make_release "$rel"
grep -v 'mixtape-deploy.tar.gz' "$rel/SHA256SUMS" >"$rel/SHA256SUMS.new"
mv "$rel/SHA256SUMS.new" "$rel/SHA256SUMS"
sign_sums "$rel"
run_get STUB_RELEASE_DIR="$rel"
check "exits non-zero" failed
check "says SHA256SUMS has no entry" says "SHA256SUMS has no entry for mixtape-deploy.tar.gz"
check "hub not installed" test ! -e "$home/.local/bin/mxtp"

case_name=non-https-release-url-get
world "$case_name" go
run_get MIXTAPE_RELEASE_URL="http://example.com/rel"
check "exits non-zero" failed
check "refuses non-https URL" says "must start with https://"
check "did not curl" bash -c "! grep -q '^curl' '$log'"

# --- Universal one-line installer (site/public/install.sh) ---------------------------

run_site_install() { # [--sh shell_cmd] env_args...
  local sh_bin="sh"
  if [[ "${1:-}" == --sh ]]; then
    sh_bin="$2"
    shift 2
  fi
  status=0
  out="$(env -i HOME="$home" PATH="$bin" USER=tester STUB_LOG="$log" "$@" \
    $sh_bin "$test_repo/site/public/install.sh" </dev/null 2>&1)" || status=$?
}

case_name=site-install-syntax
out="$(sh -n "$repo/site/public/install.sh" 2>&1)" && status=0 || status=$?
check "passes sh -n syntax check" test "$status" -eq 0

case_name=site-install-linux-x86_64
world "$case_name" go
rel="$w/release"
make_release "$rel" v0.2.0
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0
check "succeeds on Linux x86_64" test "$status" -eq 0
check "resolves latest release once" test "$(grep -c '/releases/latest' "$log")" -eq 1
check "downloads mxtp-linux-x86_64" grep -q '/releases/download/v0.2.0/mxtp-linux-x86_64' "$log"
check "all curl calls enforce https/tls1.2" all_curl_https
check "installs executable mxtp binary" test -x "$home/.local/bin/mxtp"
check "installed binary matches target" grep -q '# prebuilt mxtp-linux-x86_64' "$home/.local/bin/mxtp"
check "leaves no temp files in install dir" bash -c "test -z \"\$(ls -A '$home/.local/bin' | grep -v '^mxtp\$')\""
check "prints PATH note when install dir not in PATH" says "is not on your PATH"
check "prints Linux hub init next step" says "mxtp hub init"
check "prints Linux pair next step" says "mxtp pair <hub-url> <code>"

case_name=site-install-linux-amd64-alias
world "$case_name" go
rel="$w/release"
make_release "$rel" v0.2.0
run_site_install STUB_OS=Linux STUB_ARCH=amd64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0
check "maps amd64 to x86_64" test "$status" -eq 0
check "installed binary is linux x86_64" grep -q '# prebuilt mxtp-linux-x86_64' "$home/.local/bin/mxtp"

case_name=site-install-linux-aarch64
world "$case_name" go
rel="$w/release"
make_release "$rel" v0.2.0
run_site_install STUB_OS=Linux STUB_ARCH=aarch64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0
check "succeeds on Linux aarch64" test "$status" -eq 0
check "installed binary is linux aarch64" grep -q '# prebuilt mxtp-linux-aarch64' "$home/.local/bin/mxtp"

case_name=site-install-macos-arm64
world "$case_name" go
rel="$w/release"
make_release "$rel"
run_site_install STUB_OS=Darwin STUB_ARCH=arm64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.1.0
check "maps Darwin/arm64 to macos-aarch64" test "$status" -eq 0
check "installed binary is macos aarch64" grep -q '# prebuilt mxtp-macos-aarch64' "$home/.local/bin/mxtp"
check "gracefully skips Mixtape.app on older release" says "does not include Mixtape.app"
check "does not create Mixtape.app on older release" test ! -e "$home/Applications/Mixtape.app"
check "prints macOS hub init next step" says "mxtp hub init"
check "prints macOS pair next step" says "mxtp pair <hub-url> <code>"

case_name=site-install-macos-x86_64
world "$case_name" go
rel="$w/release"
make_release "$rel"
run_site_install STUB_OS=Darwin STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.1.0
check "maps Darwin/x86_64 to macos-x86_64" test "$status" -eq 0
check "installed binary is macos x86_64" grep -q '# prebuilt mxtp-macos-x86_64' "$home/.local/bin/mxtp"

case_name=site-install-macos-app-arm64
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
run_site_install STUB_OS=Darwin STUB_ARCH=arm64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0
check "succeeds installing mxtp and Mixtape.app on macOS arm64" test "$status" -eq 0
check "all curl calls enforce https/tls1.2" all_curl_https
check "installed mxtp is macos aarch64" grep -q '# prebuilt mxtp-macos-aarch64' "$home/.local/bin/mxtp"
check "installed Mixtape.app executable" test -x "$home/Applications/Mixtape.app/Contents/MacOS/mixtape-desktop"
check "installed Mixtape.app UI companion executable" test -x "$home/Applications/Mixtape.app/Contents/MacOS/mixtape-desktop-ui"
check "Mixtape.app binary matches arm64" grep -q '# prebuilt mixtape-desktop-macos-aarch64' "$home/Applications/Mixtape.app/Contents/MacOS/mixtape-desktop"
check "Mixtape.app UI companion matches arm64" grep -q '# prebuilt mixtape-desktop-ui-macos-aarch64' "$home/Applications/Mixtape.app/Contents/MacOS/mixtape-desktop-ui"
check "Mixtape.app Info.plist installed" grep -q 'dev.mxtp.desktop' "$home/Applications/Mixtape.app/Contents/Info.plist"
check "Mixtape.app icon installed" test -f "$home/Applications/Mixtape.app/Contents/Resources/icon.icns"
check "no leftover temp entries in Applications" bash -c "test -z \"\$(ls -A '$home/Applications' | grep -v '^Mixtape\.app\$')\""
check "prints open -a Mixtape next step" says "open -a Mixtape"
check "prints macOS hub init next step" says "mxtp hub init"
check "prints macOS pair next step" says "mxtp pair <hub-url> <code>"

case_name=site-install-macos-app-replace-custom-dir
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
custom_apps="$w/custom-apps"
mkdir -p "$custom_apps/Mixtape.app/Contents/MacOS"
printf 'old-app\n' >"$custom_apps/Mixtape.app/Contents/MacOS/mixtape-desktop"
run_site_install STUB_OS=Darwin STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 MIXTAPE_APP_DIR="$custom_apps/"
check "replaces existing Mixtape.app in custom MIXTAPE_APP_DIR" test "$status" -eq 0
check "replaced binary is new x86_64 build" grep -q '# prebuilt mixtape-desktop-macos-x86_64' "$custom_apps/Mixtape.app/Contents/MacOS/mixtape-desktop"
check "no leftover temp or backup entries" bash -c "test -z \"\$(ls -A '$custom_apps' | grep -v '^Mixtape\.app\$')\""

case_name=site-install-macos-cli-only
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
run_site_install STUB_OS=Darwin STUB_ARCH=arm64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 MIXTAPE_CLI_ONLY=1
check "succeeds with MIXTAPE_CLI_ONLY=1" test "$status" -eq 0
check "installs mxtp" test -x "$home/.local/bin/mxtp"
check "does not download Mixtape.app archive" bash -c "! grep -q 'Mixtape-macos-' '$log'"
check "does not install Mixtape.app" test ! -e "$home/Applications/Mixtape.app"

case_name=site-install-macos-app-bad-checksum
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
printf 'tampered\n' >>"$rel/Mixtape-macos-aarch64.app.tar.gz"
run_site_install STUB_OS=Darwin STUB_ARCH=arm64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0
check "exits non-zero on Mixtape.app checksum mismatch" failed
check "reports checksum mismatch" says "Checksum mismatch for Mixtape-macos-aarch64.app.tar.gz"
check "installs neither mxtp nor Mixtape.app" test ! -e "$home/.local/bin/mxtp" -a ! -e "$home/Applications/Mixtape.app"

case_name=site-install-macos-app-traversal-rejected
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
evil_stage="$w/evil-stage"
mkdir -p "$evil_stage/Mixtape.app/Contents"
printf 'pwn\n' >"$evil_stage/escape.txt"
tar -P -C "$evil_stage" -czf "$rel/Mixtape-macos-aarch64.app.tar.gz" Mixtape.app/Contents/../../escape.txt
resign_desktop_release "$rel" v0.2.0
run_site_install STUB_OS=Darwin STUB_ARCH=arm64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0
check "rejects tar with .. traversal" failed
check "reports unsafe archive" says "Refusing to extract unsafe archive"
check "installs nothing on traversal attempt" test ! -e "$home/.local/bin/mxtp" -a ! -e "$home/Applications/Mixtape.app"

case_name=site-install-macos-app-symlink-rejected
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
sym_stage="$w/sym-stage"
mkdir -p "$sym_stage/Mixtape.app/Contents/MacOS"
printf '#!/bin/sh\n' >"$sym_stage/Mixtape.app/Contents/MacOS/mixtape-desktop"
ln -s /etc/passwd "$sym_stage/Mixtape.app/Contents/leak"
tar -C "$sym_stage" -czf "$rel/Mixtape-macos-aarch64.app.tar.gz" Mixtape.app
resign_desktop_release "$rel" v0.2.0
run_site_install STUB_OS=Darwin STUB_ARCH=arm64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0
check "rejects tar containing symlinks before extraction" failed
check "reports unsafe archive refusal" says "Refusing to extract unsafe archive"
check "installs nothing on symlink archive" test ! -e "$home/.local/bin/mxtp" -a ! -e "$home/Applications/Mixtape.app"

case_name=site-install-macos-app-symlink-before-file-rejected
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
escape_dir="$w/escape-target"
mkdir -p "$escape_dir"
s1="$w/sym-order-1"
s2="$w/sym-order-2"
mkdir -p "$s1/Mixtape.app/Contents" "$s2/Mixtape.app/Contents/out"
ln -s "$escape_dir" "$s1/Mixtape.app/Contents/out"
printf 'pwned\n' >"$s2/Mixtape.app/Contents/out/pwned"
tar -C "$s1" -cf "$w/sym-order.tar" Mixtape.app/Contents/out
tar -C "$s2" -rf "$w/sym-order.tar" Mixtape.app/Contents/out/pwned
gzip -n -c "$w/sym-order.tar" >"$rel/Mixtape-macos-aarch64.app.tar.gz"
resign_desktop_release "$rel" v0.2.0
run_site_install STUB_OS=Darwin STUB_ARCH=arm64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0
check "rejects symlink-before-file tar before extraction" failed
check "reports unsafe archive on symlink-before-file" says "Refusing to extract unsafe archive"
check "did not write through symlink before rejection" test ! -e "$escape_dir/pwned"
check "installs nothing on symlink-before-file archive" test ! -e "$home/.local/bin/mxtp" -a ! -e "$home/Applications/Mixtape.app"

case_name=site-install-macos-app-hardlink-rejected
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
hl_stage="$w/hl-stage"
mkdir -p "$hl_stage/Mixtape.app/Contents/MacOS"
printf '#!/bin/sh\n' >"$hl_stage/Mixtape.app/Contents/MacOS/mixtape-desktop"
ln "$hl_stage/Mixtape.app/Contents/MacOS/mixtape-desktop" "$hl_stage/Mixtape.app/Contents/MacOS/hardlink"
tar -C "$hl_stage" -czf "$rel/Mixtape-macos-aarch64.app.tar.gz" Mixtape.app
resign_desktop_release "$rel" v0.2.0
run_site_install STUB_OS=Darwin STUB_ARCH=arm64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0
check "rejects tar containing hardlinks before extraction" failed
check "reports unsafe archive on hardlink" says "Refusing to extract unsafe archive"
check "installs nothing on hardlink archive" test ! -e "$home/.local/bin/mxtp" -a ! -e "$home/Applications/Mixtape.app"

case_name=site-install-macos-app-rollback-on-replace-failure
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
custom_apps="$w/custom-apps"
mkdir -p "$custom_apps/Mixtape.app/Contents/MacOS"
printf 'old-app\n' >"$custom_apps/Mixtape.app/Contents/MacOS/mixtape-desktop"
real_mv="$(command -v mv)"
stub mv 'if [[ "$1" == */.Mixtape.app.tmp.* && "$2" == */Mixtape.app ]]; then
  echo "mv: simulated replace failure" >&2
  exit 1
fi
exec '"$real_mv"' "$@"'
run_site_install STUB_OS=Darwin STUB_ARCH=arm64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 MIXTAPE_APP_DIR="$custom_apps"
check "exits non-zero when replacing Mixtape.app fails" failed
check "reports previous version restored" says "restored previous version"
check "restored previous Mixtape.app intact" grep -q '^old-app$' "$custom_apps/Mixtape.app/Contents/MacOS/mixtape-desktop"
check "no leftover temp or backup entries after rollback" bash -c "test -z \"\$(ls -A '$custom_apps' | grep -v '^Mixtape\.app\$')\""

case_name=site-install-macos-app-preserve-backup-on-restore-failure
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
custom_apps="$w/custom-apps"
mkdir -p "$custom_apps/Mixtape.app/Contents/MacOS"
printf 'old-app\n' >"$custom_apps/Mixtape.app/Contents/MacOS/mixtape-desktop"
real_mv="$(command -v mv)"
stub mv 'if [[ "$1" == */.Mixtape.app.tmp.* && "$2" == */Mixtape.app ]]; then
  echo "mv: simulated replace failure" >&2
  exit 1
fi
if [[ "$1" == */.Mixtape.app.old.*/Mixtape.app && "$2" == */Mixtape.app ]]; then
  echo "mv: simulated restore failure" >&2
  exit 1
fi
exec '"$real_mv"' "$@"'
run_site_install STUB_OS=Darwin STUB_ARCH=arm64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 MIXTAPE_APP_DIR="$custom_apps"
check "exits non-zero when both replace and restore fail" failed
check "prints preserved backup location" says "Previous Mixtape.app preserved at"
preserved_old="$(find "$custom_apps" -maxdepth 1 -name '.Mixtape.app.old.*' | head -n 1)"
check "backup directory preserved on disk" test -n "$preserved_old" -a -f "$preserved_old/Mixtape.app/Contents/MacOS/mixtape-desktop"
check "preserved backup still contains previous Mixtape.app" grep -q '^old-app$' "$preserved_old/Mixtape.app/Contents/MacOS/mixtape-desktop"
check "staging directory cleaned up" bash -c "test -z \"\$(find '$custom_apps' -maxdepth 1 -name '.Mixtape.app.tmp.*')\""

case_name=site-install-linux-headless-skips-desktop
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0
check "succeeds on headless Linux" test "$status" -eq 0
check "installs mxtp" test -x "$home/.local/bin/mxtp"
check "does not download Linux desktop archive when headless" bash -c "! grep -q 'mixtape-desktop-linux-' '$log'"
check "does not install mixtape-desktop when headless" test ! -e "$home/.local/bin/mixtape-desktop"

case_name=site-install-linux-x11-desktop
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 DISPLAY=:0
check "succeeds on X11 Linux desktop" test "$status" -eq 0
check "all curl calls enforce https/tls1.2" all_curl_https
check "installs mxtp" grep -q '# prebuilt mxtp-linux-x86_64' "$home/.local/bin/mxtp"
check "installs mixtape-desktop" grep -q '# prebuilt mixtape-desktop-linux-x86_64' "$home/.local/bin/mixtape-desktop"
check "installs mixtape-desktop-ui" grep -q '# prebuilt mixtape-desktop-ui-linux-x86_64' "$home/.local/bin/mixtape-desktop-ui"
check "mixtape-desktop-ui is executable" test -x "$home/.local/bin/mixtape-desktop-ui"
check "installs mixtape-passkey-helper" grep -q '# prebuilt mixtape-passkey-helper-linux-x86_64' "$home/.local/bin/mixtape-passkey-helper"
check "installs desktop entry with quoted full Exec path" grep -qF "Exec=\"$home/.local/bin/mixtape-desktop\" %u" "$home/.local/share/applications/mixtape.desktop"
check "installs desktop icon" test -f "$home/.local/share/icons/hicolor/512x512/apps/mixtape.png"

case_name=site-install-linux-desktop-cleans-legacy-and-hub-duplicates
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
mkdir -p "$home/.local/share/applications" "$home/.local/share/icons/hicolor/512x512/apps"
cat >"$home/.local/share/applications/mixtape-desktop.desktop" <<'EOF'
[Desktop Entry]
Type=Application
Name=Mixtape
Exec="/home/tester/.local/bin/mixtape-desktop" %u
Icon=mixtape-desktop
EOF
cat >"$home/.local/share/applications/Mixtape.desktop" <<'EOF'
[Desktop Entry]
Version=1.0
Name=Mixtape
Comment=Mixtape
Exec=omarchy-launch-webapp "https://hub.example.ts.net:7443/"
Terminal=false
Type=Application
Icon=/home/tester/.local/share/applications/icons/Mixtape.png
StartupNotify=true
EOF
printf 'OLD-ICON\n' >"$home/.local/share/icons/hicolor/512x512/apps/mixtape-desktop.png"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 DISPLAY=:0
check "succeeds while cleaning legacy and hub duplicate entries" test "$status" -eq 0
check "keeps canonical mixtape.desktop" test -f "$home/.local/share/applications/mixtape.desktop"
check "keeps canonical mixtape.png" test -f "$home/.local/share/icons/hicolor/512x512/apps/mixtape.png"
check "removes legacy mixtape-desktop.desktop" test ! -e "$home/.local/share/applications/mixtape-desktop.desktop"
check "removes legacy mixtape-desktop.png" test ! -e "$home/.local/share/icons/hicolor/512x512/apps/mixtape-desktop.png"
check "removes hub-generated Mixtape.desktop" test ! -e "$home/.local/share/applications/Mixtape.desktop"

case_name=site-install-linux-desktop-preserves-symlinks-and-custom-entries
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
mkdir -p "$home/.local/share/applications" "$home/.local/share/icons/hicolor/512x512/apps" "$w/symlink-targets"
cat >"$w/symlink-targets/legacy.desktop" <<'EOF'
[Desktop Entry]
Type=Application
Name=Mixtape
Exec="/home/tester/.local/bin/mixtape-desktop" %u
EOF
printf 'TARGET-ICON\n' >"$w/symlink-targets/legacy.png"
ln -s "$w/symlink-targets/legacy.desktop" "$home/.local/share/applications/mixtape-desktop.desktop"
ln -s "$w/symlink-targets/legacy.png" "$home/.local/share/icons/hicolor/512x512/apps/mixtape-desktop.png"
cat >"$home/.local/share/applications/Mixtape.desktop" <<'EOF'
[Desktop Entry]
Type=Application
Name=Mixtape
Comment=My custom music app
Exec=/usr/local/bin/custom-mixtape-player
Icon=custom-mixtape
EOF
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 DISPLAY=:0
check "succeeds without touching symlinks or custom entries" test "$status" -eq 0
check "preserves symlinked mixtape-desktop.desktop" test -L "$home/.local/share/applications/mixtape-desktop.desktop"
check "preserves symlinked mixtape-desktop.png" test -L "$home/.local/share/icons/hicolor/512x512/apps/mixtape-desktop.png"
check "preserves unrelated custom Mixtape.desktop" grep -qF "Exec=/usr/local/bin/custom-mixtape-player" "$home/.local/share/applications/Mixtape.desktop"

case_name=site-install-linux-desktop-spaces-in-path
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
spaced_dir="$w/my apps/a\\b \$c 100%"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 DISPLAY=:0 MIXTAPE_INSTALL_DIR="$spaced_dir"
check "succeeds with spaces and special chars in MIXTAPE_INSTALL_DIR" test "$status" -eq 0
check "installs mixtape-desktop into spaced dir" test -x "$spaced_dir/mixtape-desktop"
check "installs mixtape-desktop-ui into spaced dir" test -x "$spaced_dir/mixtape-desktop-ui"
expected_exec="Exec=\"$w/my apps/a\\\\\\\\b \\\\\$c 100%%/mixtape-desktop\" %u"
check "quotes and escapes Exec= per Freedesktop spec" grep -qF -- "$expected_exec" "$home/.local/share/applications/mixtape.desktop"
if command -v desktop-file-validate >/dev/null 2>&1; then
  check "generated .desktop passes desktop-file-validate" desktop-file-validate "$home/.local/share/applications/mixtape.desktop"
fi

case_name=site-install-linux-desktop-umask-0002
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
old_umask="$(umask)"
umask 0002
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 DISPLAY=:0
umask "$old_umask"
check "succeeds under umask 0002" test "$status" -eq 0
dir_mode="$(stat -c '%a' "$home/.local/bin")"
helper_mode="$(stat -c '%a' "$home/.local/bin/mixtape-passkey-helper")"
check "fresh install dir has no group/world write bits under umask 0002" test $(( 8#$dir_mode & 022 )) -eq 0
check "passkey helper mode is 755 under umask 0002" test "$helper_mode" = "755"

case_name=site-install-linux-wayland-desktop-aarch64
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
run_site_install STUB_OS=Linux STUB_ARCH=aarch64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 WAYLAND_DISPLAY=wayland-1
check "succeeds on Wayland Linux aarch64" test "$status" -eq 0
check "installs mixtape-desktop aarch64" grep -q '# prebuilt mixtape-desktop-linux-aarch64' "$home/.local/bin/mixtape-desktop"
check "installs mixtape-desktop-ui aarch64" grep -q '# prebuilt mixtape-desktop-ui-linux-aarch64' "$home/.local/bin/mixtape-desktop-ui"

case_name=site-install-linux-desktop-cli-only
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 DISPLAY=:0 MIXTAPE_CLI_ONLY=1
check "succeeds on Linux desktop with MIXTAPE_CLI_ONLY=1" test "$status" -eq 0
check "installs mxtp" test -x "$home/.local/bin/mxtp"
check "skips Linux desktop download when MIXTAPE_CLI_ONLY=1" bash -c "! grep -q 'mixtape-desktop-linux-' '$log'"
check "does not install mixtape-desktop" test ! -e "$home/.local/bin/mixtape-desktop" -a ! -e "$home/.local/bin/mixtape-desktop-ui"

case_name=site-install-linux-desktop-bad-checksum
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
printf 'tampered\n' >>"$rel/mixtape-desktop-linux-x86_64.tar.gz"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 DISPLAY=:0
check "exits non-zero on Linux desktop checksum mismatch" failed
check "reports checksum mismatch" says "Checksum mismatch for mixtape-desktop-linux-x86_64.tar.gz"
check "installs nothing on Linux desktop checksum mismatch" test ! -e "$home/.local/bin/mxtp" -a ! -e "$home/.local/bin/mixtape-desktop" -a ! -e "$home/.local/bin/mixtape-desktop-ui"

case_name=site-install-linux-desktop-missing-ui-rejected
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
mkdir -p "$home/.local/bin"
printf '#!/bin/sh\necho keep-desktop\n' >"$home/.local/bin/mixtape-desktop"
printf '#!/bin/sh\necho keep-ui\n' >"$home/.local/bin/mixtape-desktop-ui"
chmod 755 "$home/.local/bin/mixtape-desktop" "$home/.local/bin/mixtape-desktop-ui"
leg_stage="$w/legacy-lin"
mkdir -p "$leg_stage"
printf '#!/bin/sh\necho legacy-v014\n' >"$leg_stage/mixtape-desktop"
chmod 755 "$leg_stage/mixtape-desktop"
tar -C "$leg_stage" -czf "$rel/mixtape-desktop-linux-x86_64.tar.gz" mixtape-desktop
resign_desktop_release "$rel" v0.1.4
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.1.4 DISPLAY=:0
check "rejects legacy Linux archive missing mixtape-desktop-ui" failed
check "reports missing required UI companion binary" says "missing the required UI companion binary (mixtape-desktop-ui)"
check "leaves existing mixtape-desktop untouched" grep -q '^echo keep-desktop$' "$home/.local/bin/mixtape-desktop"
check "leaves existing mixtape-desktop-ui untouched" grep -q '^echo keep-ui$' "$home/.local/bin/mixtape-desktop-ui"
check "does not install mxtp when desktop archive is rejected" test ! -e "$home/.local/bin/mxtp"

case_name=site-install-linux-desktop-empty-ui-rejected
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
empty_stage="$w/empty-ui-lin"
mkdir -p "$empty_stage"
printf '#!/bin/sh\necho desktop\n' >"$empty_stage/mixtape-desktop"
: >"$empty_stage/mixtape-desktop-ui"
chmod 755 "$empty_stage/mixtape-desktop" "$empty_stage/mixtape-desktop-ui"
tar -C "$empty_stage" -czf "$rel/mixtape-desktop-linux-x86_64.tar.gz" mixtape-desktop mixtape-desktop-ui
resign_desktop_release "$rel" v0.2.0
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 DISPLAY=:0
check "rejects Linux archive with empty mixtape-desktop-ui" failed
check "reports missing required UI companion binary for empty file" says "missing the required UI companion binary (mixtape-desktop-ui)"
check "installs nothing on empty mixtape-desktop-ui" test ! -e "$home/.local/bin/mxtp" -a ! -e "$home/.local/bin/mixtape-desktop" -a ! -e "$home/.local/bin/mixtape-desktop-ui"

case_name=site-install-linux-desktop-symlink-ui-rejected
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
sym_lin="$w/sym-ui-lin"
mkdir -p "$sym_lin"
printf '#!/bin/sh\necho desktop\n' >"$sym_lin/mixtape-desktop"
ln -s /etc/passwd "$sym_lin/mixtape-desktop-ui"
tar -C "$sym_lin" -czf "$rel/mixtape-desktop-linux-x86_64.tar.gz" mixtape-desktop mixtape-desktop-ui
resign_desktop_release "$rel" v0.2.0
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 DISPLAY=:0
check "rejects Linux archive with symlinked mixtape-desktop-ui" failed
check "reports unsafe archive refusal for symlinked mixtape-desktop-ui" says "Refusing to extract unsafe archive"
check "installs nothing on symlinked mixtape-desktop-ui" test ! -e "$home/.local/bin/mxtp" -a ! -e "$home/.local/bin/mixtape-desktop" -a ! -e "$home/.local/bin/mixtape-desktop-ui"

case_name=site-install-linux-desktop-traversal-ui-rejected
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
trav_lin="$w/trav-ui-lin"
mkdir -p "$trav_lin/sub"
printf '#!/bin/sh\necho evil\n' >"$trav_lin/mixtape-desktop-ui"
tar -P -C "$trav_lin/sub" -czf "$rel/mixtape-desktop-linux-x86_64.tar.gz" ../mixtape-desktop-ui
resign_desktop_release "$rel" v0.2.0
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 DISPLAY=:0
check "rejects Linux archive with traversal mixtape-desktop-ui" failed
check "reports unsafe archive refusal for traversal mixtape-desktop-ui" says "Refusing to extract unsafe archive"
check "installs nothing on traversal mixtape-desktop-ui" test ! -e "$home/.local/bin/mxtp" -a ! -e "$home/.local/bin/mixtape-desktop" -a ! -e "$home/.local/bin/mixtape-desktop-ui"

case_name=site-install-macos-app-missing-ui-rejected
world "$case_name" go
rel="$w/release"
make_release_with_desktop "$rel"
mkdir -p "$home/Applications/Mixtape.app/Contents/MacOS"
printf 'keep-mac-desktop\n' >"$home/Applications/Mixtape.app/Contents/MacOS/mixtape-desktop"
printf 'keep-mac-ui\n' >"$home/Applications/Mixtape.app/Contents/MacOS/mixtape-desktop-ui"
leg_mac="$w/legacy-mac"
mkdir -p "$leg_mac/Mixtape.app/Contents/MacOS"
printf '#!/bin/sh\necho legacy-mac-v014\n' >"$leg_mac/Mixtape.app/Contents/MacOS/mixtape-desktop"
chmod 755 "$leg_mac/Mixtape.app/Contents/MacOS/mixtape-desktop"
tar -C "$leg_mac" -czf "$rel/Mixtape-macos-aarch64.app.tar.gz" Mixtape.app
resign_desktop_release "$rel" v0.1.4
run_site_install STUB_OS=Darwin STUB_ARCH=arm64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.1.4
check "rejects legacy macOS archive missing mixtape-desktop-ui" failed
check "reports missing macOS UI companion binary" says "missing the required UI companion binary (Mixtape.app/Contents/MacOS/mixtape-desktop-ui)"
check "leaves existing Mixtape.app desktop binary untouched" grep -q '^keep-mac-desktop$' "$home/Applications/Mixtape.app/Contents/MacOS/mixtape-desktop"
check "leaves existing Mixtape.app UI companion untouched" grep -q '^keep-mac-ui$' "$home/Applications/Mixtape.app/Contents/MacOS/mixtape-desktop-ui"
check "does not install mxtp when macOS desktop archive is rejected" test ! -e "$home/.local/bin/mxtp"

case_name=site-install-custom-dir-on-path
world "$case_name" go
rel="$w/release"
make_release "$rel" v0.2.0
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 MIXTAPE_INSTALL_DIR="$bin/"
check "succeeds with custom MIXTAPE_INSTALL_DIR" test "$status" -eq 0
check "installs to custom dir" test -x "$bin/mxtp"
check "omits PATH note when install dir is already on PATH" not says "is not on your PATH"

case_name=site-install-custom-https-url
world "$case_name" go
rel="$w/release"
make_release "$rel"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" MIXTAPE_RELEASE_URL="https://mirror.example/rel/"
check "succeeds with custom https MIXTAPE_RELEASE_URL" test "$status" -eq 0
check "skips /releases/latest redirect" bash -c "! grep -q '/releases/latest' '$log'"
check "fetches from custom https base" grep -q 'https://mirror.example/rel/SHA256SUMS' "$log"
check "all curl calls enforce https/tls1.2" all_curl_https
check "installs binary" grep -q '# prebuilt mxtp-linux-x86_64' "$home/.local/bin/mxtp"

case_name=site-install-non-https-url
world "$case_name" go
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 MIXTAPE_RELEASE_URL="http://example.com/rel"
check "exits non-zero" failed
check "refuses non-https URL" says "must start with https://"
check "did not curl" bash -c "! grep -q '^curl' '$log'"
check "nothing installed" test ! -e "$home/.local/bin/mxtp"

case_name=site-install-bad-checksum
world "$case_name" go
rel="$w/release"
make_release "$rel"
printf 'tampered\n' >>"$rel/mxtp-linux-x86_64"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel"
check "exits non-zero on checksum mismatch" failed
check "reports checksum mismatch" says "Checksum mismatch"
check "refuses install" test ! -e "$home/.local/bin/mxtp"

case_name=site-install-missing-checksum-entry
world "$case_name" go
rel="$w/release"
make_release "$rel"
grep -v 'mxtp-linux-x86_64' "$rel/SHA256SUMS" >"$rel/SHA256SUMS.new"
mv "$rel/SHA256SUMS.new" "$rel/SHA256SUMS"
sign_sums "$rel"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel"
check "exits non-zero on missing SHA256SUMS entry" failed
check "reports missing entry" says "SHA256SUMS has no entry for mxtp-linux-x86_64"
check "refuses install" test ! -e "$home/.local/bin/mxtp"

case_name=site-install-malformed-checksum
world "$case_name" go
rel="$w/release"
make_release "$rel"
printf '# mixtape-release: v0.1.0\nnot-a-valid-sha256  mxtp-linux-x86_64\n' >"$rel/SHA256SUMS"
sign_sums "$rel"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel"
check "exits non-zero on malformed checksum" failed
check "reports missing valid entry" says "SHA256SUMS has no entry for mxtp-linux-x86_64"
check "refuses install" test ! -e "$home/.local/bin/mxtp"

case_name=site-install-windows-unsupported
world "$case_name" go
run_site_install STUB_OS=MINGW64_NT-10.0 STUB_ARCH=x86_64
check "exits non-zero on native Windows" failed
check "points Windows users to WSL 2" says "WSL 2"
check "did not curl" bash -c "! grep -q '^curl' '$log'"

case_name=site-install-unsupported-arch
world "$case_name" go
run_site_install STUB_OS=Linux STUB_ARCH=armv7l
check "exits non-zero on unsupported arch" failed
check "reports unsupported architecture" says "Unsupported CPU architecture: armv7l"
check "did not curl" bash -c "! grep -q '^curl' '$log'"

case_name=site-install-shasum-fallback
world "$case_name" go sha256sum
stub shasum '[[ "$1" == -a && "$2" == 256 && "$3" == -c ]] || exit 2; exec '"$(command -v sha256sum)"' -c "$4"'
rel="$w/release"
make_release "$rel" v0.2.0
run_site_install STUB_OS=Darwin STUB_ARCH=arm64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0
check "succeeds with shasum fallback when sha256sum is absent" test "$status" -eq 0
check "installed binary via shasum" grep -q '# prebuilt mxtp-macos-aarch64' "$home/.local/bin/mxtp"

case_name=site-install-atomic-replace
world "$case_name" go
mkdir -p "$home/.local/bin"
printf '#!/bin/sh\necho old\n' >"$home/.local/bin/mxtp"
chmod 755 "$home/.local/bin/mxtp"
rel="$w/release"
make_release "$rel" v0.2.0
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0
check "replaces existing mxtp atomically" test "$status" -eq 0
check "new binary content in place" grep -q '# prebuilt mxtp-linux-x86_64' "$home/.local/bin/mxtp"
check "no leftover temp files" bash -c "test -z \"\$(ls -A '$home/.local/bin' | grep -v '^mxtp\$')\""

# --- Public release Ed25519 SSHSIG verification across all 3 installers --------------

case_name=sig-backup-key-install-sh
world "$case_name" go
rel="$w/release"
make_release "$rel" v0.2.3 "$test_backup_key"
run_install STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3 -- --download
check "deploy/install.sh accepts backup-2026 signature" test "$status" -eq 0
check "installs mxtp with backup signature" test -x "$home/.local/bin/mxtp"

case_name=sig-backup-key-get-sh
world "$case_name" go
rel="$w/release"
make_release "$rel" v0.2.3 "$test_backup_key"
run_get STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3
check "deploy/get.sh accepts backup-2026 signature" test "$status" -eq 0
check "installs hub with backup signature" test -x "$home/.local/bin/mxtp"

case_name=sig-backup-key-site-install
world "$case_name" go
rel="$w/release"
make_release "$rel" v0.2.3 "$test_backup_key"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3
check "site/public/install.sh accepts backup-2026 signature" test "$status" -eq 0
check "installs mxtp with backup signature" test -x "$home/.local/bin/mxtp"

case_name=sig-missing-all-installers
world "$case_name" go
rel="$w/release"
make_release "$rel" v0.2.3
rm -f "$rel/SHA256SUMS.sig"
run_install STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3 -- --download
check "deploy/install.sh fails closed on missing SHA256SUMS.sig" failed
check "deploy/install.sh reports missing SHA256SUMS.sig" says "SHA256SUMS.sig"
check "deploy/install.sh installs nothing" test ! -e "$home/.local/bin/mxtp"
run_get STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3
check "deploy/get.sh fails closed on missing SHA256SUMS.sig" failed
check "deploy/get.sh reports missing SHA256SUMS.sig" says "SHA256SUMS.sig"
check "deploy/get.sh installs nothing" test ! -e "$home/.local/bin/mxtp"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3
check "site/public/install.sh fails closed on missing SHA256SUMS.sig" failed
check "site/public/install.sh reports missing SHA256SUMS.sig" says "SHA256SUMS.sig"
check "site/public/install.sh installs nothing" test ! -e "$home/.local/bin/mxtp"

case_name=sig-tampered-sums-all-installers
world "$case_name" go
rel="$w/release"
make_release "$rel" v0.2.3
printf '# tampered\n' >>"$rel/SHA256SUMS"
run_install STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3 -- --download
check "deploy/install.sh rejects tampered SHA256SUMS" failed
check "deploy/install.sh reports signature failure" says "Release signature verification failed"
check "deploy/install.sh installs nothing" test ! -e "$home/.local/bin/mxtp"
run_get STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3
check "deploy/get.sh rejects tampered SHA256SUMS" failed
check "deploy/get.sh reports signature failure" says "Release signature verification failed"
check "deploy/get.sh installs nothing" test ! -e "$home/.local/bin/mxtp"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3
check "site/public/install.sh rejects tampered SHA256SUMS" failed
check "site/public/install.sh reports signature failure" says "Release signature verification failed"
check "site/public/install.sh installs nothing" test ! -e "$home/.local/bin/mxtp"

case_name=sig-wrong-tag-all-installers
world "$case_name" go
rel="$w/release"
make_release "$rel" v0.1.0
run_install STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3 -- --download
check "deploy/install.sh rejects wrong release tag" failed
check "deploy/install.sh reports tag mismatch" says "is for release v0.1.0, not expected v0.2.3"
check "deploy/install.sh installs nothing" test ! -e "$home/.local/bin/mxtp"
run_get STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3
check "deploy/get.sh rejects wrong release tag" failed
check "deploy/get.sh reports tag mismatch" says "is for release v0.1.0, not expected v0.2.3"
check "deploy/get.sh installs nothing" test ! -e "$home/.local/bin/mxtp"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3
check "site/public/install.sh rejects wrong release tag" failed
check "site/public/install.sh reports tag mismatch" says "is for release v0.1.0, not expected v0.2.3"
check "site/public/install.sh installs nothing" test ! -e "$home/.local/bin/mxtp"

case_name=sig-untrusted-key-all-installers
world "$case_name" go
rel="$w/release"
make_release "$rel" v0.2.3 "$test_untrusted_key"
run_install STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3 -- --download
check "deploy/install.sh rejects untrusted key" failed
check "deploy/install.sh reports signature failure" says "Release signature verification failed"
check "deploy/install.sh installs nothing" test ! -e "$home/.local/bin/mxtp"
run_get STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3
check "deploy/get.sh rejects untrusted key" failed
check "deploy/get.sh reports signature failure" says "Release signature verification failed"
check "deploy/get.sh installs nothing" test ! -e "$home/.local/bin/mxtp"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3
check "site/public/install.sh rejects untrusted key" failed
check "site/public/install.sh reports signature failure" says "Release signature verification failed"
check "site/public/install.sh installs nothing" test ! -e "$home/.local/bin/mxtp"

case_name=sig-prod-scripts-reject-ephemeral-key
world "$case_name" go
rel="$w/release"
make_release "$rel" v0.2.3 "$test_primary_key"
status=0
out="$(env -i HOME="$home" PATH="$bin" USER=tester STUB_LOG="$log" \
  STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3 \
  sh "$repo/site/public/install.sh" </dev/null 2>&1)" || status=$?
check "production site/public/install.sh rejects non-owner key" failed
check "production site/public/install.sh reports signature failure" says "Release signature verification failed"
status=0
out="$(env -i HOME="$home" PATH="$bin" USER=tester STUB_LOG="$log" \
  XDG_STATE_HOME="$w/state" XDG_RUNTIME_DIR="$w/run" XDG_CONFIG_HOME="$home/.config" \
  STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3 \
  sh "$repo/deploy/get.sh" https://hub.example.ts.net:7443 </dev/null 2>&1)" || status=$?
check "production deploy/get.sh rejects non-owner key" failed
check "production deploy/get.sh reports signature failure" says "Release signature verification failed"
status=0
out="$(env -i HOME="$home" PATH="$bin" USER=tester STUB_LOG="$log" \
  XDG_STATE_HOME="$w/state" XDG_RUNTIME_DIR="$w/run" XDG_CONFIG_HOME="$home/.config" \
  STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3 \
  bash "$repo/deploy/install.sh" --download https://hub.example.ts.net:7443 </dev/null 2>&1)" || status=$?
check "production deploy/install.sh rejects non-owner key" failed
check "production deploy/install.sh reports signature failure" says "Release signature verification failed"

case_name=sig-missing-ssh-keygen-fails-closed
world "$case_name" go ssh-keygen
rel="$w/release"
make_release "$rel" v0.2.3
run_install STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3 -- --download
check "deploy/install.sh fails closed without ssh-keygen" failed
check "deploy/install.sh says ssh-keygen is missing" says "ssh-keygen"
run_get STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3
check "deploy/get.sh fails closed without ssh-keygen" failed
check "deploy/get.sh says ssh-keygen is missing" says "ssh-keygen"
run_site_install STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.3
check "site/public/install.sh fails closed without ssh-keygen" failed
check "site/public/install.sh says ssh-keygen is missing" says "ssh-keygen"

case_name=sign-release-script-e2e
world "$case_name" go
patch_test_script "$repo/scripts/sign-release.sh" "$w/sign-release.sh"
art_dir="$w/artifacts"
mkdir -p "$art_dir"
printf 'bin-a\n' >"$art_dir/mxtp-linux-x86_64"
printf 'bin-b\n' >"$art_dir/mxtp-macos-aarch64"
status=0
out="$("$w/sign-release.sh" v0.2.3 "$art_dir" --key "$test_primary_key" 2>&1)" || status=$?
check "sign-release.sh signs and self-verifies with primary key" test "$status" -eq 0
check "SHA256SUMS starts with # mixtape-release: v0.2.3" test "$(head -n 1 "$art_dir/SHA256SUMS")" = "# mixtape-release: v0.2.3"
check "SHA256SUMS.sig created" test -s "$art_dir/SHA256SUMS.sig"
status=0
out="$("$w/sign-release.sh" --verify-only v0.2.3 "$art_dir" 2>&1)" || status=$?
check "sign-release.sh --verify-only passes" test "$status" -eq 0
status=0
out="$("$w/sign-release.sh" v0.2.3 "$art_dir" --key "$test_backup_key" 2>&1)" || status=$?
check "sign-release.sh re-signs cleanly with backup key (no overwrite hang)" test "$status" -eq 0
status=0
out="$("$w/sign-release.sh" v0.2.3 "$art_dir" --key "$test_untrusted_key" 2>&1)" || status=$?
check "sign-release.sh rejects untrusted key during self-verify" failed

# --- Alternate awk / POSIX sh interpreters (when installed on this machine) ----------

tested_interpreters=("awk=$(command -v awk)" "sh=$(command -v sh)")

if mawk_path="$(command -v mawk 2>/dev/null)"; then
  tested_interpreters+=("mawk=$mawk_path")
  case_name=mawk-get-and-install
  world "$case_name" go
  ln -sf "$mawk_path" "$bin/awk"
  rel="$w/release"
  make_release "$rel"
  run_get STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.1.0
  check "get.sh + install.sh succeed under mawk" test "$status" -eq 0
  check "hub installed under mawk" test -x "$home/.local/bin/mxtp"
  check "all four mxtp builds installed under mawk" test \
    -x "$w/state/mixtape-hub/dist/mxtp-linux-x86_64" \
    -a -x "$w/state/mixtape-hub/dist/mxtp-linux-aarch64" \
    -a -x "$w/state/mixtape-hub/dist/mxtp-macos-x86_64" \
    -a -x "$w/state/mixtape-hub/dist/mxtp-macos-aarch64"
fi

if dash_path="$(command -v dash 2>/dev/null)"; then
  tested_interpreters+=("dash=$dash_path")
  case_name=dash-get-sh
  world "$case_name" go
  ln -sf "$dash_path" "$bin/sh"
  rel="$w/release"
  make_release "$rel"
  run_get --sh "$dash_path" STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.1.0
  check "get.sh succeeds under dash" test "$status" -eq 0
  check "hub installed under dash" test -x "$home/.local/bin/mxtp"

  case_name=dash-site-install
  world "$case_name" go
  ln -sf "$dash_path" "$bin/sh"
  rel="$w/release"
  make_release_with_desktop "$rel"
  run_site_install --sh "$dash_path" STUB_OS=Linux STUB_ARCH=x86_64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0 DISPLAY=:0
  check "site/public/install.sh Linux desktop succeeds under dash" test "$status" -eq 0
  check "mxtp, mixtape-desktop, and mixtape-desktop-ui installed under dash" test -x "$home/.local/bin/mxtp" -a -x "$home/.local/bin/mixtape-desktop" -a -x "$home/.local/bin/mixtape-desktop-ui"

  case_name=dash-site-install-macos-app
  world "$case_name" go
  ln -sf "$dash_path" "$bin/sh"
  rel="$w/release"
  make_release_with_desktop "$rel"
  run_site_install --sh "$dash_path" STUB_OS=Darwin STUB_ARCH=arm64 STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.2.0
  check "site/public/install.sh macOS Mixtape.app succeeds under dash" test "$status" -eq 0
  check "Mixtape.app installed under dash" test -x "$home/Applications/Mixtape.app/Contents/MacOS/mixtape-desktop" -a -x "$home/Applications/Mixtape.app/Contents/MacOS/mixtape-desktop-ui"
fi

if busybox_path="$(command -v busybox 2>/dev/null)"; then
  if "$busybox_path" awk 'BEGIN { exit 0 }' 2>/dev/null; then
    tested_interpreters+=("busybox-awk=$busybox_path")
    case_name=busybox-awk-get-and-install
    world "$case_name" go
    stub awk "exec '$busybox_path' awk \"\$@\""
    rel="$w/release"
    make_release "$rel"
    run_get STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.1.0
    check "get.sh + install.sh succeed under busybox awk" test "$status" -eq 0
    check "hub installed under busybox awk" test -x "$home/.local/bin/mxtp"
  fi
  if "$busybox_path" sh -c 'exit 0' 2>/dev/null; then
    tested_interpreters+=("busybox-sh=$busybox_path")
    case_name=busybox-sh-get
    world "$case_name" go
    rel="$w/release"
    make_release "$rel"
    run_get --sh "$busybox_path sh" STUB_RELEASE_DIR="$rel" STUB_RELEASE_TAG=v0.1.0
    check "get.sh succeeds under busybox sh" test "$status" -eq 0
    check "hub installed under busybox sh" test -x "$home/.local/bin/mxtp"
  fi
fi

echo
echo "Interpreters exercised: ${tested_interpreters[*]}"
if ((failures)); then
  echo "$failures checks failed"
  exit 1
fi
echo "All checks passed."
