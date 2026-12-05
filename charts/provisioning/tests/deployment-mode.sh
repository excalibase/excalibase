#!/usr/bin/env sh
# DEPLOYMENT_MODE is always rendered, never left to the server's default: a mode nothing recognises stops the
# boot, and a cloud install that left it unset would serve /api/admin on every host (EXC-756).
#
#   sh charts/provisioning/tests/deployment-mode.sh
set -eu

CHART=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
BASE="--set studioUrl=https://studio.example.test --set trustedProxyCIDRs=10.42.0.0/16 --set setupToken.existingSecret=first-admin-token"

# shellcheck disable=SC2086
out=$(helm template t "$CHART" $BASE)
echo "$out" | grep -A1 'name: DEPLOYMENT_MODE' | grep -q '"selfhosted"' || { echo "default must render DEPLOYMENT_MODE selfhosted" >&2; exit 1; }

# shellcheck disable=SC2086
out=$(helm template t "$CHART" $BASE --set env.DEPLOYMENT_MODE=cloud)
echo "$out" | grep -A1 'name: DEPLOYMENT_MODE' | grep -q '"cloud"' || { echo "env.DEPLOYMENT_MODE=cloud is not passed" >&2; exit 1; }
[ "$(echo "$out" | grep -c 'name: DEPLOYMENT_MODE')" = 1 ] || { echo "DEPLOYMENT_MODE rendered more than once" >&2; exit 1; }
echo ok
