#!/usr/bin/env bash
# Proves the integration shards cover the suite: every integration test of the
# tree (integration-shard.sh --list) runs in exactly one of the TOTAL shards (default 8), none twice, none
# invented, no unit test is run by a shard a second time, and no run regex nears the argument limit. Usage: [TOTAL] [DIR].
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
total=${1:-8} root=${2:-$here/..}
cd "$root"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Every "package name" the tree defines.
"$here/integration-shard.sh" --list "$root" > "$work/want"

# Every "package name" of the files without a build line: the unit job runs these.
roots=()
for dir in internal pkg cmd; do [[ -d $dir ]] && roots+=("$dir"); done
{ grep -rL --include='*_test.go' '^//go:build ' "${roots[@]}" || true; } | while read -r file; do
  { grep -hoE '^func (Test|Example|Fuzz)[A-Za-z0-9_]*\(' "$file" || true; } \
    | sed -E 's/^func //; s/\($//' | { grep -vx TestMain || true; } | sed "s|^|./$(dirname "$file") |"
done | sort -u > "$work/unit"

# Every "package name" the shards select, one line per selection.
: > "$work/got"
: > "$work/again"
for i in $(seq 1 "$total"); do
  "$here/integration-shard.sh" "$i" "$total" "$root" > "$work/plan"
  while IFS=$'\t' read -r kind pkgs regex _; do
    if [[ $kind == pkgs ]]; then
      for pkg in $pkgs; do
        grep "^$pkg " "$work/want" | grep -E " ${regex#^}" >> "$work/got"
        # -run also matches a unit test of the same name in any package of this go test call.
        { grep "^$pkg " "$work/unit" | grep -E " ${regex#^}" >> "$work/again"; } || true
      done
    else
      ((${#regex} <= 65536)) || { echo "FAIL: regex for $pkgs is ${#regex} bytes"; exit 1; }
      tr '|' '\n' <<< "${regex#^(}" | sed -E 's/\)\$$//' | sed "s|^|$pkgs |" >> "$work/got"
      { grep "^$pkgs " "$work/unit" | grep -E " ${regex#^}" >> "$work/again"; } || true
    fi
  done < "$work/plan"
done
sort -o "$work/got" "$work/got"

dupes=$(uniq -d "$work/got" | sed -n 1,5p)
[[ -z $dupes ]] || { echo "FAIL: selected more than once:"; echo "$dupes"; exit 1; }
missing=$(comm -23 "$work/want" "$work/got" | sed -n 1,5p)
[[ -z $missing ]] || { echo "FAIL: never selected:"; echo "$missing"; exit 1; }
extra=$(comm -13 "$work/want" "$work/got" | sed -n 1,5p)
[[ -z $extra ]] || { echo "FAIL: selected but not defined:"; echo "$extra"; exit 1; }
again=$(sed -n 1,5p "$work/again")
[[ -z $again ]] || { echo "FAIL: unit tests that a shard runs too (give the integration test another name):"; echo "$again"; exit 1; }
echo "integration shards cover $(wc -l < "$work/want") tests exactly once over $total shards"
