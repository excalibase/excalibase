#!/usr/bin/env bash
# Pins what check-coverage-files.sh says for a missing or empty coverage file,
# and that it never fails the step.
set -uo pipefail
script="$(cd "$(dirname "$0")" && pwd)/check-coverage-files.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
cd "$work"
mkdir -p server-go deno-server/coverage frontend/coverage

fail() { echo "FAIL: $1"; exit 1; }
run() { : >"$work/summary"; GITHUB_STEP_SUMMARY="$work/summary" bash "$script" "$@" 2>&1; }

printf 'mode: set\na.go:1.1,2.2 1 1\n' >server-go/coverage.out
printf 'SF:a.ts\nend_of_record\n' >deno-server/coverage/lcov.info
printf 'SF:b.ts\nend_of_record\n' >frontend/coverage/lcov.info
out=$(run true true true) || fail "all present: step must succeed"
grep -q '::error' <<<"$out" && fail "all present: no error expected"

: >frontend/coverage/lcov.info
out=$(run true true true) || fail "empty frontend lcov: step must succeed"
grep -q '::error title=no coverage file::Frontend' <<<"$out" || fail "empty frontend lcov must be an error annotation"
grep -q 'Frontend' summary || fail "empty frontend lcov must reach the step summary"

printf 'SF:b.ts\nend_of_record\n' >frontend/coverage/lcov.info
rm server-go/coverage.out
out=$(run true true true) || fail "missing Go profile: step must succeed"
grep -q '::error title=no coverage file::Go' <<<"$out" || fail "missing Go profile with Go expected must be an error"
out=$(run false true true) || fail "Go not expected: step must succeed"
grep -q '::notice' <<<"$out" && ! grep -q '::error' <<<"$out" || fail "Go not expected must be a notice only"
printf 'mode: set\n' >server-go/coverage.out
out=$(run true true true) || fail "header-only Go profile: step must succeed"
grep -q '::error title=no coverage file::Go' <<<"$out" || fail "a Go profile with only its header must count as empty"

printf 'mode: set\na.go:1.1,2.2 1 1\n' >server-go/coverage.out
: >deno-server/coverage/lcov.info
out=$(run true true true) || fail "empty Deno lcov: step must succeed"
grep -q '::error title=no coverage file::Deno' <<<"$out" || fail "empty Deno lcov must be an error annotation"
grep -q 'Deno' summary || fail "empty Deno lcov must reach the step summary"

# A frontend-only change does not run the Deno job: its missing lcov is a notice, not an error.
rm deno-server/coverage/lcov.info
out=$(run false true false) || fail "Deno not expected: step must succeed"
grep -q '::error' <<<"$out" && fail "Deno not expected must not be an error"
grep -q '::notice.*Deno' <<<"$out" || fail "Deno not expected must be a notice"
echo "ok"
