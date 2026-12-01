#!/usr/bin/env bash
# Prints the plan of shard SHARD (1-based) of TOTAL for the integration suite.
# Whole packages are dealt to shards, heaviest first onto the lightest shard.
# A package with more than SHARD_SPLIT_OVER tests (default 500) is cut into
# pieces by test name, each piece a small -run regex, so no argument nears the
# kernel's per-argument limit (128 KiB). A regex over 64 KiB fails loudly.
# Plan lines, tab separated:
#   pkgs <TAB> ./internal/a ./internal/b <TAB> TEST_COUNT
#   run  <TAB> ./internal/big <TAB> ^(TestA|TestB)$ <TAB> TEST_COUNT
set -euo pipefail
usage() { echo "usage: $0 SHARD TOTAL [SERVER_GO_DIR]" >&2; exit 2; }
[[ $# -ge 2 ]] || usage
shard=$1 total=$2 root=${3:-$(cd "$(dirname "$0")/.." && pwd)}
[[ $shard =~ ^[0-9]+$ && $total =~ ^[0-9]+$ ]] || usage
((total >= 1 && shard >= 1 && shard <= total)) || usage
split_over=${SHARD_SPLIT_OVER:-500}
max_regex=${SHARD_MAX_REGEX:-65536}
[[ $split_over =~ ^[0-9]+$ && $split_over -ge 1 && $max_regex =~ ^[0-9]+$ ]] || usage

cd "$root"
{
  find internal pkg -name '*_test.go' -printf '%h\n' | sort -u | while read -r dir; do
    grep -hoE '^func (Test|Example|Fuzz)[A-Za-z0-9_]*\(' "$dir"/*_test.go \
      | sed -E 's/^func //; s/\($//' | grep -vx TestMain | sort -u \
      | sed "s|^|./$dir |"
  done
} | awk -v shard="$shard" -v total="$total" -v over="$split_over" -v maxre="$max_regex" '
  { n[$1]++; name[$1, n[$1]] = $2; if (!($1 in seen)) { seen[$1] = 1; dirs[++nd] = $1 } }
  END {
    for (d = 1; d <= nd; d++) {
      dir = dirs[d]; pieces = (n[dir] > over) ? int((n[dir] + over - 1) / over) : 1
      for (p = 0; p < pieces; p++) {
        u++; udir[u] = dir; ucount[u] = 0; ure[u] = ""
        if (pieces > 1) for (i = 1; i <= n[dir]; i++) if ((i - 1) % pieces == p) {
          ure[u] = ure[u] (ure[u] == "" ? "" : "|") name[dir, i]; ucount[u]++
        }
        if (pieces == 1) ucount[u] = n[dir]
        if (pieces > 1) {
          ure[u] = "^(" ure[u] ")$"
          if (length(ure[u]) > maxre) { print "regex for " dir " is " length(ure[u]) " bytes, over " maxre > "/dev/stderr"; exit 1 }
        }
      }
    }
    for (i = 1; i <= u; i++) order[i] = i
    for (i = 1; i <= u; i++) for (j = i + 1; j <= u; j++)
      if (ucount[order[j]] > ucount[order[i]]) { t = order[i]; order[i] = order[j]; order[j] = t }
    for (s = 1; s <= total; s++) load[s] = 0
    for (k = 1; k <= u; k++) {
      x = order[k]; best = 1
      for (s = 2; s <= total; s++) if (load[s] < load[best]) best = s
      load[best] += ucount[x]; owner[x] = best
    }
    for (i = 1; i <= u; i++) if (owner[i] == shard) {
      if (ure[i] == "") { pk = pk (pk == "" ? "" : " ") udir[i]; pc += ucount[i] }
      else runs = runs "run\t" udir[i] "\t" ure[i] "\t" ucount[i] "\n"
    }
    if (pk != "") print "pkgs\t" pk "\t" pc
    ORS = ""; print runs
  }'
