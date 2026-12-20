#!/usr/bin/env bash
# Deterministic local CI gate for Mixtape (zero GitHub Actions, zero secrets).
# Runs every check in the chosen mode without short-circuiting, prints a summary
# table, and exits non-zero if any check failed.

set -euo pipefail

usage() {
  cat <<'EOF'
Usage: bash scripts/check.sh [MODE]

Modes:
  --fast                 Default (<2 min). Runs fmt, desktop lockfile metadata,
                         workspace clippy, docs freshness/link check,
                         mixtape-core + mixtape-client tests, and Go checks
                         (when go.mod and go are present).
  --go                   Runs only the Go safety gates (scripts/check-go.sh):
                         gofmt, go vet, golangci-lint, nilaway, and go test -race.
  --touched <crate...>   Runs fmt, docs check, mixtape-core tests, plus clippy
                         and tests for each listed crate. Pass "desktop" to run
                         desktop/ clippy and tests instead of -p desktop.
  --full                 Runs all --fast checks (with full workspace tests
                         replacing the core+client subset), doc tests,
                         cargo-deny (if installed), deploy/test-install.sh (on
                         Linux), desktop/ clippy and tests, and Go checks
                         (when go.mod and go are present).
  -h, --help             Show this help message and exit.
EOF
}

mode=""
touched_crates=()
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
          desktop)
            include_desktop=1
            ;;
          *)
            touched_crates+=("$1")
            ;;
        esac
        shift
      done
      if [ "${#touched_crates[@]}" -eq 0 ] && [ "$include_desktop" -eq 0 ]; then
        echo "error: --touched requires at least one crate name (or 'desktop')" >&2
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

tmp_runtime="$(mktemp -d "${TMPDIR:-/tmp}/mixtape-check-runtime.XXXXXX")"
chmod 700 "$tmp_runtime"
trap 'rm -rf "$tmp_runtime"' EXIT
export XDG_RUNTIME_DIR="$tmp_runtime"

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

check_desktop_metadata() {
  cargo metadata --locked --manifest-path desktop/Cargo.toml --format-version 1 > /dev/null
}

run_desktop_checks() {
  run_check "clippy-desktop" cargo clippy --manifest-path desktop/Cargo.toml --all-targets --locked -- -D warnings
  run_check "test-desktop" cargo test --manifest-path desktop/Cargo.toml --locked
}

run_go_checks_if_present() {
  if [ -f go.mod ]; then
    if command -v go >/dev/null 2>&1; then
      run_check "go" bash "$script_dir/check-go.sh"
    else
      skip_check "go" "go not installed"
    fi
  fi
}

case "$mode" in
  --go)
    run_check "go" bash "$script_dir/check-go.sh"
    ;;
  --fast)
    run_check "fmt" cargo fmt --all --check
    run_check "desktop-metadata" check_desktop_metadata
    run_check "clippy-workspace" cargo clippy --workspace --all-targets --locked -- -D warnings
    run_check "docs" node docs/build.mjs --check
    run_check "test-core-client" cargo test -p mixtape-core -p mixtape-client --locked
    run_go_checks_if_present
    ;;
  --touched)
    run_check "fmt" cargo fmt --all --check
    run_check "docs" node docs/build.mjs --check
    core_in_touched=0
    if [ "${#touched_crates[@]}" -gt 0 ]; then
      for crate in "${touched_crates[@]}"; do
        if [ "$crate" = "mixtape-core" ]; then
          core_in_touched=1
          break
        fi
      done
    fi
    if [ "$core_in_touched" -eq 0 ]; then
      run_check "test-core" cargo test -p mixtape-core --locked
    fi
    if [ "${#touched_crates[@]}" -gt 0 ]; then
      pkg_args=()
      for crate in "${touched_crates[@]}"; do
        pkg_args+=("-p" "$crate")
      done
      run_check "clippy-touched" cargo clippy --all-targets --locked "${pkg_args[@]}" -- -D warnings
      run_check "test-touched" cargo test --locked "${pkg_args[@]}"
    fi
    if [ "$include_desktop" -eq 1 ]; then
      run_desktop_checks
    fi
    ;;
  --full)
    run_check "fmt" cargo fmt --all --check
    run_check "desktop-metadata" check_desktop_metadata
    run_check "clippy-workspace" cargo clippy --workspace --all-targets --locked -- -D warnings
    run_check "docs" node docs/build.mjs --check
    if cargo nextest --version >/dev/null 2>&1; then
      run_check "test-workspace" cargo nextest run --workspace --locked
    else
      run_check "test-workspace" cargo test --workspace --locked
    fi
    run_check "test-doc" cargo test --doc --workspace --locked
    if cargo deny --version >/dev/null 2>&1; then
      run_check "deny" cargo deny --all-features --locked check
    else
      skip_check "deny" "cargo-deny not installed"
    fi
    if [ "$(uname -s)" = "Linux" ]; then
      run_check "test-install" bash deploy/test-install.sh
    else
      skip_check "test-install" "Linux only"
    fi
    run_desktop_checks
    run_go_checks_if_present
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
