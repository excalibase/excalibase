#!/usr/bin/env bash
# Held copy of an app's disk on a real cluster whose project namespace enforces the "baseline" pod security level
# exactly as server-go/internal/k8s/client.go makes it. A fake client does not enforce pod security, so the unit tests
# cannot show that the reader job's pod is admitted; this does (bug 57).
#
#   scripts/k3d-app-disk-baseline.sh [cluster-name]     (default b57; the cluster is created and deleted here)
#
# The k3d cluster has no gVisor: the pods run under a RuntimeClass that points at runc. The run says so.
set -euo pipefail

cluster=${1:-b57}
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'k3d cluster delete "$cluster" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
pinned=${B57_IMAGE:-busybox:1.37.0@sha256:bdf57e528e45e4433820e045b29b4597825a1c9e38353532d90a01445013f82e}
# The nodes get it under a name of its own: an import keeps no digest to look it up by.
image=b57-disk-tools:local

flock -o /tmp/excalibase-heavy.lock k3d cluster create "$cluster" --servers 1 --agents 0 --no-lb --wait --timeout 300s \
  --kubeconfig-update-default=false --kubeconfig-switch-context=false
k3d kubeconfig get "$cluster" > "$work/admin.kubeconfig"
chmod 600 "$work/admin.kubeconfig"
export KUBECONFIG="$work/admin.kubeconfig"

docker image inspect "$pinned" >/dev/null 2>&1 || docker pull "$pinned"
docker tag "$pinned" "$image"
"$root/scripts/k3d-import-image.sh" "$cluster" "$image"

kubectl apply -f - <<'YAML'
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata: {name: b57-runc}
handler: runc
YAML
# provisioning's own tenant role, from the chart (the template's conditional blocks left out)
awk '/^---/{exit} {print}' "$root/charts/provisioning/templates/tenant-role.yaml" | grep -v '{{' | kubectl apply -f -
kubectl create namespace excalibase
kubectl -n excalibase create serviceaccount provisioning

# The second kubeconfig acts as provisioning's service account, so the run holds only what the chart grants it.
python3 - "$work" <<'PY'
import sys
w = sys.argv[1]
text = open(w + "/admin.kubeconfig").read()
open(w + "/tenant.kubeconfig", "w").write(text.replace("  user:\n", "  user:\n    as: system:serviceaccount:excalibase:provisioning\n", 1))
PY
chmod 600 "$work/tenant.kubeconfig"

cd "$root/server-go"
B57_ADMIN_KUBECONFIG="$work/admin.kubeconfig" B57_TENANT_KUBECONFIG="$work/tenant.kubeconfig" \
B57_RUNTIME_CLASS=b57-runc B57_IMAGE="$image" \
  flock -o /tmp/excalibase-heavy.lock go test ./internal/service/ -tags k3d -run TestK3dHeldAppDisk -v -count=1 -timeout 20m
