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
func TestMain(m *testing.M) {}
func TestAlpha(t *testing.T) {}
func TestBeta(t *testing.T) {}
func TestGamma(t *testing.T) {}
func helperTest(t *testing.T) {}
GO
cat > "$work/internal/a/more_test.go" <<'GO'
func TestDelta(t *testing.T) {}
func ExampleThing() {}
GO
cat > "$work/internal/b/c/c_test.go" <<'GO'
func TestAlpha(t *testing.T) {}
func FuzzParse(f *testing.F) {}
GO
cat > "$work/pkg/d/d_test.go" <<'GO'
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

# A package over the limit is cut into pieces, a small one stays whole.
plan=$(SHARD_SPLIT_OVER=2 "$shard" 1 1 "$work")
[[ $(grep -c '^run' <<< "$plan") -eq 3 ]] || fail "package a was not cut into three pieces: $plan"
grep -qP '^pkgs\t.*\./internal/b/c' <<< "$plan" || fail "small packages are not listed whole: $plan"
grep -q TestMain <<< "$plan" && fail "TestMain is not a test and must not be selected"

# The guard fails loudly when a regex would be too long.
if SHARD_SPLIT_OVER=2 SHARD_MAX_REGEX=10 "$shard" 1 1 "$work" >/dev/null 2>&1; then fail "an over-long regex was accepted"; fi
msg=$(SHARD_SPLIT_OVER=2 SHARD_MAX_REGEX=10 "$shard" 1 1 "$work" 2>&1 || true)
grep -q 'over 10' <<< "$msg" || fail "the guard does not say why it failed"

for bad in "0 2" "3 2" "x 2" "1 0" "1"; do
  # shellcheck disable=SC2086
  if "$shard" $bad "$work" >/dev/null 2>&1; then fail "arguments '$bad' were accepted"; fi
done

# The real tree: every regex stays far under the per-argument limit.
for i in 1 2 3 4 5 6 7 8; do
  longest=$("$shard" "$i" 8 "$here/.." | awk -F'\t' '$1 == "run" { if (length($3) > m) m = length($3) } END { print m + 0 }')
  [[ $longest -lt 65536 ]] || fail "shard $i has a $longest byte regex"
done

# Merging: one mode line, counts of the same block summed, order kept.
printf 'mode: atomic\nx.go:1.1,2.2 1 0\ny.go:3.1,4.2 2 5\n' > "$work/c1.out"
printf 'mode: atomic\nx.go:1.1,2.2 1 3\nz.go:5.1,6.2 1 0\n' > "$work/c2.out"
"$merge" "$work/merged.out" "$work/c1.out" "$work/c2.out"
want_merged=$'mode: atomic\nx.go:1.1,2.2 1 3\ny.go:3.1,4.2 2 5\nz.go:5.1,6.2 1 0'
[[ "$(cat "$work/merged.out")" == "$want_merged" ]] || fail "merged profile is: $(cat "$work/merged.out")"
if "$merge" "$work/none.out" >/dev/null 2>&1; then fail "a merge of no profiles was accepted"; fi

[[ $failures -eq 0 ]] || { echo "$failures failure(s)"; exit 1; }
echo "integration shard checks passed"
