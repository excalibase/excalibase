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
alone=" ${SHARD_ALONE-./internal/dockerapps} "
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
rc=0 unit=0 profiles=()
# go test starts each test binary through this, so a unit can say how long it compiled before its first one.
# shellcheck disable=SC2016 # expanded by the script it writes
printf '#!/bin/sh\n[ -e "$SHARD_FIRST_BINARY" ] || date +%%s > "$SHARD_FIRST_BINARY"\nexec "$@"\n' > "$work/first-binary"
chmod +x "$work/first-binary"

run_unit() {
  local unit=$1 pkgs=$2 count=$3 started=$SECONDS status=0 epoch compiled=
  shift 3
  epoch=$(date +%s)
  # shellcheck disable=SC2086
  SHARD_FIRST_BINARY="$work/$unit.first" go test -exec "$work/first-binary" "$@" $pkgs > "$work/$unit.log" 2>&1 || status=1
  [[ ! -s "$work/$unit.first" ]] || compiled=", first test binary after $(($(< "$work/$unit.first") - epoch)) s"
  echo "$status" > "$work/$unit.rc"
  {
    flock 9
    echo "::group::shard $shard unit $unit: $pkgs ($count tests), $((SECONDS - started)) s$compiled"
    cat "$work/$unit.log"
    echo "::endgroup::"
    [[ $status -eq 0 ]] || echo "unit $unit FAILED: $pkgs"
  } 9> "$work/print.lock"
}

start_unit() {
  local most=$1 pkgs=$2 regex=$3 count=$4
  unit=$((unit + 1))
  while (($(jobs -rp | wc -l) >= most)); do wait -n || true; done
  echo "starting unit $unit: $pkgs ($count tests)"
  # -count=1: a build cache kept from an earlier run also holds test results, and those must never stand in for a run.
  run_unit "$unit" "$pkgs" "$count" -tags=integration -race -cover "-coverprofile=coverage-$shard-$unit.out" \
    -count=1 -timeout 20m -run "$regex" < /dev/null &
}

last=()
while IFS=$'\t' read -r _ pkgs regex count; do
  together=()
  for pkg in $pkgs; do
    if [[ $alone == *" $pkg "* ]]; then last+=("$pkg"$'\t'"$regex"); else together+=("$pkg"); fi
  done
  [[ ${#together[@]} -eq 0 ]] || start_unit "$side" "${together[*]}" "$regex" "$count"
done <<< "$plan"
for entry in "${last[@]}"; do start_unit 1 "${entry%%$'\t'*}" "${entry#*$'\t'}" "its"; done
wait
for ((i = 1; i <= unit; i++)); do
  # A unit that left no result did not finish, which is a failure too.
  [[ $(cat "$work/$i.rc" 2>/dev/null) == 0 ]] || rc=1
  [[ -s coverage-$shard-$i.out ]] && profiles+=("coverage-$shard-$i.out")
done
[[ ${#profiles[@]} -gt 0 ]] || { echo "no coverage written" >&2; exit 1; }
"$here/merge-coverprofiles.sh" "coverage-$shard.out" "${profiles[@]}" || rc=1
rm -f "${profiles[@]}"
exit $rc
