#!/usr/bin/env bash
# Proves the integration shards cover the suite: every test function of the
# tree runs in exactly one of the TOTAL shards (default 4), none twice, none
# invented, and no run regex nears the argument limit. Usage: [TOTAL] [DIR].
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
total=${1:-4} root=${2:-$here/..}
cd "$root"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Every "package name" the tree defines.
find internal pkg -name '*_test.go' -printf '%h\n' | sort -u | while read -r dir; do
  grep -hoE '^func (Test|Example|Fuzz)[A-Za-z0-9_]*\(' "$dir"/*_test.go \
    | sed -E 's/^func //; s/\($//' | grep -vx TestMain | sort -u | sed "s|^|./$dir |"
done | sort > "$work/want"

# Every "package name" the shards select, one line per selection.
: > "$work/got"
for i in $(seq 1 "$total"); do
  "$here/integration-shard.sh" "$i" "$total" "$root" > "$work/plan"
  while IFS=$'\t' read -r kind pkgs regex _; do
    if [[ $kind == pkgs ]]; then
      for pkg in $pkgs; do grep "^$pkg " "$work/want" >> "$work/got"; done
    else
      ((${#regex} <= 65536)) || { echo "FAIL: regex for $pkgs is ${#regex} bytes"; exit 1; }
      tr '|' '\n' <<< "${regex#^(}" | sed -E 's/\)\$$//' | sed "s|^|$pkgs |" >> "$work/got"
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
echo "integration shards cover $(wc -l < "$work/want") tests exactly once over $total shards"
