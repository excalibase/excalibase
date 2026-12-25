#!/usr/bin/env sh
# EXC-1290: nothing of the helm release is in the pod's spec, so an upgrade that changes nothing restarts
# nothing, and provisioning may read the pod and ReplicaSet it tells its release from.
#
#   sh charts/provisioning/tests/release-identity.sh
set -eu

CHART=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
if grep -rnE '\.Release\.(Revision|IsUpgrade|IsInstall)' "$CHART/templates"; then
  echo "FAIL: a template changes on every upgrade"; exit 1
fi
out=$(helm template t "$CHART" --set studioUrl=https://studio.example.test --set trustedProxyCIDRs=10.42.0.0/16 \
  --set setupToken.existingSecret=first-admin-token)
[ "$(echo "$out" | grep -c '^  name: excalibase-provisioning-release$')" = 3 ] \
  || { echo "FAIL: the release role or its binding is missing"; exit 1; }
echo "release-identity: ok"
