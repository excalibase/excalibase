#!/usr/bin/env bash
# Each linter in server-go/.golangci-presonar.yml flags its fixture; the clean file stays quiet.
set -euo pipefail
cd "$(dirname "$0")/fixtures/gotrips"
LINT="${LINT:?set LINT to the golangci-lint binary}"
CONFIG="$(cd ../../../../server-go && pwd)/.golangci-presonar.yml"
out="$("$LINT" run -c "$CONFIG" --output.text.path stdout ./... 2>&1 || true)"
for linter in gocognit goconst revive gocritic containedctx staticcheck gosec; do
  grep -q "($linter)" <<<"$out" || { echo "FAIL: $linter did not fire on trips.go"; echo "$out"; exit 1; }
done
for text in "calculated cyclomatic\|cognitive complexity" "argument" "redefines-builtin-id\|shadows" "block is empty" "G201"; do
  grep -qi "$text" <<<"$out" || { echo "FAIL: no finding matching: $text"; exit 1; }
done
if grep -q "clean.go" <<<"$out"; then echo "FAIL: clean.go flagged"; grep clean.go <<<"$out"; exit 1; fi
echo ok
