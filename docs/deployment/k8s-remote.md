# Matrix 2: K8s remote

The platform runs outside Kubernetes (binary on a VM, Docker container, or a
different cluster) and provisions databases on a **remote** Kubernetes cluster
via its API server URL and a ServiceAccount bearer token.

Use this when:

- You want the platform to be a long-running binary on a VM, not a pod.
- You run the platform in a management cluster and provision to tenant
  clusters.
- You're developing locally against a remote minikube / kind / EKS.

## Target cluster setup

On the **target cluster**, create a ServiceAccount + ClusterRoleBinding
with the same rights as matrix 1: the ClusterRole and the per-project role in
`charts/provisioning/templates/clusterrole.yaml` and `tenant-role.yaml`, bound
to the ServiceAccount as `clusterrolebinding.yaml` does (see
[k8s-in-cluster.md](./k8s-in-cluster.md)). Then generate a long-lived token.
Creating the ServiceAccount itself is left to you:

```bash
kubectl create namespace excalibase-platform
kubectl create serviceaccount excalibase-provisioning -n excalibase-platform
```

```yaml
# sa-token-secret.yaml
apiVersion: v1
kind: Secret
metadata:
  name: excalibase-provisioning-token
  namespace: excalibase-platform
  annotations:
    kubernetes.io/service-account.name: excalibase-provisioning
type: kubernetes.io/service-account-token
```

```bash
kubectl apply -f sa-token-secret.yaml

# Extract the token and CA cert
TOKEN=$(kubectl get secret excalibase-provisioning-token \
  -n excalibase-platform -o jsonpath='{.data.token}' | base64 -d)

CA_CERT=$(kubectl get secret excalibase-provisioning-token \
  -n excalibase-platform -o jsonpath='{.data.ca\.crt}' | base64 -d)

API_URL=$(kubectl cluster-info | grep 'control plane' | \
  awk -F'at ' '{print $2}' | sed 's/\x1b\[[0-9;]*m//g')
```

## Platform environment

Run the platform binary (or a Docker container) with these environment
variables:

```bash
export DEPLOYMENT_MODE=selfhosted
export CORS_ORIGINS="https://studio.example.com"
export PUBLIC_BASE_URL="https://api.example.com"
export STUDIO_URL="https://studio.example.com"
export STORAGE_PATH=/var/lib/excalibase
# No proxy in front: clients reach PORT directly. The public listener is
# required but unused here; it must use a port other than PORT.
export PUBLIC_PORT=24006
export TRUSTED_PROXY_CIDRS=127.0.0.1
# Platform store — Postgres required in both modes (no SQLite). Point at a
# Postgres reachable from this host (local container or managed PG).
export PLATFORM_DB_URL="postgres://platform:CHANGEME@platform-db:5432/platform?sslmode=disable"
export DENO_RUNTIME_SECRET=$(openssl rand -hex 32)

# Remote K8s API
export KUBE_API_URL="$API_URL"
export KUBE_BEARER_TOKEN="$TOKEN"

# Option A: pass CA cert inline
export KUBE_CA_CERT="$CA_CERT"

# Option B: disable TLS verification (DEV ONLY — do not use in production)
# export KUBE_INSECURE_SKIP_VERIFY=true

./excalibase-provisioning
```

`excalibase-provisioning` is the binary built from `server-go/cmd/server`.

## How client-go resolves the target

From `server-go/internal/k8s/client.go`, the priority order is:

1. **`KUBE_API_URL` + `KUBE_BEARER_TOKEN`** ← this matrix
2. `KUBECONFIG_PATH`
3. `KUBECONFIG` env var
4. In-cluster config
5. `~/.kube/config`

If both `KUBE_API_URL` and `KUBE_BEARER_TOKEN` are set, the client builds a
`rest.Config` directly — no kubeconfig file needed.

- TLS: if `KUBE_CA_CERT` is set, it's used as the CA bundle. Otherwise the
  system trust store is used. `KUBE_INSECURE_SKIP_VERIFY=true` disables
  verification entirely, whatever `KUBE_CA_CERT` says.
- The target cluster must be network-reachable from wherever the platform
  runs. For clouds, this usually means a public API endpoint or a VPN/
  PrivateLink to a private one.

## Running as a systemd service

```ini
# /etc/systemd/system/excalibase-provisioning.service
[Unit]
Description=Excalibase Provisioning
After=network.target

[Service]
Type=simple
User=excalibase
EnvironmentFile=/etc/excalibase/provisioning.env
ExecStart=/usr/local/bin/excalibase-provisioning
Restart=on-failure
RestartSec=5s

[Install]
WantedBy=multi-user.target
```

`/etc/excalibase/provisioning.env`:

```env
DEPLOYMENT_MODE=selfhosted
CORS_ORIGINS=https://studio.example.com
PUBLIC_BASE_URL=https://api.example.com
STUDIO_URL=https://studio.example.com
PUBLIC_PORT=24006
TRUSTED_PROXY_CIDRS=127.0.0.1
STORAGE_PATH=/var/lib/excalibase
# Postgres required in both modes (no SQLite fallback).
PLATFORM_DB_URL=postgres://platform:CHANGEME@platform-db:5432/platform?sslmode=disable
DENO_RUNTIME_SECRET=<32-byte hex>
KUBE_API_URL=https://target-cluster.example.com:6443
KUBE_BEARER_TOKEN=<token>
KUBE_CA_CERT=<pem with \n escaped>
```

## Verification

```bash
./excalibase-provisioning &
curl http://localhost:24005/healthz      # answers: ok
curl http://localhost:24005/readyz
```

Sign in to Studio (`STUDIO_URL`) and create a project. `POST /api/provision`
needs a signed-in caller, so it is not a one-line `curl`. On the target
cluster, the project's namespace carries the label `excalibase.io/type=project`:

```bash
kubectl --context=target get ns -l excalibase.io/type=project
```

## Troubleshooting

- **`Unauthorized` or `401`** — token expired or wrong ServiceAccount. The
  Secret annotation must match the ServiceAccount name.
- **`x509: certificate signed by unknown authority`** — `KUBE_CA_CERT` missing
  or malformed. Escape newlines as `\n` when setting via env file, or point to
  the file contents correctly.
- **Timeouts** — platform host can't reach the cluster API. Check firewall
  rules, security groups, or VPN.
- **`forbidden`** — RBAC on target cluster insufficient. Re-apply the
  ClusterRole and the per-project role of matrix 1 on the target.
