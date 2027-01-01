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

On the **target cluster**, create a ServiceAccount with the same rights as
matrix 1 (see [k8s-in-cluster.md](./k8s-in-cluster.md)), then generate a
long-lived token. The rights are Helm templates, not plain YAML, so render them
with the chart from this repository and apply the output on the target cluster:

```bash
kubectl --context=target create namespace excalibase-platform
kubectl --context=target create serviceaccount excalibase-provisioning -n excalibase-platform

helm template provisioning charts/provisioning -n excalibase-platform \
  --set namespace=excalibase-platform,serviceAccount.name=excalibase-provisioning,studioUrl=https://x,trustedProxyCIDRs=127.0.0.1/32,setupToken.existingSecret=x \
  -s templates/clusterrole.yaml -s templates/tenant-role.yaml -s templates/clusterrolebinding.yaml \
  -s templates/queue-note-role.yaml \
  | kubectl --context=target apply -f -
```

This creates the two ClusterRoles (the platform's and the per-project one), the
binding of the first to the ServiceAccount, the admission policies that keep
the per-project binding inside project namespaces, and the right to one
ConfigMap in `excalibase-platform` (`excalibase-queue-note`). Without that last
right the server does not start: run this again before you upgrade an older
install. The values other than the
ServiceAccount name and namespace are placeholders these templates do not
use; the chart asks for them when it renders.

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
kubectl --context=target apply -f sa-token-secret.yaml

# Extract the token and CA cert
TOKEN=$(kubectl --context=target get secret excalibase-provisioning-token \
  -n excalibase-platform -o jsonpath='{.data.token}' | base64 -d)

CA_CERT=$(kubectl --context=target get secret excalibase-provisioning-token \
  -n excalibase-platform -o jsonpath='{.data.ca\.crt}' | base64 -d)

API_URL=$(kubectl --context=target cluster-info | grep 'control plane' | \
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
# Required on Kubernetes until the first platform admin exists: the one-time
# token you then use at /setup.
export SETUP_TOKEN=$(openssl rand -hex 32)
# Required to create any project: who is bound to the per-project role, and where.
export PROJECT_NAMESPACE_ROLE=excalibase-provisioning-project
export PROVISIONING_SERVICE_ACCOUNT=excalibase-provisioning
export POD_NAMESPACE=excalibase-platform
# Platform store — Postgres required in both modes (no SQLite). Point at a
# Postgres reachable from this host (local container or managed PG).
export PLATFORM_DB_URL="postgres://platform:CHANGEME@platform-db:5432/platform?sslmode=disable"
# Edge functions: with a secret set, the server also needs a pinned runtime image
# and the address the runtimes on the target cluster reach provisioning's
# internal listener (PORT) at.
export DENO_RUNTIME_SECRET=$(openssl rand -hex 32)
export DENO_RUNTIME_IMAGE=excalibase/deno-runtime:<release>
export DENO_PROVISIONING_URL=http://platform.example.com:24005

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
SETUP_TOKEN=<openssl rand -hex 32>
PROJECT_NAMESPACE_ROLE=excalibase-provisioning-project
PROVISIONING_SERVICE_ACCOUNT=excalibase-provisioning
POD_NAMESPACE=excalibase-platform
STORAGE_PATH=/var/lib/excalibase
# Postgres required in both modes (no SQLite fallback).
PLATFORM_DB_URL=postgres://platform:CHANGEME@platform-db:5432/platform?sslmode=disable
DENO_RUNTIME_SECRET=<32-byte hex>
DENO_RUNTIME_IMAGE=excalibase/deno-runtime:<release>
DENO_PROVISIONING_URL=http://platform.example.com:24005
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

On Kubernetes the vault starts sealed: open it at `/setup` in Studio, and again after each restart of the platform (or run `excalibase-provisioning vault unseal`). Then sign in to Studio (`STUDIO_URL`) and create a project. `POST /api/provision`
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
- **`forbidden`** — RBAC on target cluster insufficient. Render and apply the
  three templates above again on the target.
- **`SETUP_TOKEN is required`** or **`project namespace access is not
  configured`** — a setting marked "Required" in the environment
  block is missing.
