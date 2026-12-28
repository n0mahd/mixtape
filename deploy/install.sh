#!/usr/bin/env bash
# Install the Mixtape hub for this user and open the page that creates its first passkey.
#
#   deploy/install.sh [--download | --build] https://<this-machine>.<tailnet>.ts.net:<port>
#
# Linux only. From a git clone (go.mod present), builds from source by default and
# downloads prebuilt binaries only with --download or when the checkout sits on the exact
# tag of the latest GitHub release. Without a source checkout (such as via deploy/get.sh),
# always downloads prebuilt binaries (no Go toolchain needed). Needs git, systemd user
# services, and Tailscale signed in with HTTPS certificates turned on. Checks all of that
# before downloading or building, lists what it will create, and never changes an existing
# hub.toml or knowledge repo.
set -euo pipefail

say() { printf '%s\n' "$*"; }
die() {
  printf '%s\n' "$*" >&2
  exit 1
}

repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"
user="${USER:-$(id -un)}"
releases_latest="https://github.com/n0mahd/mixtape/releases/latest"
release_url=""
release_tag=""
if [[ -n "${MIXTAPE_RELEASE_URL:-}" ]]; then
  [[ "$MIXTAPE_RELEASE_URL" == https://?* ]] ||
    die "MIXTAPE_RELEASE_URL must start with https://. Nothing was installed."
  release_url="${MIXTAPE_RELEASE_URL%/}"
  case "$release_url" in
    */releases/download/*)
      release_tag="${release_url##*/releases/download/}"
      release_tag="${release_tag%%/*}"
      ;;
  esac
fi

tmp=""
cleanup() {
  if [[ -n "$tmp" ]]; then
    rm -rf "$tmp"
  fi
}
trap cleanup EXIT

# --- Checks, before anything is downloaded, built or written -------------------------

[[ "$(uname -s)" == Linux ]] ||
  die "The Mixtape hub runs on Linux only, so it can't be installed on this $(uname -s) machine. (mxtp, the client, also runs on macOS.)"
command -v git >/dev/null ||
  die "git isn't installed. Install it with your package manager and run this again."
command -v tailscale >/dev/null ||
  die "tailscale isn't installed. Install it from https://tailscale.com/download and sign in with 'tailscale up'."
self_ip="$(tailscale ip -4 2>/dev/null | head -1)" || true
[[ -n "$self_ip" ]] ||
  die "Tailscale isn't signed in on this machine. Run 'tailscale up' (or 'sudo tailscale up') and run this again."
{ command -v systemctl >/dev/null && systemctl --user show-environment >/dev/null 2>&1; } ||
  die "systemd user services aren't available here ('systemctl --user' fails). The hub needs them; containers and WSL often lack a user session."

whois="$(tailscale whois "$self_ip" 2>/dev/null)" || true
login="$(awk '/^User:/ { u = 1; next } u && $1 == "Name:" { print $2; exit }' <<<"$whois")"
machine="$(awk '/^Machine:/ { m = 1; next } m && $1 == "Name:" { print $2; exit }' <<<"$whois")"
machine="${machine%.}"

usage() {
  say "usage: $0 [--download|--build] https://<this-machine>.<tailnet>.ts.net:<port>" >&2
  [[ -n "$machine" ]] && say "For this machine that would be, for example: $0 https://$machine:7443" >&2
  exit 2
}

mode="auto"
url=""
while (($#)); do
  case "$1" in
    --download)
      [[ "$mode" == build ]] && die "Pass either --download or --build, not both."
      mode="download"
      ;;
    --build)
      [[ "$mode" == download ]] && die "Pass either --download or --build, not both."
      mode="build"
      ;;
    --)
      shift
      if (($# == 1)) && [[ -z "$url" ]]; then
        url="$1"
      else
        usage
      fi
      break
      ;;
    -*)
      usage
      ;;
    *)
      [[ -z "$url" ]] || usage
      url="$1"
      ;;
  esac
  shift
done

if [[ ! "$url" =~ ^https://[^/]+:[0-9]+$ ]]; then
  usage
fi
port="${url##*:}"
host="${url#https://}"
host="${host%:*}"
if [[ -n "$machine" && "$host" != "$machine" ]]; then
  say "Note: this machine's Tailscale name is $machine, not $host. Passkeys are tied to the address, so check it before you go on."
fi

config="$HOME/.config/mixtape/hub.toml"
unit="$HOME/.config/systemd/user/mixtape-hub.service"
bin="$HOME/.local/bin/mxtp"
state="${XDG_STATE_HOME:-$HOME/.local/state}/mixtape-hub"

# A plain `key = "value"` from the existing hub.toml, with ~/ expanded.
toml_value() {
  local v
  v="$(sed -nE "s/^[[:space:]]*$1[[:space:]]*=[[:space:]]*\"([^\"]*)\".*/\1/p" "$config" | head -1)"
  [[ "$v" == \~/* ]] && v="$HOME/${v#\~/}"
  printf '%s' "$v"
}

write_config=0
starter=0
if [[ -e "$config" ]]; then
  knowledge="$(toml_value knowledge)"
  custom_state="$(toml_value state_dir)"
  [[ -n "$custom_state" ]] && state="$custom_state"
else
  write_config=1
  knowledge="$HOME/Knowledge"
  [[ -e "$knowledge" ]] || starter=1
  if [[ -z "$login" || "$login" != *@* ]]; then
    die "Couldn't tell which Tailscale login this machine uses (a tagged device has none). Copy deploy/hub.example.toml to $config, put your login in allowed_logins, and run this again."
  fi
fi
if ((starter)); then
  # From / so this clone's own git config doesn't count.
  { git -C / config user.name >/dev/null && git -C / config user.email >/dev/null; } ||
    die "git has no name and email yet, and the hub commits every save. Run: git config --global user.name 'Your Name'; git config --global user.email you@example.com"
fi

arch="$(uname -m)"
dist="$state/dist/mxtp-linux-$arch"
[[ "$arch" == x86_64 || "$arch" == aarch64 ]] || dist=""

have_sha256() {
  command -v sha256sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1
}

# Resolves the latest GitHub release tag once so SHA256SUMS and every binary come from
# the same tag. Returns 0 on success, 2 when no release is published yet, 1 on network error.
resolve_release() {
  if [[ -n "$release_url" ]]; then
    return 0
  fi
  local effective tag=""
  effective="$(curl --proto '=https' --tlsv1.2 -fsSLI --connect-timeout 10 --max-time 30 \
    -o /dev/null -w '%{url_effective}' "$releases_latest" 2>/dev/null)" || return 1
  case "$effective" in
    https://github.com/n0mahd/mixtape/releases/tag/*)
      tag="${effective#https://github.com/n0mahd/mixtape/releases/tag/}"
      tag="${tag%%\?*}"
      tag="${tag%%/*}"
      ;;
  esac
  if [[ -z "$tag" || "$tag" == "." || "$tag" == ".." ]]; then
    return 2
  fi
  release_tag="$tag"
  release_url="https://github.com/n0mahd/mixtape/releases/download/$tag"
  return 0
}

fetch_sums_err=""

fetch_sums() {
  fetch_sums_err=""
  if [[ -z "$tmp" ]]; then
    tmp="$(mktemp -d)"
    chmod 700 "$tmp"
  fi
  if ! curl --proto '=https' --tlsv1.2 -fsSL --connect-timeout 10 --max-time 30 \
    -o "$tmp/SHA256SUMS" "$release_url/SHA256SUMS" 2>/dev/null; then
    fetch_sums_err="Couldn't download SHA256SUMS from $release_url. Nothing was installed."
    return 1
  fi
  if ! curl --proto '=https' --tlsv1.2 -fsSL --connect-timeout 10 --max-time 30 \
    -o "$tmp/SHA256SUMS.sig" "$release_url/SHA256SUMS.sig" 2>/dev/null; then
    fetch_sums_err="Couldn't download SHA256SUMS.sig from $release_url. Nothing was installed."
    return 1
  fi
  verify_release_sums "$tmp/SHA256SUMS" "$tmp/SHA256SUMS.sig" "$release_tag"
}

verify_release_sums() {
  local sums_file="$1" sig_file="$2" expected_tag="$3"
  local allowed_signers="$tmp/allowed_signers"
  cat >"$allowed_signers" <<'EOF'
mixtape-release-primary-2026 namespaces="mixtape-release" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILMmndox+/fMAG8SmLoqKFPq7qyUBqy8fsBgd5UL+27a
mixtape-release-backup-2026 namespaces="mixtape-release" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMS6j/oKdOh6Fx5WmuTodg3tIfJKChyrQy4/xpDhKA+3
EOF
  chmod 600 "$allowed_signers"

  local sig_ok=0 sig_err="" principal=""
  for principal in mixtape-release-primary-2026 mixtape-release-backup-2026; do
    if sig_err="$(ssh-keygen -Y verify -f "$allowed_signers" -I "$principal" -n mixtape-release -s "$sig_file" < "$sums_file" 2>&1)"; then
      sig_ok=1
      break
    fi
  done
  if ((sig_ok != 1)); then
    case "$sig_err" in
      *"unknown option"*|*"illegal option"*|*"invalid option"*|*"usage: ssh-keygen"*)
        fetch_sums_err="Installed ssh-keygen is too old to verify release signatures (OpenSSH 8.2+ required). Nothing was installed."
        ;;
      *)
        fetch_sums_err="Release signature verification failed for SHA256SUMS. Nothing was installed."
        ;;
    esac
    return 1
  fi

  local line1="" cr="" manifest_tag=""
  IFS= read -r line1 < "$sums_file" || [[ -n "$line1" ]]
  cr="$(printf '\r')"
  line1="${line1%"$cr"}"
  case "$line1" in
    "# mixtape-release: "?*)
      manifest_tag="${line1#"# mixtape-release: "}"
      ;;
    *)
      fetch_sums_err="Signed SHA256SUMS is missing its '# mixtape-release: <tag>' header on line 1. Nothing was installed."
      return 1
      ;;
  esac
  if ! printf '%s\n' "$manifest_tag" | LC_ALL=C awk 'length($0) >= 1 && length($0) <= 128 && $0 ~ /^[!-~]+$/ { ok = 1 } END { exit !ok }'; then
    fetch_sums_err="Signed SHA256SUMS has an invalid release tag header. Nothing was installed."
    return 1
  fi
  if [[ -n "$expected_tag" && "$manifest_tag" != "$expected_tag" ]]; then
    fetch_sums_err="Signed SHA256SUMS is for release $manifest_tag, not expected $expected_tag. Nothing was installed."
    return 1
  fi
  return 0
}

expected_sum() {
  awk -v f="$1" '!/^[[:space:]]*#/ && NF == 2 && $2 == f && length($1) == 64 && $1 ~ /^[0-9a-fA-F]+$/ { print $1; exit }' "$tmp/SHA256SUMS"
}

verify_sha256() {
  local file="$1" expected="$2"
  if command -v sha256sum >/dev/null 2>&1; then
    printf '%s  %s\n' "$expected" "$file" | sha256sum -c -
  else
    printf '%s  %s\n' "$expected" "$file" | shasum -a 256 -c -
  fi
}

use_download=0
hub_asset="mxtp-linux-$arch"
client_assets=()

if [[ "$mode" == build ]]; then
  [[ -f "$repo/go.mod" ]] ||
    die "This folder isn't a source checkout (no go.mod), so --build can't run here."
  command -v go >/dev/null ||
    die "go isn't installed. Install Go from https://go.dev/dl/ and run this again."
elif [[ "$mode" == download || ! -f "$repo/go.mod" ]]; then
  [[ "$arch" == x86_64 || "$arch" == aarch64 ]] ||
    die "Prebuilt hub builds are available for x86_64 and aarch64 only, not $arch. Run with --build on a checkout instead."
  command -v curl >/dev/null ||
    die "curl isn't installed. Install curl or run with --build to compile from source."
  command -v ssh-keygen >/dev/null ||
    die "ssh-keygen (OpenSSH) isn't installed, so downloaded builds can't be signature-verified. Install openssh or run with --build to compile from source."
  have_sha256 ||
    die "Neither sha256sum nor shasum is installed, so downloaded builds can't be verified."
  rc=0
  resolve_release || rc=$?
  if ((rc == 2)); then
    die "No Mixtape release has been published yet; clone https://github.com/n0mahd/mixtape and run deploy/install.sh --build <hub-url> to build from source. Nothing was installed."
  elif ((rc != 0)); then
    die "Couldn't reach GitHub to check for a release. Nothing was installed."
  fi
  fetch_sums ||
    die "${fetch_sums_err:-Failed to download or verify SHA256SUMS from $release_url. Nothing was installed.}"
  [[ -n "$(expected_sum "$hub_asset")" ]] ||
    die "SHA256SUMS has no entry for $hub_asset. Nothing was installed."
  use_download=1
else
  # From a source clone, build by default so a newer checkout never downgrades the hub or
  # writes config keys an older binary rejects; download automatically only when HEAD sits
  # on the exact tag of the latest published release.
  checkout_tag="$(git -C "$repo" describe --tags --exact-match 2>/dev/null || true)"
  if [[ -n "$checkout_tag" ]]; then
    fallback_reason=""
    if [[ "$arch" != x86_64 && "$arch" != aarch64 ]]; then
      fallback_reason="Prebuilt hub builds are available for x86_64 and aarch64 only, not $arch; building from source instead."
    elif ! command -v curl >/dev/null; then
      fallback_reason="curl isn't installed, so release $checkout_tag can't be downloaded; building from source instead."
    elif ! command -v ssh-keygen >/dev/null; then
      fallback_reason="ssh-keygen isn't installed, so release $checkout_tag signature can't be verified; building from source instead."
    elif ! have_sha256; then
      fallback_reason="sha256sum isn't installed, so release $checkout_tag can't be verified; building from source instead."
    else
      rc=0
      resolve_release || rc=$?
      if ((rc != 0)); then
        fallback_reason="No published release matches tag $checkout_tag; building from source instead."
      elif [[ -n "$release_tag" && "$release_tag" != "$checkout_tag" ]]; then
        fallback_reason="Latest release ($release_tag) differs from checkout tag $checkout_tag; building from source instead."
      elif ! fetch_sums; then
        fallback_reason="Couldn't download or verify signed SHA256SUMS for $checkout_tag; building from source instead."
      elif [[ -z "$(expected_sum "$hub_asset")" ]]; then
        fallback_reason="Release $checkout_tag has no $hub_asset build; building from source instead."
      else
        use_download=1
      fi
    fi
    if ((!use_download)); then
      command -v go >/dev/null ||
        die "No published release matches tag $checkout_tag and go isn't installed. Install Go from https://go.dev/dl/, or pass --download to install the latest GitHub release."
      say "$fallback_reason"
    fi
  else
    command -v go >/dev/null ||
      die "go isn't installed. Install Go from https://go.dev/dl/, or pass --download to install the latest GitHub release."
  fi
fi

if ((use_download)); then
  for name in mxtp-linux-x86_64 mxtp-linux-aarch64 mxtp-macos-x86_64 mxtp-macos-aarch64; do
    [[ -n "$(expected_sum "$name")" ]] && client_assets+=("$name")
  done
fi

# --- Say what will change ------------------------------------------------------------

say "This will:"
if ((use_download)); then
  say "  - download mxtp ($arch) from GitHub release ${release_tag:-$release_url}, verify its SHA-256, and install it as $bin"
else
  say "  - build mxtp and install it as $bin"
fi
if ((write_config)); then
  say "  - write $config, letting in the Tailscale login $login"
else
  say "  - keep your existing $config as it is"
fi
((starter)) && say "  - create a starter knowledge repo in $knowledge (git, branch main)"
say "  - install the user service $unit, start it, and keep it running after you log out"
if ((use_download)); then
  if ((${#client_assets[@]})); then
    say "  - download mxtp builds (${client_assets[*]}) into $state/dist, verified by SHA-256, for the hub to hand out"
  else
    say "  - skip client builds: the release lists no mxtp builds in SHA256SUMS"
  fi
elif [[ -n "$dist" ]]; then
  say "  - put mxtp for $arch machines in $dist, for the hub to hand out"
else
  say "  - skip dist copy: the hub hands out builds for x86_64 and aarch64 only, not $arch"
fi
say "  - serve the hub on your Tailscale network at $url (tailscale serve, port $port)"
if [[ -t 0 ]]; then
  read -r -p "Continue? [Y/n] " answer
  [[ "$answer" =~ ^[Nn] ]] && exit 1
fi

# --- Download or build ---------------------------------------------------------------

hub_bin=""
built_mxtp=""
if ((use_download)); then
  download_and_verify() {
    local name="$1" sum
    sum="$(expected_sum "$name")"
    [[ -n "$sum" ]] || die "SHA256SUMS has no entry for $name. Nothing was installed."
    say "Downloading $name…"
    curl --proto '=https' --tlsv1.2 -fsSL --connect-timeout 10 --speed-limit 1024 --speed-time 30 \
      -o "$tmp/$name" "$release_url/$name" ||
      die "Couldn't download $name from $release_url. Nothing was installed."
    verify_sha256 "$tmp/$name" "$sum" >/dev/null 2>&1 ||
      die "Checksum mismatch for $name. Nothing was installed."
  }

  download_and_verify "$hub_asset"
  hub_bin="$tmp/$hub_asset"
  if ((${#client_assets[@]})); then
    for name in "${client_assets[@]}"; do
      [[ "$name" == "$hub_asset" ]] && continue
      download_and_verify "$name"
    done
  fi
else
  [[ -n "$tmp" ]] || tmp="$(mktemp -d)"
  say "Building mxtp (static, pure Go)…"
  CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o "$tmp/mxtp" ./cmd/mxtp
  hub_bin="$tmp/mxtp"
  built_mxtp="$hub_bin"
fi

# --- Install -------------------------------------------------------------------------

install -Dm755 "$hub_bin" "$bin"
if ((use_download)); then
  if ((${#client_assets[@]})); then
    # The service wants its state folder closed to others (StateDirectoryMode=0700).
    install -d -m700 "$state" "$state/dist"
    rm -f "$state/dist"/mixtaped-*
    for name in "${client_assets[@]}"; do
      install -m755 "$tmp/$name" "$state/dist/$name"
    done
  fi
elif [[ -n "$built_mxtp" && -n "$dist" ]]; then
  # The service wants its state folder closed to others (StateDirectoryMode=0700).
  install -d -m700 "$state" "$state/dist"
  rm -f "$state/dist"/mixtaped-*
  install -m755 "$built_mxtp" "$dist"
fi

if ((starter)); then
  mkdir -p "$knowledge"/{skills,memory,hooks,agents}
  touch "$knowledge"/{skills,memory,hooks,agents}/.gitkeep
  cat >"$knowledge/AGENTS.md" <<'MD'
# Agent instructions

Mixtape gives these instructions to every agent on every machine it manages. Edit them in the hub.
MD
  git -C "$knowledge" init -q -b main
  git -C "$knowledge" add -A
  git -C "$knowledge" commit -q -m "Start the knowledge repo"
  say "Created $knowledge."
fi

if ((write_config)); then
  mkdir -p "$(dirname "$config")"
  {
    say "allowed_logins = [\"$login\"]"
    say "knowledge = \"~/Knowledge\""
    [[ -d "$HOME/Skills" ]] && say "public_skills = \"~/Skills\""
    [[ -d "$HOME/Projects" ]] && say "projects_dir = \"~/Projects\""
    say "public_url = \"$url\""
  } >"$config"
  say "Wrote $config. See deploy/hub.example.toml for the other settings."
  say "Note: any process on this machine, another user's included, can open the hub through this machine's own Tailscale login ($login), so use a machine only you use, or give this machine a Tailscale tag or a separate login and leave it out of allowed_logins."
elif [[ -n "$knowledge" && ! -d "$knowledge" ]]; then
  say "Warning: $config names $knowledge as your knowledge repo, but there is no such folder. The hub shows nothing until it exists."
fi

# A copy, not a link into this clone, so moving or deleting the clone leaves the hub alone.
rm -f "$unit"
install -Dm644 "$repo/deploy/mixtape-hub.service" "$unit"
systemctl --user daemon-reload
systemctl --user enable mixtape-hub
systemctl --user restart mixtape-hub
if ! loginctl enable-linger "$user" 2>/dev/null; then
  say "Warning: couldn't keep your services running after you log out, so the hub stops when you do. To fix it, run: sudo loginctl enable-linger $user"
fi

socket="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/mixtape/hub.sock"
serve=(tailscale serve --bg --https="$port" "unix:$socket")
say "Putting the hub on your Tailscale network. If Tailscale shows a link to turn on HTTPS or Serve, open it; this goes on once you have."
if ! "${serve[@]}"; then
  say "Trying again with sudo, since Tailscale may want operator rights:"
  sudo "${serve[@]}" ||
    die "tailscale serve failed (its message is above). Fix that, then run: ${serve[*]}"
fi

# Restart=on-failure keeps a crashing hub "activating", so a short wait tells them apart.
sleep 2
if ! systemctl --user is-active --quiet mixtape-hub; then
  say "The hub service isn't running. Its last log lines:" >&2
  journalctl --user -u mixtape-hub -n 20 --no-pager >&2 || true
  exit 1
fi

if ((starter)); then
  say
  say "Machines fetch updates from this hub, so the knowledge repo needs no remote. One is still"
  say "worth adding as a backup off this machine (a private GitHub repo, say); Mixtape then pushes"
  say "to it when you send. Agents on other machines also need it to share the memory they write:"
  say "  git -C $knowledge remote add origin <url> && git -C $knowledge push -u origin main"
elif [[ -d "$knowledge/.git" ]] && [[ -n "$(git -C "$knowledge" remote)" ]] \
  && ! git -C "$knowledge" rev-parse --abbrev-ref '@{upstream}' >/dev/null 2>&1; then
  say
  say "Note: $knowledge has a remote but its branch doesn't track it yet. Mixtape pushes to it when you send, so run: git -C $knowledge push -u origin main"
fi

say
setup="$(STATE_DIRECTORY="$state" "$bin" hub setup)"
printf '%s\n' "$setup"
link="$(grep -o 'https://[^ ]*/setup/[0-9a-f]*' <<<"$setup" | head -1)" || true
if [[ -n "$link" ]] && command -v xdg-open >/dev/null && [[ -n "${DISPLAY:-}${WAYLAND_DISPLAY:-}" ]]; then
  xdg-open "$link" >/dev/null 2>&1 &
  say "Opened the link in your browser."
fi
say "Next: in the hub, Machines → Add a machine, and run the command on each machine, this one too if you run agents here."
