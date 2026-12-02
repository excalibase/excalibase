#!/usr/bin/env sh
# The platform needs auth's access-token lifetime to know how long a retired signing key stays published
# (EXC-17): the chart passes signingKey.accessTtlSeconds, 3600 unless set.
#
#   sh charts/provisioning/tests/signing-key.sh
set -eu

CHART=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
BASE="--set studioUrl=https://studio.example.test --set trustedProxyCIDRs=10.42.0.0/16 --set setupToken.existingSecret=first-admin-token"

# shellcheck disable=SC2086
out=$(helm template t "$CHART" $BASE)
echo "$out" | grep -A1 'name: SIGNING_KEY_ACCESS_TTL_SECONDS' | grep -q '"3600"' || { echo "default must be 3600" >&2; exit 1; }

# shellcheck disable=SC2086
out=$(helm template t "$CHART" $BASE --set signingKey.accessTtlSeconds=900)
echo "$out" | grep -A1 'name: SIGNING_KEY_ACCESS_TTL_SECONDS' | grep -q '"900"' || { echo "signingKey.accessTtlSeconds is not passed" >&2; exit 1; }
echo ok
