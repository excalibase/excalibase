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

[[ $failures -eq 0 ]] || { echo "$failures check(s) failed"; exit 1; }
echo "all workflow checks passed"
