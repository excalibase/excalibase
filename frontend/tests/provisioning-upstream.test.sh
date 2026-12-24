#!/bin/sh
# 10-resolver.sh points Studio's /api and /mcp proxy at the provisioning the install names (EXC-1121).
#   sh frontend/tests/provisioning-upstream.test.sh
set -u
DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
FAILURES=0

check() {
  want=$1; shift
  cp "$DIR/../nginx.conf" "$WORK/default.conf"
  env "$@" NGINX_CONF="$WORK/default.conf" sh "$DIR/../docker-entrypoint.d/10-resolver.sh" || FAILURES=$((FAILURES + 1))
  got=$(sed -n 's/.*set \$backend "\(.*\)";/\1/p' "$WORK/default.conf" | tr '\n' ' ')
  # Three locations: /api, the table import and /mcp, and no placeholder left anywhere.
  if [ "$got" = "$want $want $want " ] && ! grep -q '__[A-Z_]*__' "$WORK/default.conf"; then echo "   PASS $want"
  else echo "   FAIL want $want, got '$got'"; FAILURES=$((FAILURES + 1)); fi
}

check "http://provisioning:24006" -u PROVISIONING_UPSTREAM
check "http://provisioning.platform.svc.cluster.local:24007" PROVISIONING_UPSTREAM=http://provisioning.platform.svc.cluster.local:24007

[ "$FAILURES" -eq 0 ]
