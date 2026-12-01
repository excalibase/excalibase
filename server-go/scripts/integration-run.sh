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
rc=0 unit=0 profiles=()
while IFS=$'\t' read -r kind pkgs regex count; do
  unit=$((unit + 1))
  profile="coverage-$shard-$unit.out"
  args=(-tags=integration -race -cover "-coverprofile=$profile" -timeout 12m)
  if [[ $kind == run ]]; then args+=(-run "$regex"); else count=$regex; fi
  echo "::group::shard $shard unit $unit: $pkgs ($count tests)"
  # shellcheck disable=SC2086
  go test "${args[@]}" $pkgs || rc=1
  echo "::endgroup::"
  [[ -s $profile ]] && profiles+=("$profile")
done <<< "$plan"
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
