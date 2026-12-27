#!/usr/bin/env bash
# Checks integration-shard.sh and merge-coverprofiles.sh: every test lands in
# exactly one shard of its package, and merged coverage sums the shards.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
shard="$here/integration-shard.sh"
merge="$here/merge-coverprofiles.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failures=0
fail() { echo "FAIL: $*"; failures=$((failures + 1)); }

mkdir -p "$work/internal/a" "$work/internal/b/c" "$work/pkg/d"
cat > "$work/internal/a/a_test.go" <<'GO'
//go:build integration

package a

func TestMain(m *testing.M) {}
func TestAlpha(t *testing.T) {}
func TestBeta(t *testing.T) {}
func TestGamma(t *testing.T) {}
func helperTest(t *testing.T) {}
GO
cat > "$work/internal/a/more_test.go" <<'GO'
//go:build integration && linux

package a

func TestDelta(t *testing.T) {}
func ExampleThing() {}
GO
printf 'package a\n\nfunc TestNeedsNoContainer(t *testing.T) {}\n' > "$work/internal/a/unit_test.go"
printf '//go:build live\n\npackage a\n\nfunc TestLive(t *testing.T) {}\n' > "$work/internal/a/live_test.go"
printf '//go:build integration\n\npackage a\n\nfunc startServer() {}\n' > "$work/internal/a/helpers_test.go"
cat > "$work/internal/b/c/c_test.go" <<'GO'
//go:build integration || live

package c

func TestAlpha(t *testing.T) {}
func FuzzParse(f *testing.F) {}
GO
cat > "$work/pkg/d/d_test.go" <<'GO'
//go:build integration

package d

func TestOnly(t *testing.T) {}
GO

check="$here/integration-shard-check.sh"

# Fixture tree: every test runs once for any shard count, with whole packages
# and with packages cut into pieces (SHARD_SPLIT_OVER=2 splits package a).
for total in 1 2 3 5; do
  for over in 500 2; do
    SHARD_SPLIT_OVER=$over "$check" "$total" "$work" >/dev/null || fail "total=$total split_over=$over: $("$check" "$total" "$work" 2>&1 | tail -3)"
  done
done

# Only the integration tests are dealt out, and the list is the one the Go tool makes: the files the tag adds.
listed=$("$shard" --list "$work")
[[ $(wc -l <<< "$listed") -eq 8 ]] || fail "the fixture has 8 integration tests, listed: $listed"
grep -qE 'NeedsNoContainer|TestLive|TestMain' <<< "$listed" && fail "a test without the integration tag is listed"
tests_of() { (cd "$here/.." && go list "$@" -f '{{$d := .Dir}}{{range .TestGoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}{{range .XTestGoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}' ./internal/... ./pkg/... ./cmd/...) | grep . | sort; }
tests_of > "$work/files.unit"; tests_of -tags integration > "$work/files.all"
by_go=$(comm -13 "$work/files.unit" "$work/files.all" | tr '\n' '\0' | xargs -0 cat | grep -oE '^func (Test|Example|Fuzz)[A-Za-z0-9_]*\(' | grep -vc 'TestMain(')
by_list=$("$shard" --list | wc -l)
[[ $by_go -eq $by_list && $by_go -gt 1000 ]] || fail "the Go tool sees $by_go integration tests, the shards are given $by_list"

# A package over the limit is cut into pieces, a small one stays whole.
plan=$(SHARD_SPLIT_OVER=2 "$shard" 1 1 "$work")
[[ $(grep -c '^run' <<< "$plan") -eq 3 ]] || fail "package a was not cut into three pieces: $plan"
grep -qP '^pkgs\t.*\./internal/b/c' <<< "$plan" || fail "small packages are not listed whole: $plan"
grep -q TestMain <<< "$plan" && fail "TestMain is not a test and must not be selected"

# A test with its own measured cost is not dealt by position: two long tests of
# one package never share a piece while there is another to take one.
mkdir -p "$work/long/internal/s" "$work/long/pkg"
{ echo '//go:build integration'; printf 'func Test%s(t *testing.T) {}\n' A B C D E F; } > "$work/long/internal/s/s_test.go"
printf './internal/s 100\n./internal/s:TestA 5000\n./internal/s:TestC 4000\n' > "$work/costs"
long=$(SHARD_COSTS_FILE="$work/costs" SHARD_SPLIT_OVER=3 SHARD_PIECE_MS=100000 "$shard" 1 1 "$work/long")
together=$(awk -F'\t' '$1 == "run" && $3 ~ /TestA[|)]/ && $3 ~ /TestC[|)]/' <<< "$long")
[[ -z $together ]] || fail "two long tests share a piece: $together"
SHARD_COSTS_FILE="$work/costs" SHARD_SPLIT_OVER=3 "$check" 3 "$work/long" >/dev/null || fail "a tree with long tests is not covered once"

# A test of the integration build that has the name of a unit test beside it would run in the unit job and in a shard.
mkdir -p "$work/twice/internal/a" "$work/twice/internal/b" "$work/twice/pkg"
printf '//go:build integration\n\npackage a\n\nfunc TestSame(t *testing.T) {}\n' > "$work/twice/internal/a/a_integration_test.go"
printf 'package b\n\nfunc TestOther(t *testing.T) {}\n' > "$work/twice/internal/b/b_test.go"
printf '//go:build integration\n\npackage b\n\nfunc TestElse(t *testing.T) {}\n' > "$work/twice/internal/b/b_integration_test.go"
"$check" 1 "$work/twice" >/dev/null || fail "a tree without a name used twice was refused"
# The same package, and another package that goes into the same go test call.
for dir in a b; do
  printf 'package %s_test\n\nfunc TestSame(t *testing.T) {}\n' "$dir" > "$work/twice/internal/$dir/same_test.go"
  if out=$("$check" 1 "$work/twice" 2>&1); then fail "a unit test of internal/$dir that a shard runs too was accepted"; fi
  grep -q "internal/$dir TestSame" <<< "$out" || fail "the check does not name the test of internal/$dir: $out"
  rm "$work/twice/internal/$dir/same_test.go"
done

# Each long test the costs file names still exists, or its cost silently counts for nothing.
while read -r key _; do
  [[ $key == *:* ]] || continue
  grep -qsE "^func ${key#*:}\(" "$here/../${key%%:*}"/*_test.go || fail "the costs file names $key, which is not there"
done < "$here/integration-shard-costs.txt"

# The guard fails loudly when a regex would be too long.
if SHARD_SPLIT_OVER=2 SHARD_MAX_REGEX=10 "$shard" 1 1 "$work" >/dev/null 2>&1; then fail "an over-long regex was accepted"; fi
msg=$(SHARD_SPLIT_OVER=2 SHARD_MAX_REGEX=10 "$shard" 1 1 "$work" 2>&1 || true)
grep -q 'over 10' <<< "$msg" || fail "the guard does not say why it failed"

for bad in "0 2" "3 2" "x 2" "1 0" "1"; do
  # shellcheck disable=SC2086
  if "$shard" $bad "$work" >/dev/null 2>&1; then fail "arguments '$bad' were accepted"; fi
done

# The real tree: every regex stays far under the per-argument limit.
for i in 1 2 3 4; do
  longest=$("$shard" "$i" 4 "$here/.." | awk -F'\t' '{ if (length($3) > m) m = length($3) } END { print m + 0 }')
  [[ $longest -lt 65536 ]] || fail "shard $i has a $longest byte regex"
done

# Merging: one mode line, counts of the same block summed, order kept.
printf 'mode: atomic\nx.go:1.1,2.2 1 0\ny.go:3.1,4.2 2 5\n' > "$work/c1.out"
printf 'mode: atomic\nx.go:1.1,2.2 1 3\nz.go:5.1,6.2 1 0\n' > "$work/c2.out"
"$merge" "$work/merged.out" "$work/c1.out" "$work/c2.out"
want_merged=$'mode: atomic\nx.go:1.1,2.2 1 3\ny.go:3.1,4.2 2 5\nz.go:5.1,6.2 1 0'
[[ "$(cat "$work/merged.out")" == "$want_merged" ]] || fail "merged profile is: $(cat "$work/merged.out")"
if "$merge" "$work/none.out" >/dev/null 2>&1; then fail "a merge of no profiles was accepted"; fi

# The runner: every unit of the plan runs, never more at once than asked, and one failed unit fails the shard. A
# stand-in for go writes the profile it was asked for and notes how many of its kind were running.
runner="$work/runner"; mkdir -p "$runner/scripts" "$runner/bin" "$work/now"
cp "$here/integration-run.sh" "$merge" "$runner/scripts/"
printf '#!/usr/bin/env bash\nprintf "run\\t./internal/a\\t^(TestA)$\\t1\\nrun\\t./internal/b\\t^(TestB)$\\t1\\nrun\\t./internal/c\\t^(TestC)$\\t1\\npkgs\\t./internal/d ./internal/e\\t^(TestD|TestE)$\\t2\\n"\n' > "$runner/scripts/integration-shard.sh"
cat > "$runner/bin/go" <<'GO'
#!/usr/bin/env bash
# Like go test -exec: each test binary is started through the given program.
previous=
for arg in "$@"; do [[ $previous == -exec ]] && "$arg" true; previous=$arg; done
touch "$FAKE_NOW/$$"; ls "$FAKE_NOW" | wc -l >> "$FAKE_NOW.most"; sleep 0.3
echo "$(ls "$FAKE_NOW" | wc -l) $*" >> "$FAKE_NOW.who"
for arg in "$@"; do [[ $arg == -coverprofile=* ]] && printf 'mode: atomic\n%s:1.1,2.2 1 1\n' "${!#}" > "${arg#*=}"; done
rm -f "$FAKE_NOW/$$"
[[ "$*" != *"$FAKE_FAIL"* ]]
GO
chmod +x "$runner/bin/go" "$runner/scripts/"*.sh
run_shard() { rm -f "$work/now.most"; PATH="$runner/bin:$PATH" FAKE_NOW="$work/now" FAKE_FAIL=$1 SHARD_SIDE_BY_SIDE=$2 "$runner/scripts/integration-run.sh" 2 8; }
for side in 1 3; do
  out=$(run_shard none "$side" 2>&1) || fail "a green shard failed with $side side by side: $out"
  [[ $(grep -c '^::group::' <<< "$out") -eq 4 ]] || fail "not every unit ran with $side side by side: $out"
  [[ $(grep -cE '^::group::.*, first test binary after [0-9]+ s' <<< "$out") -eq 4 ]] || fail "a unit does not say how long it compiled: $out"
  [[ $(grep -vc '^mode' "$runner/coverage-2.out") -eq 4 ]] || fail "a unit's coverage is missing with $side side by side"
  [[ $(sort -n "$work/now.most" | tail -1) -le $side ]] || fail "more than $side units ran at once"
done
grep -qv -- ' -count=1 ' "$work/now.who" && fail "a unit may answer from an earlier run's results: $(cat "$work/now.who")"
[[ $(sort -n "$work/now.most" | tail -1) -ge 2 ]] || fail "units asked to run side by side ran one after another"
for broken in TestB internal/e; do
  if out=$(run_shard "$broken" 3 2>&1); then fail "a failed unit ($broken) left the shard green"; fi
  grep -q 'FAILED' <<< "$out" || fail "a failed unit ($broken) is not named: $out"
done

# Packages named to run alone run after the others with nothing beside them, also one that shares a unit in the plan.
rm -f "$work/now.who"
out=$(SHARD_ALONE="./internal/b ./internal/e" run_shard none 3 2>&1) || fail "a green shard with packages alone failed: $out"
[[ $(grep -c '^::group::' <<< "$out") -eq 5 ]] || fail "not every unit ran with packages alone: $out"
[[ $(tail -2 "$work/now.who" | grep -cE '^1 .* \./internal/(b|e)$') -eq 2 ]] || fail "b and e did not run last and alone: $(cat "$work/now.who")"
grep -q -- '-run ^(TestB)\$ ./internal/b$' "$work/now.who" || fail "b lost its test names: $(cat "$work/now.who")"
if out=$(SHARD_ALONE=./internal/e run_shard internal/e 3 2>&1); then fail "a failed package that ran alone left the shard green"; fi

[[ $failures -eq 0 ]] || { echo "$failures failure(s)"; exit 1; }
echo "integration shard checks passed"
