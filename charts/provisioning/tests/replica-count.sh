#!/usr/bin/env sh
# The boot check on the platform database's connection limit counts
# PROVISIONING_REPLICAS pods (EXC-914), so the chart passes replicaCount through:
# a chart at 2 replicas that told the server 1 would pass a check it must fail.
#
#   sh charts/provisioning/tests/replica-count.sh
set -eu

CHART=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
BASE="--set studioUrl=https://studio.example.test --set trustedProxyCIDRs=10.42.0.0/16 --set setupToken.existingSecret=first-admin-token"

for count in 1 2 3; do
  # shellcheck disable=SC2086
  out=$(helm template t "$CHART" $BASE --set replicaCount=$count)
  echo "$out" | grep -A1 'name: PROVISIONING_REPLICAS' | grep -q "value: \"$count\"" \
    || { echo "PROVISIONING_REPLICAS does not follow replicaCount=$count" >&2; exit 1; }
  echo "$out" | grep -q "replicas: $count\$" \
    || { echo "the Deployment does not run replicaCount=$count" >&2; exit 1; }
done

echo "replica count cases passed"

# The install and revision provisioning is told (EXC-1290); run here so that CI runs it.
sh "$(dirname -- "$0")/release-identity.sh"
