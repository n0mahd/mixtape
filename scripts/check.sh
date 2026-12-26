#!/usr/bin/env bash
# Deterministic local CI gate for Mixtape (Bash 3.2+ portable, zero GitHub Actions, zero secrets).
# Runs every check in the chosen mode without short-circuiting, prints a summary
# table, and exits non-zero if any check failed.

set -euo pipefail

usage() {
  cat <<'EOF'
Usage: bash scripts/check.sh [MODE]

Modes:
  --fast                 Default. Runs scripts/check-go.sh (gofmt, go vet,
                         golangci-lint, nilaway, go test -race), desktop/
                         (go vet + go test -race), and docs freshness/link check.
  --go                   Runs only the root Go safety gates (scripts/check-go.sh).
  --touched <pkg...>     Runs gofmt, docs check, internal/core tests, plus
                         go vet and go test -race for each listed package path
                         (e.g. ./internal/client/... or internal/client). Pass
                         "desktop" to run desktop/ vet and tests.
  --full                 Runs all --fast checks plus deploy/test-install.sh
                         (on Linux).
  -h, --help             Show this help message and exit.
EOF
}

mode=""
touched_pkgs=()
include_desktop=0

while [ "$#" -gt 0 ]; do
  case "$1" in
    --fast|--full|--go)
      if [ -n "$mode" ]; then
        echo "error: specify only one mode" >&2
        usage >&2
        exit 2
      fi
      mode="$1"
      shift
      ;;
    --touched)
      if [ -n "$mode" ]; then
        echo "error: specify only one mode" >&2
        usage >&2
        exit 2
      fi
      mode="--touched"
      shift
      while [ "$#" -gt 0 ]; do
        case "$1" in
          -*)
            break
            ;;
          desktop|desktop/*|./desktop|./desktop/*)
            include_desktop=1
            ;;
          *)
            pkg="$1"
            case "$pkg" in
              ./*) ;;
              *) pkg="./$pkg" ;;
            esac
            touched_pkgs+=("$pkg")
            ;;
        esac
        shift
      done
      if [ "${#touched_pkgs[@]}" -eq 0 ] && [ "$include_desktop" -eq 0 ]; then
        echo "error: --touched requires at least one package path (or 'desktop')" >&2
        usage >&2
        exit 2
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

if [ -z "$mode" ]; then
  mode="--fast"
fi

script_dir="$(cd "$(dirname "$0")" && pwd)"
repo_root="$(cd "$script_dir/.." && pwd)"
cd "$repo_root"

MIXTAPE_GO_TEST_P="${MIXTAPE_GO_TEST_P:-4}"
export MIXTAPE_GO_TEST_P

tmp_runtime="$(mktemp -d "${TMPDIR:-/tmp}/mixtape-check-runtime.XXXXXX")"
chmod 700 "$tmp_runtime"
export XDG_RUNTIME_DIR="$tmp_runtime"

owned_gotmp=""
if [ -z "${GOTMPDIR:-}" ]; then
  gotmp_base="${XDG_CACHE_HOME:-$HOME/.cache}/mixtape-gotmp"
  owned_gotmp="${gotmp_base}/run-$$"
  mkdir -p "$owned_gotmp"
  chmod 700 "$owned_gotmp"
  export GOTMPDIR="$owned_gotmp"
fi

cleanup() {
  if [ -n "${tmp_runtime:-}" ]; then
    rm -rf "$tmp_runtime"
  fi
  if [ -n "${owned_gotmp:-}" ]; then
    rm -rf "$owned_gotmp"
    rmdir "$(dirname "$owned_gotmp")" 2>/dev/null || true
  fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

check_names=()
check_statuses=()
check_durations=()
failures=0

run_check() {
  local name="$1"
  shift
  local start end elapsed status
  echo ""
  echo "==> [$name] $*"
  start="$(date +%s)"
  if "$@"; then
    status="PASS"
  else
    status="FAIL"
    failures=$((failures + 1))
  fi
  end="$(date +%s)"
  elapsed=$((end - start))
  check_names+=("$name")
  check_statuses+=("$status")
  check_durations+=("${elapsed}s")
}

skip_check() {
  local name="$1"
  local reason="$2"
  echo ""
  echo "==> [$name] SKIP ($reason)"
  check_names+=("$name")
  check_statuses+=("SKIP")
  check_durations+=("0s")
}

check_gofmt() {
  local unformatted
  unformatted="$(
    find . \
      -path './.git' -prune -o \
      -path './target' -prune -o \
      -path './vendor' -prune -o \
      -path './e2e/node_modules' -prune -o \
      -path './video/node_modules' -prune -o \
      -name '*.go' -type f -exec gofmt -l {} +
  )"
  if [ -n "$unformatted" ]; then
    echo "Unformatted Go files (run: gofmt -w <files>):" >&2
    printf '%s\n' "$unformatted" >&2
    return 1
  fi
}

check_desktop_vet() {
  if [ "$(uname -s)" = "Linux" ]; then
    (cd "$repo_root/desktop" && go vet -tags novulkan ./...)
  else
    (cd "$repo_root/desktop" && go vet ./...)
  fi
}

check_desktop_test() {
  if [ "$(uname -s)" = "Linux" ]; then
    (cd "$repo_root/desktop" && go test -tags novulkan -race -p "$MIXTAPE_GO_TEST_P" -count=1 ./...)
  else
    (cd "$repo_root/desktop" && go test -race -p "$MIXTAPE_GO_TEST_P" -count=1 ./...)
  fi
}

run_desktop_checks() {
  run_check "desktop-vet" check_desktop_vet
  run_check "desktop-test" check_desktop_test
}

case "$mode" in
  --go)
    run_check "go" bash "$script_dir/check-go.sh"
    ;;
  --fast)
    run_check "go" bash "$script_dir/check-go.sh"
    run_desktop_checks
    run_check "docs" node docs/build.mjs --check
    ;;
  --touched)
    run_check "gofmt" check_gofmt
    run_check "docs" node docs/build.mjs --check
    run_check "test-core" go test -race -p "$MIXTAPE_GO_TEST_P" -count=1 ./internal/core/...
    if [ "${#touched_pkgs[@]}" -gt 0 ]; then
      run_check "vet-touched" go vet "${touched_pkgs[@]}"
      run_check "test-touched" go test -race -p "$MIXTAPE_GO_TEST_P" -count=1 "${touched_pkgs[@]}"
    fi
    if [ "$include_desktop" -eq 1 ]; then
      run_desktop_checks
    fi
    ;;
  --full)
    run_check "go" bash "$script_dir/check-go.sh"
    run_desktop_checks
    run_check "docs" node docs/build.mjs --check
    if [ "$(uname -s)" = "Linux" ]; then
      run_check "test-install" bash deploy/test-install.sh
    else
      skip_check "test-install" "Linux only"
    fi
    ;;
esac

echo ""
echo "========================================"
echo "Check summary ($mode)"
echo "----------------------------------------"
i=0
while [ "$i" -lt "${#check_names[@]}" ]; do
  printf "  %-20s %-6s %s\n" "${check_names[$i]}" "${check_statuses[$i]}" "${check_durations[$i]}"
  i=$((i + 1))
done
echo "========================================"

if [ "$failures" -gt 0 ]; then
  echo "FAILED: $failures check(s) failed." >&2
  exit 1
fi

echo "OK: all checks passed."
