#!/usr/bin/env sh
# The request charts and the admin Traffic module read request counters the
# graphql and auth pods serve on an internal port (EXC-898). The chart passes
# the pods to read as REQUEST_METRICS_TARGETS, and passes nothing while none
# are named.
#
#   sh charts/provisioning/tests/request-metrics-targets.sh
set -eu

CHART=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
BASE="--set studioUrl=https://studio.example.test --set trustedProxyCIDRs=10.42.0.0/16 --set setupToken.existingSecret=first-admin-token"

# shellcheck disable=SC2086
if helm template t "$CHART" $BASE | grep -q 'REQUEST_METRICS_TARGETS'; then
  echo "REQUEST_METRICS_TARGETS is set with no targets named" >&2
  exit 1
fi

# shellcheck disable=SC2086
helm template t "$CHART" $BASE --set 'requestMetrics.targets={graphql-metrics:9464,auth-metrics:9465}' \
  | grep -A1 'name: REQUEST_METRICS_TARGETS' | grep -q '"graphql-metrics:9464,auth-metrics:9465"' \
  || { echo "REQUEST_METRICS_TARGETS is not passed to provisioning" >&2; exit 1; }

echo "request metrics target cases passed"
