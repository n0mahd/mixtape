#!/bin/sh
# Bootstrap the Mixtape hub without cloning the repository:
#
#   curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/n0mahd/mixtape/main/deploy/get.sh \
#     | sh -s -- https://<this-machine>.<tailnet>.ts.net:<port>
#
# Resolves the latest GitHub release tag once, downloads and checks mixtape-deploy.tar.gz
# against SHA256SUMS from that release, and runs deploy/install.sh --download.
set -eu

tmp=""

cleanup() {
  if [ -n "$tmp" ]; then
    rm -rf "$tmp"
  fi
}

die() {
  printf '%s\n' "$*" >&2
  exit 1
}

main() {
  trap cleanup EXIT

  [ "$(uname -s)" = Linux ] ||
    die "The Mixtape hub runs on Linux only, so it can't be installed on this $(uname -s) machine. (mxtp, the client, also runs on macOS.)"
  command -v bash >/dev/null 2>&1 || die "bash isn't installed."
  command -v curl >/dev/null 2>&1 || die "curl isn't installed."
  command -v tar >/dev/null 2>&1 || die "tar isn't installed."
  if command -v sha256sum >/dev/null 2>&1; then
    verify() { printf '%s  %s\n' "$1" "$2" | sha256sum -c -; }
  elif command -v shasum >/dev/null 2>&1; then
    verify() { printf '%s  %s\n' "$1" "$2" | shasum -a 256 -c -; }
  else
    die "Neither sha256sum nor shasum is installed, so the download can't be verified."
  fi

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
      die "No Mixtape release has been published yet; clone https://github.com/n0mahd/mixtape and run deploy/install.sh --build <hub-url> to build from source. Nothing was installed."
    fi
    base="https://github.com/n0mahd/mixtape/releases/download/$tag"
  fi

  archive="mixtape-deploy.tar.gz"
  tmp="$(mktemp -d)"

  curl --proto '=https' --tlsv1.2 -fsSL --connect-timeout 10 --max-time 30 \
    -o "$tmp/SHA256SUMS" "$base/SHA256SUMS" ||
    die "Couldn't download SHA256SUMS from $base. Nothing was installed."

  sum="$(awk -v f="$archive" '$2 == f && length($1) == 64 && $1 ~ /^[0-9a-fA-F]+$/ { print $1; exit }' "$tmp/SHA256SUMS")"
  [ -n "$sum" ] || die "SHA256SUMS has no entry for $archive. Nothing was installed."

  curl --proto '=https' --tlsv1.2 -fsSL --connect-timeout 10 --speed-limit 1024 --speed-time 30 \
    -o "$tmp/$archive" "$base/$archive" ||
    die "Couldn't download $archive from $base. Nothing was installed."

  verify "$sum" "$tmp/$archive" >/dev/null 2>&1 ||
    die "Checksum mismatch for $archive. Nothing was installed."

  tar -xzf "$tmp/$archive" -C "$tmp"
  [ -f "$tmp/deploy/install.sh" ] ||
    die "The deploy archive did not contain deploy/install.sh. Nothing was installed."

  if [ ! -t 0 ] && [ -t 1 ] && [ -r /dev/tty ] && ( : </dev/tty ) 2>/dev/null; then
    exec </dev/tty
  fi

  MIXTAPE_RELEASE_URL="$base" bash "$tmp/deploy/install.sh" --download "$@"
}

main "$@"
