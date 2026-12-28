#!/bin/sh
# Bootstrap the Mixtape hub without cloning the repository:
#
#   curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/n0mahd/mixtape/main/deploy/get.sh \
#     | sh -s -- https://<this-machine>.<tailnet>.ts.net:<port>
#
# Resolves the latest GitHub release tag once, verifies SHA256SUMS against its
# Ed25519 SSHSIG signature (SHA256SUMS.sig) and release tag header, checks
# mixtape-deploy.tar.gz against the verified SHA256SUMS, and runs
# deploy/install.sh --download.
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

verify_release_sums() {
  sums_file="$1"
  sig_file="$2"
  expected_tag="$3"

  allowed_signers="$tmp/allowed_signers"
  cat >"$allowed_signers" <<'EOF'
mixtape-release-primary-2026 namespaces="mixtape-release" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILMmndox+/fMAG8SmLoqKFPq7qyUBqy8fsBgd5UL+27a
mixtape-release-backup-2026 namespaces="mixtape-release" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMS6j/oKdOh6Fx5WmuTodg3tIfJKChyrQy4/xpDhKA+3
EOF
  chmod 600 "$allowed_signers"

  sig_ok=0
  sig_err=""
  for principal in mixtape-release-primary-2026 mixtape-release-backup-2026; do
    if sig_err="$(ssh-keygen -Y verify -f "$allowed_signers" -I "$principal" -n mixtape-release -s "$sig_file" < "$sums_file" 2>&1)"; then
      sig_ok=1
      break
    fi
  done
  if [ "$sig_ok" -ne 1 ]; then
    case "$sig_err" in
      *"unknown option"*|*"illegal option"*|*"invalid option"*|*"usage: ssh-keygen"*)
        die "Installed ssh-keygen is too old to verify release signatures (OpenSSH 8.2+ required). Nothing was installed."
        ;;
    esac
    die "Release signature verification failed for SHA256SUMS. Nothing was installed."
  fi

  line1=""
  IFS= read -r line1 < "$sums_file" || [ -n "$line1" ]
  cr="$(printf '\r')"
  case "$line1" in
    *"$cr") line1="${line1%"$cr"}" ;;
  esac
  case "$line1" in
    "# mixtape-release: "?*)
      manifest_tag="${line1#"# mixtape-release: "}"
      ;;
    *)
      die "Signed SHA256SUMS is missing its '# mixtape-release: <tag>' header on line 1. Nothing was installed."
      ;;
  esac
  if ! printf '%s\n' "$manifest_tag" | LC_ALL=C awk 'length($0) >= 1 && length($0) <= 128 && $0 ~ /^[!-~]+$/ { ok = 1 } END { exit !ok }'; then
    die "Signed SHA256SUMS has an invalid release tag header. Nothing was installed."
  fi
  if [ -n "$expected_tag" ] && [ "$manifest_tag" != "$expected_tag" ]; then
    die "Signed SHA256SUMS is for release $manifest_tag, not expected $expected_tag. Nothing was installed."
  fi
}

main() {
  trap cleanup EXIT

  [ "$(uname -s)" = Linux ] ||
    die "The Mixtape hub runs on Linux only, so it can't be installed on this $(uname -s) machine. (mxtp, the client, also runs on macOS.)"
  command -v bash >/dev/null 2>&1 || die "bash isn't installed."
  command -v curl >/dev/null 2>&1 || die "curl isn't installed."
  command -v tar >/dev/null 2>&1 || die "tar isn't installed."
  command -v ssh-keygen >/dev/null 2>&1 ||
    die "ssh-keygen (OpenSSH) isn't installed, so the release signature can't be verified. Nothing was installed."
  if command -v sha256sum >/dev/null 2>&1; then
    verify() { printf '%s  %s\n' "$1" "$2" | sha256sum -c -; }
  elif command -v shasum >/dev/null 2>&1; then
    verify() { printf '%s  %s\n' "$1" "$2" | shasum -a 256 -c -; }
  else
    die "Neither sha256sum nor shasum is installed, so the download can't be verified."
  fi

  tag=""
  if [ -n "${MIXTAPE_RELEASE_URL:-}" ]; then
    case "$MIXTAPE_RELEASE_URL" in
      https://?*) base="${MIXTAPE_RELEASE_URL%/}" ;;
      *) die "MIXTAPE_RELEASE_URL must start with https://. Nothing was installed." ;;
    esac
    case "$base" in
      */releases/download/*)
        tag="${base##*/releases/download/}"
        tag="${tag%%\?*}"
        tag="${tag%%/*}"
        ;;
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
  chmod 700 "$tmp"

  curl --proto '=https' --tlsv1.2 -fsSL --connect-timeout 10 --max-time 30 \
    -o "$tmp/SHA256SUMS" "$base/SHA256SUMS" ||
    die "Couldn't download SHA256SUMS from $base. Nothing was installed."

  curl --proto '=https' --tlsv1.2 -fsSL --connect-timeout 10 --max-time 30 \
    -o "$tmp/SHA256SUMS.sig" "$base/SHA256SUMS.sig" ||
    die "Couldn't download SHA256SUMS.sig from $base. Nothing was installed."

  verify_release_sums "$tmp/SHA256SUMS" "$tmp/SHA256SUMS.sig" "$tag"

  sum="$(awk -v f="$archive" '!/^[[:space:]]*#/ && NF == 2 && $2 == f && length($1) == 64 && $1 ~ /^[0-9a-fA-F]+$/ { print $1; exit }' "$tmp/SHA256SUMS")"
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
