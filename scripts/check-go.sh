#!/usr/bin/env bash
# Deterministic local Go safety gate for Mixtape (Bash 3.2+ portable).
# Runs gofmt, go vet, golangci-lint, nilaway, and go test -race without
# short-circuiting, prints a summary table, and exits non-zero if any failed.

set -euo pipefail

script_dir="$(cd "$(dirname "$0")" && pwd)"
repo_root="$(cd "$script_dir/.." && pwd)"
cd "$repo_root"

NILAWAY_VERSION="v0.0.0-20261219224529-b6c9e6a8ff7a"
MIXTAPE_GO_TEST_P="${MIXTAPE_GO_TEST_P:-4}"
MIXTAPE_LINT_CONCURRENCY="${MIXTAPE_LINT_CONCURRENCY:-4}"

tmp_runtime="$(mktemp -d "${TMPDIR:-/tmp}/mixtape-check-go-runtime.XXXXXX")"
chmod 700 "$tmp_runtime"
export XDG_RUNTIME_DIR="$tmp_runtime"

tmp_logs="$(mktemp -d "${TMPDIR:-/tmp}/mixtape-check-go-logs.XXXXXX")"
chmod 700 "$tmp_logs"

owned_gotmp=""
if [ -z "${GOTMPDIR:-}" ]; then
  gotmp_base="${XDG_CACHE_HOME:-$HOME/.cache}/mixtape-gotmp"
  owned_gotmp="${gotmp_base}/run-$$"
  mkdir -p "$owned_gotmp"
  chmod 700 "$owned_gotmp"
  export GOTMPDIR="$owned_gotmp"
fi

bg_pids=()
cleanup() {
  local pid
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
  if [ -n "${tmp_logs:-}" ]; then
    rm -rf "$tmp_logs"
  fi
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

parallel_names=()
parallel_cmds=()
parallel_logs=()
parallel_status_files=()

start_parallel_check() {
  local name="$1"
  local fn="$2"
  local log_file="${tmp_logs}/${name}.log"
  local status_file="${tmp_logs}/${name}.status"
  parallel_names+=("$name")
  parallel_cmds+=("$fn")
  parallel_logs+=("$log_file")
  parallel_status_files+=("$status_file")

  (
    start="$(date +%s)"
    rc=0
    "$fn" >"$log_file" 2>&1 || rc=$?
    end="$(date +%s)"
    elapsed=$((end - start))
    printf '%s %s\n' "$rc" "$elapsed" >"$status_file"
    exit "$rc"
  ) &
  bg_pids+=("$!")
}

wait_parallel_checks() {
  local i=0
  local pid name cmd log_file status_file rc elapsed status
  while [ "$i" -lt "${#bg_pids[@]}" ]; do
    pid="${bg_pids[$i]}"
    name="${parallel_names[$i]}"
    cmd="${parallel_cmds[$i]}"
    log_file="${parallel_logs[$i]}"
    status_file="${parallel_status_files[$i]}"
    wait "$pid" || true

    rc=1
    elapsed=0
    if [ -f "$status_file" ]; then
      read -r rc elapsed <"$status_file" || true
    fi

    echo ""
    echo "==> [$name] $cmd"
    if [ -s "$log_file" ]; then
      cat "$log_file"
    fi

    if [ "$rc" -eq 0 ]; then
      status="PASS"
    else
      status="FAIL"
      failures=$((failures + 1))
    fi
    check_names+=("$name")
    check_statuses+=("$status")
    check_durations+=("${elapsed}s")
    i=$((i + 1))
  done
  bg_pids=()
}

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

check_gofmt() {
  if ! command -v gofmt >/dev/null 2>&1; then
    echo "error: gofmt not found on PATH (run: mise trust && mise install)" >&2
    return 1
  fi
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

check_go_vet() {
  if ! command -v go >/dev/null 2>&1; then
    echo "error: go not found on PATH (run: mise trust && mise install)" >&2
    return 1
  fi
  go vet ./...
}

check_golangci_lint() {
  if ! command -v golangci-lint >/dev/null 2>&1; then
    echo "error: golangci-lint not found on PATH (run: mise trust && mise install)" >&2
    return 1
  fi
  golangci-lint run --concurrency="$MIXTAPE_LINT_CONCURRENCY" ./...
}

resolve_nilaway() {
  if command -v nilaway >/dev/null 2>&1; then
    command -v nilaway
    return 0
  fi
  if command -v go >/dev/null 2>&1; then
    local gobin gopath
    gobin="$(go env GOBIN 2>/dev/null || true)"
    if [ -n "$gobin" ] && [ -x "$gobin/nilaway" ]; then
      printf '%s\n' "$gobin/nilaway"
      return 0
    fi
    gopath="$(go env GOPATH 2>/dev/null || true)"
    if [ -n "$gopath" ] && [ -x "$gopath/bin/nilaway" ]; then
      printf '%s\n' "$gopath/bin/nilaway"
      return 0
    fi
  fi
  return 1
}

check_nilaway() {
  local nilaway_bin
  if ! nilaway_bin="$(resolve_nilaway)"; then
    echo "error: nilaway not found on PATH or GOPATH/bin." >&2
    echo "Install via: mise trust && mise install" >&2
    echo "Or directly: go install go.uber.org/nilaway/cmd/nilaway@${NILAWAY_VERSION}" >&2
    return 1
  fi
  "$nilaway_bin" -include-pkgs=github.com/n0mahd/mixtape ./...
}

check_go_test_race() {
  if ! command -v go >/dev/null 2>&1; then
    echo "error: go not found on PATH (run: mise trust && mise install)" >&2
    return 1
  fi
  go test -race -p "$MIXTAPE_GO_TEST_P" -count=1 ./...
}

start_parallel_check "gofmt" check_gofmt
start_parallel_check "go-vet" check_go_vet
start_parallel_check "golangci-lint" check_golangci_lint
start_parallel_check "nilaway" check_nilaway
wait_parallel_checks

run_check "go-test-race" check_go_test_race

echo ""
echo "========================================"
echo "Go check summary"
echo "----------------------------------------"
i=0
while [ "$i" -lt "${#check_names[@]}" ]; do
  printf "  %-20s %-6s %s\n" "${check_names[$i]}" "${check_statuses[$i]}" "${check_durations[$i]}"
  i=$((i + 1))
done
echo "========================================"

if [ "$failures" -gt 0 ]; then
  echo "FAILED: $failures Go check(s) failed." >&2
  exit 1
fi

echo "OK: all Go checks passed."
