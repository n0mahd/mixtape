#!/usr/bin/env bash
# Deterministic local Go safety gate for Mixtape (Bash 3.2+ portable).
# Runs gofmt, go vet, golangci-lint, nilaway, and go test -race without
# short-circuiting, prints a summary table, and exits non-zero if any failed.

set -euo pipefail

script_dir="$(cd "$(dirname "$0")" && pwd)"
repo_root="$(cd "$script_dir/.." && pwd)"
cd "$repo_root"

NILAWAY_VERSION="v0.0.0-20261219224529-b6c9e6a8ff7a"

tmp_runtime="$(mktemp -d "${TMPDIR:-/tmp}/mixtape-check-go-runtime.XXXXXX")"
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
  golangci-lint run ./...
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
  go test -race -count=1 ./...
}

run_check "gofmt" check_gofmt
run_check "go-vet" check_go_vet
run_check "golangci-lint" check_golangci_lint
run_check "nilaway" check_nilaway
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
