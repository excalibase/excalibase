#!/usr/bin/env sh
# A sealed pod must leave the Service: readiness asks /readyz (database, vault,
# draining), liveness stays on /healthz so a sealed vault never restarts the pod.
#
#   sh charts/provisioning/tests/readiness-probe.sh
set -eu

CHART=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
out=$(helm template t "$CHART" --set studioUrl=https://studio.example.test --set setupToken.existingSecret=first-admin-token --set trustedProxyCIDRs=10.42.0.0/16)

probe_path() {
  echo "$out" | awk -v probe="$1" '$0 ~ "^ *" probe ":" {f=1} f && /path:/ {print $2; exit}'
}

[ "$(probe_path readinessProbe)" = "/readyz" ] || { echo "readiness probe is not /readyz" >&2; exit 1; }
[ "$(probe_path livenessProbe)" = "/healthz" ] || { echo "liveness probe is not /healthz" >&2; exit 1; }
echo "readiness probe cases passed"
