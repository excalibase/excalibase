#!/usr/bin/env sh
# The serverless waker (EXC-995) is rendered only while the warm pool's flag is
# on: a DaemonSet whose token is bound to the waker audience and mounted nowhere
# else, an account no role is bound to, and a policy that lets it reach only
# provisioning's in-cluster port and the project databases.
#
#   sh charts/provisioning/tests/waker.sh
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
named = lambda kind: [d for d in docs if d["kind"] == kind and d["metadata"]["name"] == "excalibase-waker"]
if check == "off":
    found = [d["kind"] for d in docs if d["metadata"].get("name") == "excalibase-waker"]
    if found: sys.exit("off: rendered %s" % found)
    sys.exit(0)
failures = []
(ds,), (sa,), (policy,) = named("DaemonSet"), named("ServiceAccount"), named("NetworkPolicy")
pod = ds["spec"]["template"]["spec"]
container = pod["containers"][0]
if container["command"] != ["/bin/excalibase-waker"]: failures.append("command %s" % container["command"])
if sa.get("automountServiceAccountToken") is not False or pod.get("automountServiceAccountToken") is not False:
    failures.append("the account token is mounted")
sources = [s for v in pod["volumes"] for s in v.get("projected", {}).get("sources", [])]
if [s["serviceAccountToken"]["audience"] for s in sources] != ["excalibase-waker"]: failures.append("token sources %s" % sources)
env = {e["name"]: e.get("value") for e in container["env"]}
if env.get("CONTROL_PLANE_URL") != "http://provisioning.excalibase-platform.svc:24005": failures.append("control plane %s" % env.get("CONTROL_PLANE_URL"))
context = container["securityContext"]
if context.get("readOnlyRootFilesystem") is not True or context["capabilities"]["drop"] != ["ALL"]: failures.append("container context %s" % context)
bound = [d for d in docs if d["kind"] in ("RoleBinding", "ClusterRoleBinding") and any(s.get("name") == "excalibase-waker" for s in d.get("subjects", []))]
if bound: failures.append("a role is bound to the waker")
egress_ports = sorted(p["port"] for rule in policy["spec"]["egress"] for p in rule.get("ports", []) if p["protocol"] == "TCP")
if egress_ports != [53, 5432, 24005]: failures.append("egress ports %s" % egress_ports)
# Ingress (review of PR 1012): only traffic from outside the cluster reaches the
# waker. A rule with no "from" admits every pod of every namespace, and through
# the waker a sleeping database of another tenant.
open_rules = [r for r in policy["spec"].get("ingress", []) if not r.get("from")]
if open_rules: failures.append("an ingress rule admits every pod: %s" % open_rules)
cilium = [d for d in docs if d["kind"] == "CiliumNetworkPolicy" and d["metadata"]["name"] == "excalibase-waker"]
if check in ("cilium", "policy"):
    if len(cilium) != 1: failures.append("no Cilium policy for the waker")
    else:
        rules = cilium[0]["spec"]["ingress"]
        if [r.get("fromEntities") for r in rules] != [["world"]]: failures.append("cilium ingress %s" % rules)
        if rules[0]["toPorts"] != [{"ports": [{"port": "1024", "endPort": 65535, "protocol": "TCP"}]}]: failures.append("cilium ports %s" % rules[0].get("toPorts"))
        if cilium[0]["spec"]["endpointSelector"]["matchLabels"] != {"app": "excalibase-waker"}: failures.append("cilium selector")
        if policy["spec"].get("ingress"): failures.append("the K8s policy also admits ingress: %s" % policy["spec"]["ingress"])
elif cilium: failures.append("a Cilium policy rendered without the Cilium API or waker.ciliumPolicy")
deployment = next(d for d in docs if d["kind"] == "Deployment" and "provisioning" in d["metadata"]["name"])
envs = deployment["spec"]["template"]["spec"]["containers"][0]["env"]
names = [e["name"] for e in envs]
dupes = sorted({n for n in names if names.count(n) > 1})
if dupes: failures.append("duplicate env keys %s" % dupes)
ingress_env = [e.get("value") for e in envs if e["name"] == "SERVERLESS_WAKER_INGRESS"]
want_env = {"cilium": ["cilium"], "policy": ["cilium"], "cidrs": ["cidrs"]}.get(check, [])
if ingress_env != want_env: failures.append("SERVERLESS_WAKER_INGRESS %s, want %s" % (ingress_env, want_env))
if check == "cidrs":
    blocks = [f["ipBlock"] for r in policy["spec"].get("ingress", []) for f in r.get("from", [])]
    if blocks != [{"cidr": "203.0.113.0/24"}, {"cidr": "2001:db8::/32"}]: failures.append("ipBlock %s" % blocks)
    if any("0.0.0.0/0" in str(b) or "::/0" in str(b) or "except" in b for b in blocks): failures.append("ipBlock admits more than the listed ranges: %s" % blocks)
if check == "policy" and len(cilium) != 1: failures.append("waker.ciliumPolicy did not render the Cilium policy")
if failures: sys.exit("%s: " % check + "; ".join(failures))
' "$check"
}

refuses() { # refuses <what> <message part> [helm args...]: the render must fail naming the value to set
  what=$1; part=$2; shift 2
  # shellcheck disable=SC2086
  if out=$(helm template t "$CHART" $BASE "$@" 2>&1); then
    echo "$what: rendered, it must be refused" >&2; exit 1
  fi
  case $out in *"$part"*) ;; *) echo "$what: refused without naming $part: $out" >&2; exit 1 ;; esac
}

ON="--set env.FEATURE_SERVERLESSWARMPOOL=true"
CIDRS='--set waker.allowedSourceCIDRs={203.0.113.0/24,2001:db8::/32}'
render off
# Off, nothing is rendered or demanded, and a listed range changes nothing.
render off --set 'waker.allowedSourceCIDRs={203.0.113.0/24}'
render cilium $ON --api-versions cilium.io/v2
render policy $ON --set waker.ciliumPolicy=true
render cidrs $ON $CIDRS
# A control for each refusal: the same flag renders once a way in is named.
refuses "no Cilium and no source ranges" waker.allowedSourceCIDRs $ON
refuses "a range that admits everything" "0.0.0.0/0" $ON --set 'waker.allowedSourceCIDRs={0.0.0.0/0}'
refuses "an IPv6 range that admits everything" "::/0" $ON --set 'waker.allowedSourceCIDRs={::/0}'
refuses "a bare address" "203.0.113.7" $ON --set 'waker.allowedSourceCIDRs={203.0.113.7}'
echo "waker chart cases passed"
