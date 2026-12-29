#!/usr/bin/env bash
# The Go test jobs of ci.yml: the matrix, the job name, the planner's total and the coverage check agree on the number of
# integration shards, and the required check is red for every way a job before it can end that is not success.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
workflow="$root/.github/workflows/ci.yml"
shards=8
failures=0
check() {
  local name=$1 expected=$2 actual=$3
  if [[ $expected == "$actual" ]]; then echo "ok   $name"; else echo "FAIL $name: expected '$expected', got '$actual'"; failures=$((failures + 1)); fi
}

# job_field JOB FIELD [STEP]: matrix KEY | name | if | needs | env | run | runs | continue
job_field() {
  python3 -I - "$workflow" "$@" <<'PY'
import sys, yaml
jobs = yaml.safe_load(open(sys.argv[1]))["jobs"]
job, field = jobs.get(sys.argv[2], {}), sys.argv[3]
steps = job.get("steps", [])
def step(name):
    return next((s for s in steps if s.get("name") == name), {})
if field == "matrix":
    print(",".join(str(v) for v in job.get("strategy", {}).get("matrix", {}).get(sys.argv[4], [])))
elif field in ("name", "if"):
    print(job.get(field, ""))
elif field == "needs":
    print(",".join(job.get("needs", [])))
elif field == "env":
    print("\n".join(f"{k}={v}" for k, v in step(sys.argv[4]).get("env", {}).items()))
elif field == "run":
    print(step(sys.argv[4]).get("run", "exit 99"))
elif field == "runs":
    print("\n".join(str(s.get("run", "")) for s in steps))
elif field == "continue":
    print(bool(job.get("continue-on-error")))
PY
}

check "the matrix starts $shards shards" "$(seq -s, 1 $shards)" "$(job_field go-integration-shard matrix shard)"
check "the job name says $shards" "Go Integration shard \${{ matrix.shard }}/$shards" "$(job_field go-integration-shard name)"
check "every shard plans for $shards" 1 "$(job_field go-integration-shard runs | grep -c "scripts/integration-run.sh \${{ matrix.shard }} $shards ")"
check "the lint proves the cover of $shards shards" 1 "$(job_field go-lint runs | grep -c "scripts/integration-shard-check.sh $shards\$")"
check "the lint runs this test" 1 "$(job_field go-lint runs | grep -c 'scripts/ci_workflow_test.sh')"
check "a shard may not ignore a failure" False "$(job_field go-integration-shard continue)"

# The required check "Go Integration (testcontainers)". A skipped job counts as passing, so it must run whenever the
# run is cancelled or the change detection broke, and be red then.
gate_name="Lint, unit tests and every shard passed"
condition=$(job_field go-integration if)
check "the required check also runs when the run is cancelled or change detection broke" 1 \
  "$(grep -c "^\${{ always() && (needs.changes.result != 'success' || " <<<"$condition")"
check "its step gets the four results" "CHANGES=\${{ needs.changes.result }} LINT=\${{ needs.go-lint.result }} SHARDS=\${{ needs.go-integration-shard.result }} UNIT=\${{ needs.go-test.result }}" \
  "$(job_field go-integration env "$gate_name" | paste -sd' ' -)"
check "it runs outside server-go, which is not checked out yet" . "$(python3 -I -c 'import sys,yaml; print(next(s for s in yaml.safe_load(open(sys.argv[1]))["jobs"]["go-integration"]["steps"] if s.get("name")==sys.argv[2]).get("working-directory",""))' "$workflow" "$gate_name")"
gate=$(job_field go-integration run "$gate_name")
run_gate() { CHANGES=$1 LINT=$2 SHARDS=$3 UNIT=$4 bash -eo pipefail -c "$gate" >/dev/null 2>&1; }
run_gate success success success success
check "it passes when everything passed" 0 "$?"
for bad in failure cancelled skipped ""; do
  run_gate "$bad" success success success; check "red when change detection ends as '$bad'" 1 "$?"
  run_gate success "$bad" success success; check "red when the lint ends as '$bad'" 1 "$?"
  run_gate success success "$bad" success; check "red when the shards end as '$bad'" 1 "$?"
  run_gate success success success "$bad"; check "red when the unit tests end as '$bad'" 1 "$?"
done

# "Go Test" is a required check of its own: two parts run the tests, and the job of that name stands for both.
check "the unit tests run in two parts" "services,rest" "$(job_field go-test-part matrix part)"
check "one failing part does not cancel the other" 1 "$(python3 -I -c 'import sys,yaml; print(int(yaml.safe_load(open(sys.argv[1]))["jobs"]["go-test-part"]["strategy"].get("fail-fast") is False))' "$workflow" 2>/dev/null)"
check "a part may not ignore a failure" False "$(job_field go-test-part continue)"
check "the required name is on the job that stands for the parts" "Go Test" "$(job_field go-test name)"
check "it waits for the parts" "changes,go-test-part" "$(job_field go-test needs)"
check "it also runs when the run is cancelled or change detection broke" 1 \
  "$(grep -c "^\${{ always() && (needs.changes.result != 'success' || " <<<"$(job_field go-test if)")"
parts=$(job_field go-test run "Both parts passed")
run_parts() { CHANGES=$1 PARTS=$2 bash -eo pipefail -c "$parts" >/dev/null 2>&1; }
run_parts success success; check "Go Test passes when both parts passed" 0 "$?"
for bad in failure cancelled skipped ""; do
  run_parts "$bad" success; check "Go Test is red when change detection ends as '$bad'" 1 "$?"
  run_parts success "$bad"; check "Go Test is red when a part ends as '$bad'" 1 "$?"
done
# shellcheck disable=SC2016 # the workflow's own expression, not ours
check "each part runs its own unit tests" 1 "$(job_field go-test-part runs | grep -c 'scripts/unit-tests.sh \${{ matrix.part }}')"

check "the commands are tested once, by part rest" "matrix.part == 'rest'" "$(python3 -I -c 'import sys,yaml; print(",".join(s.get("if","") for s in yaml.safe_load(open(sys.argv[1]))["jobs"]["go-test-part"]["steps"] if "go test ./cmd/..." in s.get("run","")))' "$workflow")"

check "only part rest saves the build cache, so two jobs never write one key" "1 1" "$(python3 -I -c 'import sys,yaml; s=[x for x in yaml.safe_load(open(sys.argv[1]))["jobs"]["go-test-part"]["steps"] if "actions/cache/save@" in x.get("uses","")]; print(len(s), sum("matrix.part == \x27rest\x27" in x.get("if","") for x in s))' "$workflow")"

# unit-tests.sh with a go whose "test" only writes down what it was asked to run: the two parts together run every
# package once, and a failing or unknown part is red.
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
real_go=$(command -v go)
cat >"$tmp/go" <<'SH'
#!/bin/sh
if [ "$1" = test ]; then printf '%s\n' "$@" >>"$RECORD"; exit "${FAKE_TEST_EXIT:-0}"; fi
[ -z "$FAKE_LIST_EXIT" ] || exit "$FAKE_LIST_EXIT"
exec "$REAL_GO" "$@"
SH
chmod +x "$tmp/go"
unit="$root/server-go/scripts/unit-tests.sh"
part() { PATH="$tmp:$PATH" REAL_GO=$real_go RECORD="$tmp/$1.args" bash "$unit" "$1" >/dev/null 2>&1; }
module=$(cd "$root/server-go" && "$real_go" list -m)
: >"$tmp/ran"
for name in services rest; do
  : >"$tmp/$name.args"
  part "$name"; check "part $name runs" 0 "$?"
  grep "^$module/\|^\./" "$tmp/$name.args" | sed "s|^\./|$module/|" >>"$tmp/ran"
  for flag in -race -cover -count=1 "-coverprofile=coverage-unit-$name.out"; do
    check "part $name tests with $flag" 1 "$(grep -cx -- "$flag" "$tmp/$name.args")"
  done
done
check "the two parts run every package once" \
  "$(cd "$root/server-go" && "$real_go" list ./internal/... ./pkg/... | sort)" "$(sort "$tmp/ran")"
FAKE_TEST_EXIT=1 part services; check "a failing test fails part services" 1 "$?"
FAKE_TEST_EXIT=1 part rest; check "a failing test fails part rest" 1 "$?"
: >"$tmp/rest.args"
FAKE_LIST_EXIT=1 part rest; check "a package list that cannot be read fails part rest" 1 "$?"
check "and nothing is tested in its place" "" "$(cat "$tmp/rest.args")"
part other; check "an unknown part is an error" 2 "$?"

[[ $failures -eq 0 ]] || { echo "$failures check(s) failed"; exit 1; }
echo "all workflow checks passed"
