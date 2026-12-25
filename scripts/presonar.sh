#!/usr/bin/env bash
# Pre-push check for the SonarCloud rules that fail our PRs (see docs/presonar.md)
# Linux only: needs GNU coreutils (sha256sum) and the linux-amd64 golangci-lint build..
#   scripts/presonar.sh               lint the lines this branch changed (about 1-3 min)
#   scripts/presonar.sh --selftest    check the lint config against its fixtures
#   scripts/presonar.sh --coverage    also run unit tests and gate new-code coverage at 80%
# BASE=origin/main overrides the comparison point.
set -euo pipefail

BASE="${BASE:-origin/main}"
SELF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(git rev-parse --show-toplevel)"
CACHE="${PRESONAR_CACHE:-$HOME/.cache/presonar}"
LINT_VERSION=2.15.0
LINT_SHA256=9b7fe6a6bf6334b98decf8d86b11415ea7889afdabdd1959fdce23af2a9ebcea
COVERAGE=0
[ "${1:-}" = "--coverage" ] && COVERAGE=1

install_lint() {
  local dir="$CACHE/golangci-lint-$LINT_VERSION-linux-amd64"
  if [ ! -x "$dir/golangci-lint" ]; then
    mkdir -p "$CACHE"
    local tgz="$CACHE/golangci-lint-$LINT_VERSION.tar.gz"
    curl -fsSL -o "$tgz" "https://github.com/golangci/golangci-lint/releases/download/v$LINT_VERSION/golangci-lint-$LINT_VERSION-linux-amd64.tar.gz"
    echo "$LINT_SHA256  $tgz" | sha256sum -c - >&2
    tar -xzf "$tgz" -C "$CACHE"
  fi
  echo "$dir/golangci-lint"
}

cd "$ROOT"
if [ "${1:-}" = "--selftest" ]; then
  LINT="$(install_lint)" "$SELF/presonar/test_go_config.sh"
  "$SELF/presonar/test_e2e.sh"
  exit
fi
git rev-parse --verify -q "$BASE" >/dev/null || { echo "presonar: $BASE not found; run git fetch origin main" >&2; exit 2; }
MERGE_BASE="$(git merge-base "$BASE" HEAD)"
# Read whole, not through "grep -q": it leaves early, git dies of the closed pipe, and pipefail calls that "none".
if [ -z "$(git diff --name-only "$MERGE_BASE" -- 'server-go/*.go')" ]; then
  echo "presonar: no Go changes against $BASE"
  exit 0
fi

LINT="$(install_lint)"
status=0
echo "presonar: lint changed lines against $BASE"
(cd server-go && "$LINT" run -c .golangci-presonar.yml --new-from-rev "$MERGE_BASE") || status=1

if [ "$COVERAGE" = 1 ]; then
  echo "presonar: unit tests with coverage"
  (cd server-go && go test -count=1 -coverprofile="$CACHE/unit.cover" ./... >/dev/null) || status=1
  python3 "$SELF/presonar/newcov.py" --format go --profile "$CACHE/unit.cover" --base "$BASE" || status=1
fi
exit $status
