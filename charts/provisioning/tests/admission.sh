#!/usr/bin/env sh
# On a real cluster with the chart installed: the admission policies refuse what
# the RBAC alone would let provisioning do (EXC-484). Each refusal has a matching
# case that is admitted, so a policy that refuses everything cannot pass.
#
#   sh charts/provisioning/tests/admission.sh <platform-namespace> [project-namespace]
set -eu

NS=${1:?platform namespace}
PROJECT=${2:-org-smoke-proj}
AS="system:serviceaccount:$NS:provisioning-sa"
fail=0
as_prov() { kubectl --as="$AS" "$@"; }
bad() { echo "FAIL $1"; fail=1; }

binding() { # binding <namespace> <name> <subjects-yaml>
  cat <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: $2, namespace: $1}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: excalibase-provisioning-project}
subjects: $3
YAML
}
SELF="[{kind: ServiceAccount, name: provisioning-sa, namespace: $NS}]"
TWO="[{kind: ServiceAccount, name: provisioning-sa, namespace: $NS}, {kind: ServiceAccount, name: other, namespace: $NS}]"
OTHER="[{kind: ServiceAccount, name: other, namespace: $NS}]"

# Admission policies take a moment to take effect: wait for the first refusal.
for _ in $(seq 1 30); do
  binding default probe "$SELF" | as_prov create --dry-run=server -f - >/dev/null 2>&1 || break
  sleep 2
done

binding "$PROJECT" probe "$SELF" | as_prov create --dry-run=server -f - >/dev/null 2>&1 || bad "provisioning's own binding in a project namespace was refused"
binding default probe "$SELF" | as_prov create --dry-run=server -f - >/dev/null 2>&1 && bad "a binding in a namespace that is not a project was admitted"
binding "$PROJECT" probe "$TWO" | as_prov create --dry-run=server -f - >/dev/null 2>&1 && bad "a binding with a second subject was admitted"
binding "$PROJECT" probe "$OTHER" | as_prov create --dry-run=server -f - >/dev/null 2>&1 && bad "a binding for another subject was admitted"

namespace() { # namespace <name> [enforce]
  if [ -n "${2:-}" ]; then
    printf 'apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n  labels: {"pod-security.kubernetes.io/enforce": "%s"}\n' "$1" "$2"
  else
    printf 'apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n' "$1"
  fi
}
# Each policy takes effect on its own, so this one is waited for too.
for _ in $(seq 1 30); do
  namespace admission-probe privileged | as_prov create --dry-run=server -f - >/dev/null 2>&1 || break
  sleep 2
done
namespace admission-probe baseline | as_prov create --dry-run=server -f - >/dev/null 2>&1 || bad "a baseline namespace was refused"
namespace admission-probe restricted | as_prov create --dry-run=server -f - >/dev/null 2>&1 || bad "a restricted namespace was refused"
namespace admission-probe privileged | as_prov create --dry-run=server -f - >/dev/null 2>&1 && bad "a privileged namespace was admitted"
namespace admission-probe | as_prov create --dry-run=server -f - >/dev/null 2>&1 && bad "a namespace with no pod security label was admitted"

# The container label (EXC-946): added once to a project namespace, nothing else about it changes.
CONTAINER=excalibase.io/container
relabel() { as_prov label ns "$@" --dry-run=server >/dev/null 2>&1; }
for _ in $(seq 1 30); do
  relabel "$PROJECT" "$CONTAINER=not-a-container" || break
  sleep 2
done
relabel "$PROJECT" "$CONTAINER=prj-aaaaaaaaaaaa" || bad "adding the container label to a project namespace was refused"
relabel "$PROJECT" "$CONTAINER=not-a-container" && bad "a container label that is not a container id was admitted"
relabel "$PROJECT" "$CONTAINER=prj-aaaaaaaaaaaa" other=label && bad "another label added with the container label was admitted"
relabel "$PROJECT" excalibase.io/type=platform --overwrite && bad "changing a project namespace's type was admitted"
relabel default "$CONTAINER=prj-aaaaaaaaaaaa" && bad "a namespace that is not a project was labelled"
annotate() { as_prov annotate ns "$@" --dry-run=server >/dev/null 2>&1; }
annotate "$PROJECT" probe=1 && bad "an annotation change was admitted"
# The number of our own work (EXC-1479): these two annotations and no other, with and without the container label.
CLAIM="excalibase.io/claim-number=7 excalibase.io/claim-job=probe"
annotate "$PROJECT" $CLAIM || bad "the claim annotations on a project namespace were refused"
annotate "$PROJECT" $CLAIM probe=1 && bad "another annotation was added with the claim annotations"
annotate default $CLAIM && bad "the claim annotations were written on a namespace that is not a project"
kubectl annotate ns "$PROJECT" probe=1 >/dev/null
annotate "$PROJECT" $CLAIM probe=2 --overwrite && bad "another annotation was changed with the claim annotations"
annotate "$PROJECT" $CLAIM probe- && bad "another annotation was removed with the claim annotations"
kubectl annotate ns "$PROJECT" probe- >/dev/null
# Each probe adds the allowed label too, so only the extra change can be what refuses it.
metapatch() { as_prov patch ns "$PROJECT" --type=merge --dry-run=server -p "{\"metadata\":{\"labels\":{\"$CONTAINER\":\"prj-aaaaaaaaaaaa\"}$1}}" >/dev/null 2>&1; }
metapatch '' || bad "the container label alone, sent as a patch, was refused"
metapatch ',"finalizers":["probe.excalibase.io/hold"]' && bad "a namespace finalizer was added with the container label"
metapatch ',"ownerReferences":[{"apiVersion":"v1","kind":"ConfigMap","name":"probe","uid":"00000000-0000-0000-0000-000000000001"}]' && bad "an owner reference was added with the container label"
kubectl label ns "$PROJECT" "$CONTAINER=prj-aaaaaaaaaaaa" >/dev/null
relabel "$PROJECT" "$CONTAINER=prj-bbbbbbbbbbbb" --overwrite && bad "the container label was moved to another container"
relabel "$PROJECT" "$CONTAINER-" && bad "the container label was removed"
annotate "$PROJECT" $CLAIM || bad "the claim annotations beside the container label were refused"
kubectl label ns "$PROJECT" "$CONTAINER-" >/dev/null

as_prov auth can-i get deployments/cnpg-controller-manager -n cnpg-system >/dev/null 2>&1 || bad "the operator check cannot read the CloudNativePG deployment"
as_prov auth can-i get secrets -n default >/dev/null 2>&1 && bad "provisioning reads secrets outside a project namespace"

[ "$fail" -eq 0 ] && echo "admission cases passed"
exit "$fail"
