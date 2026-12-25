#!/usr/bin/env bash
# Runs the tests of one group, on a PC and in CI alike, and leaves their coverage
# in coverage-GROUP.out:
#
#   scripts/test-group.sh unit          needs nothing
#   scripts/test-group.sh integration   needs a container or a database
#
# internal/testgroups sorts the tests. TEST_JOBS packages run side by side
# (default 4). Every package runs; the exit code is non-zero when any failed.
set -uo pipefail
[[ $# -eq 1 && ($1 == unit || $1 == integration) ]] || { echo "usage: $0 unit|integration" >&2; exit 2; }
group=$1
cd "$(dirname "$0")/.." || exit 1
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
rm -f "coverage-$group.out"
# A test must never reach the cluster this machine's kubectl points at.
export KUBECONFIG=/dev/null
# Tests with a server of their own mostly wait, so eight run at a time. Every MySQL server takes about 4,350 of
# the machine's asynchronous requests; under the usual limit of 65,536 eight tests at a time run out of them:
#   sudo sysctl -w fs.aio-max-nr=1048576
parallel=8
if [[ $group == integration && $(cat /proc/sys/fs/aio-max-nr 2>/dev/null || echo 0) -lt 1000000 ]]; then
  parallel=4
  echo "fs.aio-max-nr is low: four tests at a time instead of eight"
fi
tags=() failed=0
# -count=1: a stored result says nothing about a container started today.
[[ $group == unit ]] || tags=(-tags=integration -count=1)
if ! go run ./internal/testgroups/testgroupsctl "$group" > "$work/plan" || [[ ! -s $work/plan ]]; then
  echo "no plan for $group" >&2
  exit 1
fi
# The unit packages that hold nothing else run in one call: go test runs them side by side itself.
if [[ $group == unit ]]; then
  awk -F'\t' '
    $2 != "all" { print; next }
    { kind = ($1 ~ /^\.\/cmd\//) ? 2 : 1; dirs[kind] = dirs[kind] $1 " "; count[kind] += $4 }
    END { for (kind in dirs) print dirs[kind] "\tall\t.\t" count[kind] }' "$work/plan" > "$work/unit"
  mv "$work/unit" "$work/plan"
fi

# test_packages LOG DIRS FLAG NAMES: cmd holds the route, role and feature-flag guards and
# counts no coverage; its unit tests run without -race.
test_packages() {
  local log=$1 dirs=() args=(-timeout 30m -parallel "$parallel")
  read -ra dirs <<< "$2"
  [[ $3 == all ]] || args+=("$3" "$4")
  [[ $group == unit && ${dirs[0]} == ./cmd/* ]] || args+=(-race)
  [[ ${dirs[0]} == ./cmd/* ]] || args+=(-cover "-coverprofile=$log.cover")
  go test "${tags[@]}" "${args[@]}" "${dirs[@]}"
}

report() {
  flock 9
  echo "::group::$(tail -1 "$1")"
  cat "$1"
  echo "::endgroup::"
}

running=0 number=0
while IFS=$'\t' read -r dirs flag names count; do
  number=$((number + 1))
  if ((running >= ${TEST_JOBS:-4})); then
    wait -n || failed=1
    running=$((running - 1))
  fi
  (
    log=$work/$number word=ok began=$SECONDS
    test_packages "$log" "$dirs" "$flag" "$names" > "$log" 2>&1 || word=FAILED
    [[ $dirs != *" "* ]] || dirs="$(wc -w <<< "$dirs") packages"
    echo "$word $dirs: $count tests, $((SECONDS - began)) s" >> "$log"
    report "$log" 9> "$work/print.lock"
    [[ $word == ok ]]
  ) &
  running=$((running + 1))
done < "$work/plan"
while ((running > 0)); do
  wait -n || failed=1
  running=$((running - 1))
done

# Packages with no test files still count, at 0%, in the coverage report.
if [[ $group == integration ]]; then
  mapfile -t untested < <(go list -tags=integration -f '{{if not .TestGoFiles}}{{if not .XTestGoFiles}}{{.ImportPath}}{{end}}{{end}}' ./internal/... ./pkg/...)
  if [[ ${#untested[@]} -gt 0 ]]; then
    go test -tags=integration -cover -coverprofile="$work/0.cover" "${untested[@]}" > /dev/null || failed=1
  fi
fi
scripts/merge-coverprofiles.sh "coverage-$group.out" "$work"/*.cover || failed=1
exit "$failed"
