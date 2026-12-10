#!/bin/sh
# Universal Mixtape (mxtp) installer for macOS and Linux:
#
#   curl -fsSL https://mxtp.dev/install.sh | sh
#
# Resolves the latest GitHub release tag once, verifies mxtp-<os>-<arch>
# against SHA256SUMS from that release, and atomically installs mxtp into
# ${MIXTAPE_INSTALL_DIR:-$HOME/.local/bin}/mxtp.
set -eu

tmp=""
staged=""

cleanup() {
  if [ -n "$staged" ]; then
    rm -f "$staged"
  fi
  if [ -n "$tmp" ]; then
    rm -rf "$tmp"
  fi
}

die() {
  printf '%s\n' "$*" >&2
  exit 1
}

detect_os() {
  raw_os="$(uname -s 2>/dev/null || echo unknown)"
  case "$raw_os" in
    Darwin) printf '%s\n' "macos" ;;
    Linux)  printf '%s\n' "linux" ;;
    MINGW*|MSYS*|CYGWIN*|Windows*)
      die "Native Windows isn't supported yet ($raw_os). Run this installer inside WSL 2 (Linux) instead: https://mxtp.dev/download/"
      ;;
    *)
      die "Unsupported operating system: $raw_os. Mixtape supports macOS and Linux (and Windows via WSL 2)."
      ;;
  esac
}

detect_arch() {
  raw_arch="$(uname -m 2>/dev/null || echo unknown)"
  case "$raw_arch" in
    x86_64|amd64)   printf '%s\n' "x86_64" ;;
    aarch64|arm64)  printf '%s\n' "aarch64" ;;
    *)
      die "Unsupported CPU architecture: $raw_arch. Mixtape provides prebuilt binaries for x86_64 and aarch64/arm64."
      ;;
  esac
}

main() {
  trap cleanup EXIT

  os="$(detect_os)"
  arch="$(detect_arch)"

  command -v curl >/dev/null 2>&1 || die "curl isn't installed. Nothing was installed."
  command -v awk >/dev/null 2>&1 || die "awk isn't installed. Nothing was installed."
  if command -v sha256sum >/dev/null 2>&1; then
    verify() { printf '%s  %s\n' "$1" "$2" | sha256sum -c -; }
  elif command -v shasum >/dev/null 2>&1; then
    verify() { printf '%s  %s\n' "$1" "$2" | shasum -a 256 -c -; }
  else
    die "Neither sha256sum nor shasum is installed, so the download can't be verified. Nothing was installed."
  fi

  tag=""
  if [ -n "${MIXTAPE_RELEASE_URL:-}" ]; then
    case "$MIXTAPE_RELEASE_URL" in
      https://?*) base="${MIXTAPE_RELEASE_URL%/}" ;;
      *) die "MIXTAPE_RELEASE_URL must start with https://. Nothing was installed." ;;
    esac
  else
    effective="$(curl --proto '=https' --tlsv1.2 -fsSLI --connect-timeout 10 --max-time 30 \
      -o /dev/null -w '%{url_effective}' "https://github.com/n0mahd/mixtape/releases/latest" 2>/dev/null)" ||
      die "Couldn't reach GitHub to check for a release. Nothing was installed."
    case "$effective" in
      https://github.com/n0mahd/mixtape/releases/tag/*)
        tag="${effective#https://github.com/n0mahd/mixtape/releases/tag/}"
        tag="${tag%%\?*}"
        tag="${tag%%/*}"
        ;;
      *)
        tag=""
        ;;
    esac
    if [ -z "$tag" ] || [ "$tag" = "." ] || [ "$tag" = ".." ]; then
      die "No Mixtape release has been published yet; clone https://github.com/n0mahd/mixtape and build from source. Nothing was installed."
    fi
    base="https://github.com/n0mahd/mixtape/releases/download/$tag"
  fi

  asset="mxtp-${os}-${arch}"
  tmp="$(mktemp -d)"

  curl --proto '=https' --tlsv1.2 -fsSL --connect-timeout 10 --max-time 30 \
    -o "$tmp/SHA256SUMS" "$base/SHA256SUMS" ||
    die "Couldn't download SHA256SUMS from $base. Nothing was installed."

  sum="$(awk -v f="$asset" '$2 == f && length($1) == 64 && $1 ~ /^[0-9a-fA-F]+$/ { print $1; exit }' "$tmp/SHA256SUMS")"
  [ -n "$sum" ] || die "SHA256SUMS has no entry for $asset. Nothing was installed."

  curl --proto '=https' --tlsv1.2 -fsSL --connect-timeout 10 --speed-limit 1024 --speed-time 30 \
    -o "$tmp/$asset" "$base/$asset" ||
    die "Couldn't download $asset from $base. Nothing was installed."

  verify "$sum" "$tmp/$asset" >/dev/null 2>&1 ||
    die "Checksum mismatch for $asset. Nothing was installed."

  if [ -n "${MIXTAPE_INSTALL_DIR:-}" ]; then
    install_dir="$MIXTAPE_INSTALL_DIR"
  elif [ -n "${HOME:-}" ]; then
    install_dir="$HOME/.local/bin"
  else
    die "Neither MIXTAPE_INSTALL_DIR nor HOME is set. Nothing was installed."
  fi
  case "$install_dir" in
    /) ;;
    */) install_dir="${install_dir%/}" ;;
  esac
  mkdir -p "$install_dir"
  staged="$(mktemp "$install_dir/.mxtp.tmp.XXXXXX")"
  cp "$tmp/$asset" "$staged"
  chmod 755 "$staged"
  mv -f "$staged" "$install_dir/mxtp"
  staged=""

  if [ -n "$tag" ]; then
    printf 'Installed mxtp %s (%s/%s) to %s/mxtp\n' "$tag" "$os" "$arch" "$install_dir"
  else
    printf 'Installed mxtp (%s/%s) to %s/mxtp\n' "$os" "$arch" "$install_dir"
  fi

  case ":${PATH:-}:" in
    *":$install_dir:"*) ;;
    *)
      printf '\n%s is not on your PATH. Add it to your shell profile:\n' "$install_dir"
      printf '  export PATH="%s:$PATH"\n' "$install_dir"
      ;;
  esac

  if [ "$os" = "linux" ]; then
    printf '\nNext steps (the same mxtp binary runs both the client and the hub):\n'
    printf '  Start a private hub here:   mxtp hub init\n'
    printf '  Pair with an existing hub:  mxtp pair <hub-url> <code>\n'
    printf '\nQuick start: https://docs.mxtp.dev/quick-start/\n'
  else
    printf '\nNext steps:\n'
    printf '  Pair with your hub:  mxtp pair <hub-url> <code>\n'
    printf '\nPairing guide: https://docs.mxtp.dev/add-a-machine/\n'
  fi
}

main "$@"
