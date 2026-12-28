#!/usr/bin/env bash
# Generate, offline-sign (OpenSSH SSHSIG), and self-verify Mixtape public
# release manifests (SHA256SUMS + SHA256SUMS.sig).
#
# Usage:
#   ./scripts/sign-release.sh <tag> <artifacts-dir> [--key <pubkey-or-privkey>] [--backup] [--upload] [--repo <owner/repo>]
#   ./scripts/sign-release.sh --sign-github <tag> [--key <pubkey-or-privkey>] [--backup] [--repo <owner/repo>]
#   ./scripts/sign-release.sh --verify-only <tag> <artifacts-dir>
#
# Default signing uses 1Password's SSH agent (or any SSH_AUTH_SOCK agent) via
# `ssh-keygen -Y sign -U` with the embedded primary-2026 public key so the
# private signing key never touches disk. Pass `--backup` to sign with
# backup-2026, or `--key /path/to/private_key` for an offline key file.
set -euo pipefail

PRIMARY_PUBKEY="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILMmndox+/fMAG8SmLoqKFPq7qyUBqy8fsBgd5UL+27a"
BACKUP_PUBKEY="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMS6j/oKdOh6Fx5WmuTodg3tIfJKChyrQy4/xpDhKA+3"
NAMESPACE="mixtape-release"
DEFAULT_REPO="n0mahd/mixtape"

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

usage() {
  cat <<'USAGE'
Usage:
  scripts/sign-release.sh <tag> <artifacts-dir> [--key <pubkey-or-privkey>] [--backup] [--upload] [--repo <owner/repo>]
  scripts/sign-release.sh --sign-github <tag> [--key <pubkey-or-privkey>] [--backup] [--repo <owner/repo>]
  scripts/sign-release.sh --verify-only <tag> <artifacts-dir>

Options:
  --key <path-or-ssh-pubkey>  Sign using a specific .pub file / "ssh-ed25519 ..." line (via SSH agent -U)
                              or a local private key file (without -U). Defaults to embedded primary-2026 via agent.
  --backup                    Use the embedded backup-2026 public key (via SSH agent -U) instead of primary-2026.
  --upload                    Upload SHA256SUMS and SHA256SUMS.sig to the GitHub release (--clobber) after self-verifying.
  --sign-github <tag>         Download all release assets for <tag> from GitHub, regenerate & sign SHA256SUMS,
                              self-verify, and upload SHA256SUMS + SHA256SUMS.sig (--clobber).
  --verify-only               Verify existing SHA256SUMS + SHA256SUMS.sig in <artifacts-dir> without signing.
  --repo <owner/repo>         GitHub repository for --upload / --sign-github (default: n0mahd/mixtape).
  -h, --help                  Show this help.
USAGE
}

tmp=""
cleanup() {
  if [[ -n "$tmp" ]]; then
    rm -rf "$tmp"
  fi
}
trap cleanup EXIT

validate_tag() {
  local tag="$1"
  [[ -n "$tag" ]] || die "release tag is required"
  if ! printf '%s\n' "$tag" | LC_ALL=C awk 'length($0) >= 2 && length($0) <= 128 && $0 ~ /^v[!-~]+$/ { ok = 1 } END { exit !ok }'; then
    die "invalid release tag '$tag' (must start with 'v' and contain only printable ASCII with no whitespace)"
  fi
}

sha256_file() {
  local file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file" | awk '{print $1}'
  else
    die "neither sha256sum nor shasum is installed"
  fi
}

write_allowed_signers() {
  local dst="$1"
  cat >"$dst" <<EOF
mixtape-release-primary-2026 namespaces="$NAMESPACE" $PRIMARY_PUBKEY
mixtape-release-backup-2026 namespaces="$NAMESPACE" $BACKUP_PUBKEY
EOF
  chmod 600 "$dst"
}

verify_manifest() {
  local tag="$1" dir="$2"
  local sums_file="$dir/SHA256SUMS"
  local sig_file="$dir/SHA256SUMS.sig"
  [[ -f "$sums_file" ]] || die "missing $sums_file"
  [[ -f "$sig_file" ]] || die "missing $sig_file"

  local allowed_signers="$tmp/allowed_signers"
  write_allowed_signers "$allowed_signers"

  local verified_principal="" principal=""
  for principal in mixtape-release-primary-2026 mixtape-release-backup-2026; do
    if ssh-keygen -Y verify -f "$allowed_signers" -I "$principal" -n "$NAMESPACE" -s "$sig_file" < "$sums_file" >/dev/null 2>&1; then
      verified_principal="$principal"
      break
    fi
  done
  [[ -n "$verified_principal" ]] || die "self-verification failed: SHA256SUMS.sig did not verify against embedded primary-2026 or backup-2026 keys"

  local line1="" cr=""
  IFS= read -r line1 < "$sums_file" || [[ -n "$line1" ]]
  cr="$(printf '\r')"
  line1="${line1%"$cr"}"
  if [[ "$line1" != "# mixtape-release: $tag" ]]; then
    die "self-verification failed: line 1 of SHA256SUMS is '$line1', want '# mixtape-release: $tag'"
  fi

  printf 'Verified SHA256SUMS + SHA256SUMS.sig for %s (%s)\n' "$tag" "$verified_principal"
}

generate_sums() {
  local tag="$1" dir="$2"
  local sums_file="$dir/SHA256SUMS"
  local sums_tmp="$tmp/SHA256SUMS.new"

  local files=()
  local entry="" base=""
  while IFS= read -r entry; do
    [[ -n "$entry" ]] || continue
    base="$(basename "$entry")"
    case "$base" in
      SHA256SUMS|SHA256SUMS.sig|.*) continue ;;
    esac
    files+=("$base")
  done < <(LC_ALL=C find "$dir" -maxdepth 1 -type f | LC_ALL=C sort)

  ((${#files[@]} > 0)) || die "no release artifact files found in $dir"

  {
    printf '# mixtape-release: %s\n' "$tag"
    for base in "${files[@]}"; do
      local digest=""
      digest="$(sha256_file "$dir/$base")"
      printf '%s  %s\n' "$digest" "$base"
    done
  } >"$sums_tmp"

  mv -f "$sums_tmp" "$sums_file"
  chmod 644 "$sums_file"
}

sign_sums() {
  local dir="$1" key_arg="$2" use_backup="$3"
  local sums_file="$dir/SHA256SUMS"
  rm -f "$sums_file.sig"

  if [[ -z "$key_arg" ]]; then
    local pub_file="$tmp/signing_key.pub"
    if ((use_backup)); then
      printf '%s\n' "$BACKUP_PUBKEY" >"$pub_file"
      printf 'Signing SHA256SUMS with backup-2026 via SSH agent…\n'
    else
      printf '%s\n' "$PRIMARY_PUBKEY" >"$pub_file"
      printf 'Signing SHA256SUMS with primary-2026 via SSH agent…\n'
    fi
    chmod 600 "$pub_file"
    ssh-keygen -Y sign -f "$pub_file" -n "$NAMESPACE" -U "$sums_file" </dev/null
  elif [[ "$key_arg" == ssh-ed25519\ * ]]; then
    local pub_file="$tmp/signing_key.pub"
    printf '%s\n' "$key_arg" >"$pub_file"
    chmod 600 "$pub_file"
    printf 'Signing SHA256SUMS with supplied public key via SSH agent…\n'
    ssh-keygen -Y sign -f "$pub_file" -n "$NAMESPACE" -U "$sums_file" </dev/null
  else
    [[ -f "$key_arg" ]] || die "key file not found: $key_arg"
    local first_line=""
    IFS= read -r first_line < "$key_arg" || true
    if [[ "$key_arg" == *.pub || "$first_line" == ssh-ed25519\ * ]]; then
      printf 'Signing SHA256SUMS with %s via SSH agent…\n' "$key_arg"
      ssh-keygen -Y sign -f "$key_arg" -n "$NAMESPACE" -U "$sums_file" </dev/null
    else
      printf 'Signing SHA256SUMS with local private key %s…\n' "$key_arg"
      ssh-keygen -Y sign -f "$key_arg" -n "$NAMESPACE" "$sums_file" </dev/null
    fi
  fi

  [[ -f "$sums_file.sig" ]] || die "ssh-keygen did not produce $sums_file.sig"
  chmod 644 "$sums_file.sig"
}

main() {
  command -v ssh-keygen >/dev/null 2>&1 || die "ssh-keygen (OpenSSH 8.2+) is required"

  local mode="sign"
  local tag=""
  local artifacts_dir=""
  local key_arg=""
  local use_backup=0
  local do_upload=0
  local repo="$DEFAULT_REPO"

  while (($#)); do
    case "$1" in
      -h|--help)
        usage
        exit 0
        ;;
      --key)
        (($# >= 2)) || die "--key requires an argument"
        key_arg="$2"
        shift 2
        ;;
      --backup)
        use_backup=1
        shift
        ;;
      --upload)
        do_upload=1
        shift
        ;;
      --sign-github)
        (($# >= 2)) || die "--sign-github requires a <tag>"
        mode="sign-github"
        tag="$2"
        do_upload=1
        shift 2
        ;;
      --verify-only)
        mode="verify-only"
        shift
        ;;
      --repo)
        (($# >= 2)) || die "--repo requires <owner/repo>"
        repo="$2"
        shift 2
        ;;
      -*)
        die "unknown option: $1 (run with --help)"
        ;;
      *)
        if [[ -z "$tag" ]]; then
          tag="$1"
        elif [[ -z "$artifacts_dir" ]]; then
          artifacts_dir="$1"
        else
          die "unexpected positional argument: $1"
        fi
        shift
        ;;
    esac
  done

  validate_tag "$tag"

  tmp="$(mktemp -d)"
  chmod 700 "$tmp"

  if [[ "$mode" == "verify-only" ]]; then
    [[ -n "$artifacts_dir" && -d "$artifacts_dir" ]] || die "valid <artifacts-dir> is required"
    verify_manifest "$tag" "$artifacts_dir"
    exit 0
  fi

  if [[ "$mode" == "sign-github" ]]; then
    command -v gh >/dev/null 2>&1 || die "gh CLI is required for --sign-github"
    artifacts_dir="$tmp/assets"
    mkdir -p "$artifacts_dir"
    printf 'Downloading release assets for %s from %s…\n' "$tag" "$repo"
    gh release download "$tag" --repo "$repo" --dir "$artifacts_dir"
    rm -f "$artifacts_dir/SHA256SUMS" "$artifacts_dir/SHA256SUMS.sig"
  else
    [[ -n "$artifacts_dir" && -d "$artifacts_dir" ]] || die "valid <artifacts-dir> is required"
  fi

  generate_sums "$tag" "$artifacts_dir"
  sign_sums "$artifacts_dir" "$key_arg" "$use_backup"
  verify_manifest "$tag" "$artifacts_dir"

  if ((do_upload)); then
    command -v gh >/dev/null 2>&1 || die "gh CLI is required for --upload"
    printf 'Uploading SHA256SUMS and SHA256SUMS.sig to %s release %s…\n' "$repo" "$tag"
    gh release upload "$tag" \
      --repo "$repo" \
      --clobber \
      "$artifacts_dir/SHA256SUMS" \
      "$artifacts_dir/SHA256SUMS.sig"
    printf 'Uploaded signed manifest to %s release %s.\n' "$repo" "$tag"
  fi
}

main "$@"
