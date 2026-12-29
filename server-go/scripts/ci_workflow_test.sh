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

[[ $failures -eq 0 ]] || { echo "$failures check(s) failed"; exit 1; }
echo "all workflow checks passed"
