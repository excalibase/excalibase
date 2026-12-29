#!/usr/bin/env bash
# The tests without the integration tag under internal and pkg, in two parts that CI runs side by side:
# "services" is the two packages that take longest, "rest" is every other package, so a new one is run by it.
set -euo pipefail
[[ $# -eq 1 && ($1 == services || $1 == rest) ]] || { echo "usage: $0 services|rest" >&2; exit 2; }
cd "$(dirname "$0")/.."
slow=(./internal/handler ./internal/service)
if [[ $1 == services ]]; then
  packages=("${slow[@]}")
else
  module=$(go list -m)
  all=$(go list ./internal/... ./pkg/...)
  others=$(grep -vxF -f <(printf "$module/%s\n" "${slow[@]#./}") <<<"$all")
  mapfile -t packages <<<"$others"
fi
exec go test "${packages[@]}" -race -cover "-coverprofile=coverage-unit-$1.out" -count=1 -timeout 15m
