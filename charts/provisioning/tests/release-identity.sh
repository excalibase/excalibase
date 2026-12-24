#!/usr/bin/env sh
# EXC-1290: provisioning is told its release revision, and without a cluster (helm template) no random
# install id is rendered, so a GitOps render does not drift.
#
#   sh charts/provisioning/tests/release-identity.sh
set -eu

CHART=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
BASE="--set studioUrl=https://studio.example.test --set trustedProxyCIDRs=10.42.0.0/16 --set setupToken.existingSecret=first-admin-token"
# shellcheck disable=SC2086
out=$(helm template t "$CHART" $BASE)
echo "$out" | grep -A1 'name: EXCALIBASE_RELEASE_REVISION' | grep -q 'value: "1"' || { echo "FAIL: no release revision"; exit 1; }
echo "$out" | grep -q 'name: EXCALIBASE_RELEASE_ID' || { echo "FAIL: no release id"; exit 1; }
[ "$out" = "$(helm template t "$CHART" $BASE)" ] || { echo "FAIL: two renders differ"; exit 1; }
if echo "$out" | grep -q '^  name: provisioning-release$'; then echo "FAIL: an id is rendered without a cluster"; exit 1; fi
echo "release-identity: ok"
