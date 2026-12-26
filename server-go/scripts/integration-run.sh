#!/usr/bin/env bash
# Runs shard SHARD of TOTAL of the integration suite from the plan that
# integration-shard.sh prints, with -race and -cover, and leaves the merged
# coverage in coverage-SHARD.out. Every unit runs; the exit code is non-zero
# when any failed.
set -uo pipefail
[[ $# -eq 2 ]] || { echo "usage: $0 SHARD TOTAL" >&2; exit 2; }
shard=$1 total=$2
here=$(cd "$(dirname "$0")" && pwd)
cd "$here/.."
plan=$("$here/integration-shard.sh" "$shard" "$total") || { echo "no plan for shard $shard" >&2; exit 1; }
[[ -n $plan ]] || { echo "shard $shard has no tests" >&2; exit 1; }
rm -f "coverage-$shard".out "coverage-$shard"-*.out
# Most of a unit's time is waiting for containers, so SHARD_SIDE_BY_SIDE units (default 3) run at once. Each writes
# its own profile and log; a log is printed whole when its unit ends, never mixed with another's.
# The SHARD_ALONE packages hold tests that must answer within a set time, so they run after the others, one at a time.
side=${SHARD_SIDE_BY_SIDE:-3}
[[ $side =~ ^[1-9][0-9]*$ ]] || { echo "SHARD_SIDE_BY_SIDE must be a number of units" >&2; exit 2; }
alone=" ${SHARD_ALONE-./internal/apidiff ./internal/dockerapps} "
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
rc=0 unit=0 profiles=()

run_unit() {
  local unit=$1 pkgs=$2 count=$3 started=$SECONDS status=0
  shift 3
  # shellcheck disable=SC2086
  go test "$@" $pkgs > "$work/$unit.log" 2>&1 || status=1
  echo "$status" > "$work/$unit.rc"
  {
    flock 9
    echo "::group::shard $shard unit $unit: $pkgs ($count tests), $((SECONDS - started)) s"
    cat "$work/$unit.log"
    echo "::endgroup::"
    [[ $status -eq 0 ]] || echo "unit $unit FAILED: $pkgs"
  } 9> "$work/print.lock"
}

start_unit() {
  local most=$1 kind=$2 pkgs=$3 regex=$4 count=$5 args
  unit=$((unit + 1))
  args=(-tags=integration -race -cover "-coverprofile=coverage-$shard-$unit.out" -timeout 20m)
  [[ $kind != run ]] || args+=(-run "$regex")
  while (($(jobs -rp | wc -l) >= most)); do wait -n || true; done
  echo "starting unit $unit: $pkgs ($count tests)"
  run_unit "$unit" "$pkgs" "$count" "${args[@]}" < /dev/null &
}

last=()
while IFS=$'\t' read -r kind pkgs regex count; do
  if [[ $kind == run ]]; then
    if [[ $alone == *" $pkgs "* ]]; then last+=("$pkgs"$'\t'"$regex"$'\t'"$count"); else start_unit "$side" run "$pkgs" "$regex" "$count"; fi
    continue
  fi
  together=()
  for pkg in $pkgs; do
    if [[ $alone == *" $pkg "* ]]; then last+=("$pkg"$'\t'$'\t'all); else together+=("$pkg"); fi
  done
  [[ ${#together[@]} -eq 0 ]] || start_unit "$side" pkgs "${together[*]}" "" "$regex"
done <<< "$plan"
for entry in "${last[@]}"; do
  pkgs=${entry%%$'\t'*} regex=${entry#*$'\t'} count=${entry##*$'\t'}
  regex=${regex%$'\t'*} kind=run
  [[ -n $regex ]] || kind=pkgs
  start_unit 1 "$kind" "$pkgs" "$regex" "$count"
done
wait
for ((i = 1; i <= unit; i++)); do
  # A unit that left no result did not finish, which is a failure too.
  [[ $(cat "$work/$i.rc" 2>/dev/null) == 0 ]] || rc=1
  [[ -s coverage-$shard-$i.out ]] && profiles+=("coverage-$shard-$i.out")
done
# Packages with no test files still count, at 0%, in the coverage report; shard 1 compiles them.
if [[ $shard -eq 1 ]]; then
  untested=$(go list -tags=integration -f '{{if not .TestGoFiles}}{{if not .XTestGoFiles}}{{.ImportPath}}{{end}}{{end}}' ./internal/... ./pkg/...) || rc=1
  if [[ -n $untested ]]; then
    echo "::group::shard $shard: packages without tests"
    # shellcheck disable=SC2086
    go test -tags=integration -race -cover -coverprofile=coverage-1-untested.out -timeout 12m $untested || rc=1
    echo "::endgroup::"
    [[ -s coverage-1-untested.out ]] && profiles+=(coverage-1-untested.out)
  fi
fi
[[ ${#profiles[@]} -gt 0 ]] || { echo "no coverage written" >&2; exit 1; }
"$here/merge-coverprofiles.sh" "coverage-$shard.out" "${profiles[@]}" || rc=1
rm -f "${profiles[@]}"
exit $rc
