#!/usr/bin/env bash
# Runs each test file in its own `deno test` invocation. This avoids
# cross-file subprocess + testcontainer contention that causes ECONNRESET
# flakes when the whole suite runs in one `deno test test/` call.
#
# A failed file is retried up to RETRIES times (default 2). The exit code
# is non-zero only when a file fails on every attempt.
#
# Usage:
#   ./scripts/run-tests.sh                 # default
#   RETRIES=3 ./scripts/run-tests.sh       # more tries per file
#   PATTERN=db_unit ./scripts/run-tests.sh # only files matching the pattern

set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
DENO_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
cd "$DENO_DIR"

RETRIES="${RETRIES:-2}"
PATTERN="${PATTERN:-}"

PASS=0
FAIL=0
FAILED_FILES=()
START=$(date +%s)

run_file() {
  local f="$1"
  for attempt in $(seq 1 "$RETRIES"); do
    # DENO_TEST_FLAGS threads extra flags into every per-file run.
    # DENO_COVERAGE_DIR collects coverage into a SEPARATE subdir per file:
    # `deno test --coverage=<dir>` clears <dir> on start, so a shared dir
    # across these per-file processes keeps only the last file's profile.
    # Merge afterwards with `deno coverage <dir>/* --lcov`.
    local covflag=""
    if [ -n "${DENO_COVERAGE_DIR:-}" ]; then
      covflag="--coverage=${DENO_COVERAGE_DIR}/$(basename "$f" .test.ts)"
    fi
    # shellcheck disable=SC2086
    if deno test --allow-all --no-check --unstable-worker-options --quiet ${DENO_TEST_FLAGS:-} $covflag "$f" > /tmp/dt-out.log 2>&1; then
      if [ "$attempt" -gt 1 ]; then
        printf "  ✓ %s (passed on attempt %d)\n" "${f#test/}" "$attempt"
      else
        printf "  ✓ %s\n" "${f#test/}"
      fi
      return 0
    fi
    printf "  ⟳ %s (attempt %d/%d failed, retrying)\n" "${f#test/}" "$attempt" "$RETRIES" >&2
  done
  printf "  ✗ %s (failed %d/%d attempts)\n" "${f#test/}" "$RETRIES" "$RETRIES"
  tail -20 /tmp/dt-out.log | sed 's/^/      /' >&2
  return 1
}

for f in test/*.test.ts; do
  if [ -n "$PATTERN" ] && ! echo "$f" | grep -q "$PATTERN"; then
    continue
  fi
  if run_file "$f"; then
    PASS=$((PASS + 1))
  else
    FAIL=$((FAIL + 1))
    FAILED_FILES+=("$f")
  fi
done

# A worker stopped while it writes its coverage profile leaves a file that is
# empty or cut short, and `deno coverage` refuses the whole directory over it.
# Each request of a function runs in its own short-lived worker (EXC-336), so
# that happens; the profile of a worker that was killed holds nothing worth
# keeping. Drop every profile that is not valid JSON.
if [[ -n "${DENO_COVERAGE_DIR:-}" && -d "$DENO_COVERAGE_DIR" ]]; then
  while IFS= read -r -d '' profile; do
    python3 -c 'import json, sys; json.load(open(sys.argv[1]))' "$profile" 2>/dev/null || rm -f "$profile"
  done < <(find "$DENO_COVERAGE_DIR" -name '*.json' -print0)
fi

END=$(date +%s)
echo
echo "=== summary ==="
echo "files: $PASS passed, $FAIL failed (elapsed $((END - START))s, RETRIES=$RETRIES)"
if [ "$FAIL" -gt 0 ]; then
  echo "still failing after $RETRIES attempts:"
  for f in "${FAILED_FILES[@]}"; do echo "  - ${f#test/}"; done
fi
exit "$FAIL"
