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

# The pod's egress policy lets it reach the counters' ports, and only while targets are named.
# shellcheck disable=SC2086
helm template t "$CHART" $BASE | python3 -c '
import sys, yaml
policy = next(d for d in yaml.safe_load_all(sys.stdin) if d and d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == "provisioning")
ports = {p["port"] for r in policy["spec"]["egress"] for p in r.get("ports", [])}
if 9464 in ports or 9465 in ports: sys.exit("counter ports are open with no targets named")
' || exit 1
# shellcheck disable=SC2086
helm template t "$CHART" $BASE --set 'requestMetrics.targets={graphql-metrics:9464,auth-metrics:9465,other:9464}' | python3 -c '
import sys, yaml
policy = next(d for d in yaml.safe_load_all(sys.stdin) if d and d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == "provisioning")
rules = [r for r in policy["spec"]["egress"] if any(p["port"] in (9464, 9465) for p in r.get("ports", []))]
if len(rules) != 1: sys.exit("want one egress rule for the counters, got %d" % len(rules))
if sorted(p["port"] for p in rules[0]["ports"]) != [9464, 9465]: sys.exit("ports = %s" % rules[0]["ports"])
if rules[0]["to"][0]["namespaceSelector"]["matchLabels"] != {"excalibase.io/type": "platform"}: sys.exit("not limited to the platform namespace")
' || exit 1

echo "request metrics target cases passed"
