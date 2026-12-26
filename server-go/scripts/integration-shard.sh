#!/usr/bin/env bash
# Prints the plan of shard SHARD (1-based) of TOTAL for the integration suite:
# the tests in files with the integration build tag (--list prints them). The
# other tests need no container and run once, all together, in the unit job.
# Whole packages are dealt to shards, heaviest first onto the lightest shard.
# A package with more than SHARD_SPLIT_OVER tests (default 800) is cut into
# pieces by test name, each piece a small -run regex, so no argument nears the
# kernel's per-argument limit (128 KiB). A regex over 64 KiB fails loudly.
# Shards are balanced by cost (integration-shard-costs.txt, ms per test; a line
# "package:TestName" gives one long test its own), and a package is also cut so
# a piece costs about SHARD_PIECE_MS (default 200000).
# Shard 1 also runs the project-image extension step, so it starts with SHARD_FIRST_MS (default 200000) of load.
# Plan lines, tab separated:
#   pkgs <TAB> ./internal/a ./internal/b <TAB> ^(TestA|TestB)$ <TAB> TEST_COUNT
#   run  <TAB> ./internal/big <TAB> ^(TestA|TestB)$ <TAB> TEST_COUNT
set -euo pipefail
usage() { echo "usage: $0 SHARD TOTAL [SERVER_GO_DIR] | --list [SERVER_GO_DIR]" >&2; exit 2; }

# The integration tests of the tree in the current directory, one "./package TestName" per line: the test functions
# of files whose build line names the integration tag.
list_tests() {
  local roots=() root file
  for root in internal pkg cmd; do [[ -d $root ]] && roots+=("$root"); done
  grep -rlE --include='*_test.go' '^//go:build .*\bintegration\b' "${roots[@]}" | sort | while read -r file; do
    # A tagged file may hold helpers only, so no match is no error.
    { grep -hoE '^func (Test|Example|Fuzz)[A-Za-z0-9_]*\(' "$file" || true; } \
      | sed -E 's/^func //; s/\($//' | { grep -vx TestMain || true; } | sed "s|^|./$(dirname "$file") |"
  done | sort -u
}
if [[ ${1:-} == --list ]]; then
  cd "${2:-$(cd "$(dirname "$0")/.." && pwd)}"
  list_tests
  exit
fi

[[ $# -ge 2 ]] || usage
shard=$1 total=$2 root=${3:-$(cd "$(dirname "$0")/.." && pwd)}
[[ $shard =~ ^[0-9]+$ && $total =~ ^[0-9]+$ ]] || usage
((total >= 1 && shard >= 1 && shard <= total)) || usage
split_over=${SHARD_SPLIT_OVER:-800}
piece_ms=${SHARD_PIECE_MS:-200000}
first_ms=${SHARD_FIRST_MS:-200000}
costs_file=${SHARD_COSTS_FILE:-$(cd "$(dirname "$0")" && pwd)/integration-shard-costs.txt}
max_regex=${SHARD_MAX_REGEX:-65536}
[[ $split_over =~ ^[0-9]+$ && $split_over -ge 1 && $max_regex =~ ^[0-9]+$ && $piece_ms =~ ^[0-9]+$ && $piece_ms -ge 1 && $first_ms =~ ^[0-9]+$ ]] || usage

cost_table=$(grep -vE '^\s*(#|$)' "$costs_file" | awk '{ printf "%s=%s,", $1, $2 }')
cd "$root"
list_tests | awk -v shard="$shard" -v total="$total" -v over="$split_over" -v maxre="$max_regex" -v piece_ms="$piece_ms" -v first_ms="$first_ms" -v cost_table="$cost_table" '
  BEGIN { m = split(cost_table, kv, ","); for (i = 1; i < m; i++) { split(kv[i], c, "="); perTest[c[1]] = c[2] } }
  { n[$1]++; name[$1, n[$1]] = $2; if (!($1 in seen)) { seen[$1] = 1; dirs[++nd] = $1 } }
  END {
    for (d = 1; d <= nd; d++) {
      dir = dirs[d]; per = (dir in perTest) ? perTest[dir] : 300
      sum = 0
      for (i = 1; i <= n[dir]; i++) {
        key = dir ":" name[dir, i]; cost[i] = (key in perTest) ? perTest[key] + 0 : per
        sum += cost[i]
      }
      pieces = int((n[dir] + over - 1) / over)
      byCost = int((sum + piece_ms - 1) / piece_ms)
      if (byCost > pieces) pieces = byCost
      if (pieces > n[dir]) pieces = n[dir]
      # Costliest first onto the lightest piece, so tests with their own cost
      # are spread; with equal costs this deals them in turn.
      for (i = 1; i <= n[dir]; i++) {
        for (j = i; j > 1 && cost[byrank[j - 1]] < cost[i]; j--) byrank[j] = byrank[j - 1]
        byrank[j] = i
      }
      for (p = 0; p < pieces; p++) pload[p] = 0
      for (k = 1; k <= n[dir]; k++) {
        i = byrank[k]; best = 0
        for (p = 1; p < pieces; p++) if (pload[p] < pload[best]) best = p
        pload[best] += cost[i]; piece[i] = best
      }
      for (p = 0; p < pieces; p++) {
        u++; udir[u] = dir; ucount[u] = 0; ure[u] = ""
        for (i = 1; i <= n[dir]; i++) if (piece[i] == p) {
          ure[u] = ure[u] (ure[u] == "" ? "" : "|") name[dir, i]; ucount[u]++
        }
        ucost[u] = pload[p]
        whole[u] = (pieces == 1)
        if (pieces > 1) {
          ure[u] = "^(" ure[u] ")$"
          if (length(ure[u]) > maxre) { print "regex for " dir " is " length(ure[u]) " bytes, over " maxre > "/dev/stderr"; exit 1 }
        }
      }
    }
    for (i = 1; i <= u; i++) order[i] = i
    for (i = 1; i <= u; i++) for (j = i + 1; j <= u; j++)
      if (ucost[order[j]] > ucost[order[i]]) { t = order[i]; order[i] = order[j]; order[j] = t }
    for (s = 1; s <= total; s++) load[s] = 0
    load[1] = first_ms
    for (k = 1; k <= u; k++) {
      x = order[k]; best = 1
      for (s = 2; s <= total; s++) if (load[s] < load[best]) best = s
      load[best] += ucost[x]; owner[x] = best
    }
    for (i = 1; i <= u; i++) if (owner[i] == shard) {
      if (whole[i]) { pk = pk (pk == "" ? "" : " ") udir[i]; pr = pr (pr == "" ? "" : "|") ure[i]; pc += ucount[i] }
      else runs = runs "run\t" udir[i] "\t" ure[i] "\t" ucount[i] "\n"
    }
    if (length(pr) + 4 > maxre) { print "regex for the whole packages is " length(pr) + 4 " bytes, over " maxre > "/dev/stderr"; exit 1 }
    if (pk != "") print "pkgs\t" pk "\t^(" pr ")$\t" pc
    ORS = ""; print runs
  }'
