#!/usr/bin/env sh
# The serverless warm pool (EXC-994) needs three grants, and only while its flag
# is on: get on PersistentVolumes (which server a disk is pinned to), update on
# pods (the lease token stamped on an instance pod) and pods/resize (the in-place
# shrink and grow). Off, none of them is rendered.
#
#   sh charts/provisioning/tests/warm-pool-rbac.sh
set -eu

CHART=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
python3 -c 'import yaml' 2>/dev/null || pip3 install --quiet pyyaml
BASE="--set studioUrl=https://studio.example.test --set trustedProxyCIDRs=10.42.0.0/16 --set setupToken.existingSecret=first-admin-token"

render() { # render <check> [helm args...]
  check=$1; shift
  # shellcheck disable=SC2086
  helm template t "$CHART" $BASE "$@" | python3 -c '
import sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
check = sys.argv[1]
def role(name):
    return next(d for d in docs if d["kind"] == "ClusterRole" and d["metadata"]["name"] == name)
def verbs(r, resource):
    return {v for rule in r["rules"] if "" in rule.get("apiGroups", []) and resource in rule.get("resources", []) for v in rule["verbs"]}
cluster, tenant = role("excalibase-provisioning"), role("excalibase-provisioning-project")
failures = []
want = {
    "on": {"pv": {"get"}, "pods": {"get", "list", "watch", "delete", "update"}, "resize": {"update", "patch"}},
    "off": {"pv": set(), "pods": {"get", "list", "watch", "delete"}, "resize": set()},
}[check]
if verbs(cluster, "persistentvolumes") != want["pv"]: failures.append("persistentvolumes %s, want %s" % (sorted(verbs(cluster, "persistentvolumes")), sorted(want["pv"])))
if verbs(tenant, "pods") != want["pods"]: failures.append("tenant pods %s, want %s" % (sorted(verbs(tenant, "pods")), sorted(want["pods"])))
if verbs(tenant, "pods/resize") != want["resize"]: failures.append("pods/resize %s, want %s" % (sorted(verbs(tenant, "pods/resize")), sorted(want["resize"])))
if verbs(cluster, "pods/resize") or "update" in verbs(cluster, "pods"): failures.append("the cluster-wide role must never write pods")
if failures: sys.exit("%s: %s" % (check, "; ".join(failures)))
' "$check"
}

render off
render on --set env.FEATURE_SERVERLESSWARMPOOL=true
echo "warm pool RBAC chart cases passed"
