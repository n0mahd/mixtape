#!/usr/bin/env bash
# Build and verify all 4 canonical mxtp release binaries matching
# internal/hubapi/release.go (ClientTargets) and internal/core/kernel/ids.go (AllTargets):
#   linux-x86_64, linux-aarch64, macos-aarch64, macos-x86_64
#
# Usage:
#   bash scripts/build-dist.sh [--out <dir>] [--version <ver>]
#   bash scripts/build-dist.sh --check [<dir>]
#
# Defaults:
#   --out     $HOME/.local/state/mixtape-hub/dist
#   --version latest git v* tag (stripped of leading v) or DefaultVersion in
#             internal/client/version.go

set -euo pipefail

usage() {
  cat <<'EOF'
Usage:
  bash scripts/build-dist.sh [--out <dir>] [--version <ver>]
  bash scripts/build-dist.sh --check [<dir>]

Options:
  --out <dir>       Output directory (default: $HOME/.local/state/mixtape-hub/dist)
  --version <ver>   Version to stamp into internal/client.Version (strips leading v)
  --check [<dir>]   Verify an existing dist directory without building:
                      - all 4 canonical targets exist as regular executable files
                      - each matches its expected ELF / Mach-O architecture
                      - zero stray non-canonical mxtp-darwin-* files exist
                      - mtime drift across the 4 targets is <= 600 seconds
  -h, --help        Show this help message and exit
EOF
}

script_dir="$(cd -- "$(dirname -- "$0")" && pwd)"
repo_root="$(cd -- "$script_dir/.." && pwd)"

default_out="${HOME}/.local/state/mixtape-hub/dist"
out_dir=""
version_arg=""
check_only=0

while [ "$#" -gt 0 ]; do
  case "$1" in
    --out)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then
        echo "error: --out requires a directory path" >&2
        exit 2
      fi
      out_dir="$2"
      shift 2
      ;;
    --version)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then
        echo "error: --version requires a value" >&2
        exit 2
      fi
      version_arg="$2"
      shift 2
      ;;
    --check)
      check_only=1
      shift
      if [ "$#" -gt 0 ]; then
        case "$1" in
          -*) ;;
          *)
            out_dir="$1"
            shift
            ;;
        esac
      fi
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "error: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [ -z "$out_dir" ]; then
  out_dir="$default_out"
fi

# Canonical target list: "<goos>/<goarch>:<target>"
TARGET_SPECS=(
  "linux/amd64:linux-x86_64"
  "linux/arm64:linux-aarch64"
  "darwin/arm64:macos-aarch64"
  "darwin/amd64:macos-x86_64"
)

MAX_MTIME_DRIFT_SEC=600

sha256_file() {
  local f="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum -- "$f" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 -- "$f" | awk '{print $1}'
  else
    echo "error: neither sha256sum nor shasum is installed" >&2
    return 1
  fi
}

file_mtime() {
  local f="$1"
  if stat -c %Y -- "$f" >/dev/null 2>&1; then
    stat -c %Y -- "$f"
  else
    stat -f %m -- "$f"
  fi
}

file_size() {
  local f="$1"
  if stat -c %s -- "$f" >/dev/null 2>&1; then
    stat -c %s -- "$f"
  else
    stat -f %z -- "$f"
  fi
}

resolve_version() {
  local raw="$1"
  if [ -z "$raw" ]; then
    raw="$(git -C "$repo_root" tag --list 'v*' --sort=-v:refname 2>/dev/null | head -n 1 || true)"
  fi
  if [ -z "$raw" ] && [ -f "$repo_root/internal/client/version.go" ]; then
    raw="$(awk -F'"' '/DefaultVersion[[:space:]]*=/ { print $2; exit }' "$repo_root/internal/client/version.go" || true)"
  fi
  # Strip leading v or V (matches internal/client.CurrentVersion).
  raw="${raw#v}"
  raw="${raw#V}"
  if [ -z "$raw" ]; then
    echo "error: could not determine mxtp version (pass --version <ver>, tag a v* release, or check internal/client/version.go)" >&2
    return 1
  fi
  if ! printf '%s' "$raw" | grep -Eq '^[0-9A-Za-z._+-]+$'; then
    echo "error: invalid version string: $raw" >&2
    return 1
  fi
  printf '%s' "$raw"
}

check_target_arch() {
  local target="$1"
  local file_out="$2"
  case "$target" in
    linux-x86_64)
      printf '%s\n' "$file_out" | grep -Eq 'ELF 64-bit.*(x86-64|AMD64)' &&
        printf '%s\n' "$file_out" | grep -Eq 'statically linked|static-pie linked'
      ;;
    linux-aarch64)
      printf '%s\n' "$file_out" | grep -Eq 'ELF 64-bit.*(ARM aarch64|aarch64)' &&
        printf '%s\n' "$file_out" | grep -Eq 'statically linked|static-pie linked'
      ;;
    macos-aarch64)
      printf '%s\n' "$file_out" | grep -Eq 'Mach-O 64-bit.*arm64'
      ;;
    macos-x86_64)
      printf '%s\n' "$file_out" | grep -Eq 'Mach-O 64-bit.*x86_64'
      ;;
    *)
      return 1
      ;;
  esac
}

check_dist_dir() {
  local dir="$1"
  if [ ! -d "$dir" ]; then
    echo "error: dist directory does not exist: $dir" >&2
    return 1
  fi
  if ! command -v file >/dev/null 2>&1; then
    echo "error: 'file' utility is required to verify binary architectures" >&2
    return 1
  fi

  local failures=0
  local min_mtime=""
  local max_mtime=""
  local rows=()

  # 1. Fail if any stray non-canonical mxtp-darwin-* exists.
  local stray
  while IFS= read -r -d '' stray; do
    echo "error: stray non-canonical binary in $dir: $(basename -- "$stray") (use mxtp-macos-* instead)" >&2
    failures=$((failures + 1))
  done < <(find "$dir" -maxdepth 1 \( -type f -o -type l \) -name 'mxtp-darwin-*' -print0)

  # 2. Check all 4 canonical targets exist, are regular executable non-symlinks, and match arch.
  local spec target bin finfo mtime size sha
  for spec in "${TARGET_SPECS[@]}"; do
    target="${spec##*:}"
    bin="${dir}/mxtp-${target}"
    if [ -L "$bin" ]; then
      echo "error: canonical target is a symlink (must be a regular file): $bin" >&2
      failures=$((failures + 1))
      continue
    fi
    if [ ! -f "$bin" ]; then
      echo "error: missing canonical target: $bin" >&2
      failures=$((failures + 1))
      continue
    fi
    if [ ! -x "$bin" ]; then
      echo "error: canonical target is not executable: $bin" >&2
      failures=$((failures + 1))
      continue
    fi
    finfo="$(file -b -- "$bin")"
    if ! check_target_arch "$target" "$finfo"; then
      echo "error: architecture mismatch for mxtp-${target}: ${finfo}" >&2
      failures=$((failures + 1))
      continue
    fi
    mtime="$(file_mtime "$bin")"
    size="$(file_size "$bin")"
    sha="$(sha256_file "$bin")"
    if [ -z "$min_mtime" ] || [ "$mtime" -lt "$min_mtime" ]; then
      min_mtime="$mtime"
    fi
    if [ -z "$max_mtime" ] || [ "$mtime" -gt "$max_mtime" ]; then
      max_mtime="$mtime"
    fi
    rows+=("$(printf '%-20s  %s  %10s  %s' "mxtp-${target}" "$sha" "$size" "$mtime")")
  done

  # 3. Check mtime drift across targets.
  if [ -n "$min_mtime" ] && [ -n "$max_mtime" ]; then
    local drift=$((max_mtime - min_mtime))
    if [ "$drift" -gt "$MAX_MTIME_DRIFT_SEC" ]; then
      echo "error: mtime drift across canonical targets is ${drift}s (max allowed: ${MAX_MTIME_DRIFT_SEC}s)" >&2
      failures=$((failures + 1))
    fi
  fi

  if [ "$failures" -gt 0 ]; then
    echo "FAILED: dist verification failed with ${failures} error(s) in $dir" >&2
    return 1
  fi

  printf '%-20s  %-64s  %10s  %s\n' "TARGET" "SHA256" "BYTES" "MTIME"
  printf '%-20s  %-64s  %10s  %s\n' "--------------------" "----------------------------------------------------------------" "----------" "----------"
  local row
  for row in "${rows[@]}"; do
    printf '%s\n' "$row"
  done
  echo "OK: all 4 canonical targets verified in $dir (drift: $((max_mtime - min_mtime))s)"
}

if [ "$check_only" -eq 1 ]; then
  if [ -d "$out_dir" ]; then
    out_dir="$(cd -- "$out_dir" && pwd)"
  fi
  check_dist_dir "$out_dir"
  exit 0
fi

version="$(resolve_version "$version_arg")"
mkdir -p -- "$out_dir"
out_dir="$(cd -- "$out_dir" && pwd)"

tmp_files=()
bg_pids=()
tmp_logs="$(mktemp -d "${TMPDIR:-/tmp}/mixtape-build-dist-logs.XXXXXX")"
chmod 700 "$tmp_logs"

cleanup_tmps() {
  local pid f
  if [ "${#bg_pids[@]}" -gt 0 ]; then
    for pid in "${bg_pids[@]}"; do
      if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
        pkill -TERM -P "$pid" 2>/dev/null || true
        kill -TERM "$pid" 2>/dev/null || true
      fi
    done
    for pid in "${bg_pids[@]}"; do
      if [ -n "$pid" ]; then
        wait "$pid" 2>/dev/null || true
      fi
    done
  fi
  if [ "${#tmp_files[@]}" -gt 0 ]; then
    for f in "${tmp_files[@]}"; do
      if [ -n "$f" ] && [ -e "$f" ]; then
        rm -f -- "$f"
      fi
    done
  fi
  if [ -n "${tmp_logs:-}" ] && [ -d "$tmp_logs" ]; then
    rm -rf -- "$tmp_logs"
  fi
}
trap cleanup_tmps EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

echo "Building canonical mxtp targets (version=${version}) into ${out_dir}..."
cd -- "$repo_root"

target_names=()
target_go_pairs=()
target_logs=()

for spec in "${TARGET_SPECS[@]}"; do
  go_pair="${spec%%:*}"
  target="${spec##*:}"
  goos="${go_pair%/*}"
  goarch="${go_pair#*/}"
  dest="${out_dir}/mxtp-${target}"
  tmp="$(mktemp "${out_dir}/.mxtp-${target}.tmp.XXXXXX")"
  log_file="${tmp_logs}/${target}.log"
  tmp_files+=("$tmp")
  target_names+=("$target")
  target_go_pairs+=("$go_pair")
  target_logs+=("$log_file")

  (
    GOOS="$goos" GOARCH="$goarch" CGO_ENABLED=0 \
      go build -trimpath \
        -ldflags "-s -w -X github.com/n0mahd/mixtape/internal/client.Version=${version}" \
        -o "$tmp" ./cmd/mxtp &&
      chmod -- 0755 "$tmp" &&
      mv -f -- "$tmp" "$dest"
  ) >"$log_file" 2>&1 &
  bg_pids+=("$!")
done

build_failures=0
i=0
while [ "$i" -lt "${#bg_pids[@]}" ]; do
  pid="${bg_pids[$i]}"
  target="${target_names[$i]}"
  go_pair="${target_go_pairs[$i]}"
  log_file="${target_logs[$i]}"
  rc=0
  wait "$pid" || rc=$?
  echo "  -> mxtp-${target} (${go_pair})"
  if [ -s "$log_file" ]; then
    cat "$log_file"
  fi
  if [ "$rc" -ne 0 ]; then
    echo "error: build failed for mxtp-${target} (${go_pair}) (exit ${rc})" >&2
    build_failures=$((build_failures + 1))
  fi
  i=$((i + 1))
done
bg_pids=()

if [ "$build_failures" -gt 0 ]; then
  echo "FAILED: ${build_failures} target build(s) failed." >&2
  exit 1
fi

# Remove any stray non-canonical mxtp-darwin-* files or symlinks.
while IFS= read -r -d '' stray; do
  rm -f -- "$stray"
  echo "  removed stray non-canonical file: $(basename -- "$stray")"
done < <(find "$out_dir" -maxdepth 1 \( -type f -o -type l \) -name 'mxtp-darwin-*' -print0)

check_dist_dir "$out_dir"
