# Matrix 1: K8s in-cluster

The platform runs inside the same Kubernetes cluster it provisions databases
on. `client-go` picks up the mounted ServiceAccount automatically. This is the
recommended production topology.

Works on any K8s distro — managed (EKS/GKE/AKS), self-hosted multi-node
(RKE2), or single-node (k0s, k3s, MicroK8s — including rootless). Single-node
distros make this matrix viable for homelab / VPS deployments while keeping
the ServiceAccount + Role + namespace isolation surface that Docker mode
lacks.

## Prerequisites

- Kubernetes 1.27+
- [CloudNativePG](https://cloudnative-pg.io/) operator installed
- [metrics-server](https://github.com/kubernetes-sigs/metrics-server) installed
- An ingress controller (nginx, traefik, etc.)
- cert-manager (recommended for TLS)

## Install operators

```bash
kubectl apply --server-side -f \
  https://raw.githubusercontent.com/cloudnative-pg/cloudnative-pg/release-1.30/releases/cnpg-1.30.1.yaml

kubectl apply -f \
  https://github.com/kubernetes-sigs/metrics-server/releases/latest/download/components.yaml
```

## ServiceAccount and RBAC

The Helm chart below creates the ServiceAccount (`serviceAccount.name`, default
`provisioning-sa`) and its rights; you do not write them by hand. They are kept
small on purpose:

- `charts/provisioning/templates/clusterrole.yaml`: cluster-wide, only what
  cannot be limited to one project: create namespaces, read nodes, storage
  classes and runtime classes for capacity and checks, list pods and volume
  claims in every namespace (read only, for capacity and for a deleted
  project's drain), and bind the per-project role. Optional parts of the chart
  add rights of their own, for example reading volumes and creating token
  reviews for the serverless waker and reading the kubelets' stats for network
  metering; read the file for the exact list before you install.
- `charts/provisioning/templates/tenant-role.yaml`: everything inside one
  project's namespace (its database, secrets, pods, apps). It is bound only by
  a RoleBinding the platform creates in each project namespace, never
  cluster-wide.
- `charts/provisioning/templates/release-role.yaml`: read its own pod and
  ReplicaSet.

## Helm install

The repo ships a Helm chart at `charts/provisioning/`. Minimal values for
self-hosted:

```yaml
# values.yaml
namespace: excalibase-platform
image:
  repository: excalibase/provisioning
  tag: "<release>"   # a released version

env:
  DEPLOYMENT_MODE: "selfhosted"
  CORS_ORIGINS: "https://your-studio.example.com"

# Required: the Studio origin that emailed links open.
studioUrl: "https://studio.your-domain.example.com"

# Required: a Secret with the one-time first-admin token
# (kubectl create secret generic first-admin-token --from-literal=token="$(openssl rand -hex 32)").
setupToken:
  existingSecret: first-admin-token

# Required: the ingress controller's pod CIDR: the only peers whose X-Forwarded-For
# provisioning's public listener (service.publicPort) believes.
trustedProxyCIDRs: "10.42.0.0/16"

# The platform store (Postgres): a Secret holding PLATFORM_DB_URL.
platformDB:
  enabled: true
  existingSecret: platform-db-credentials
  existingSecretKey: PLATFORM_DB_URL

ingress:
  enabled: true
  host: api.your-domain.example.com
```

For cloud mode, add:

```yaml
env:
  DEPLOYMENT_MODE: "cloud"

# Without adminConsole.host a cloud install has no admin console (every
# /api/admin route answers 404). With a host it must be fenced: behind Cloudflare Access
# (adminAccess) or by a source allow-list (adminConsole.allowCidrs), or the server refuses
# to start (see adminConsole and adminAccess in values.yaml).
adminConsole:
  host: admin.example.com
adminAccess:
  teamDomain: yourteam.cloudflareaccess.com
  audience: "<the Access application's AUD tag>"
```

Then:

```bash
helm install provisioning ./charts/provisioning -n excalibase-platform -f values.yaml
```

## How client-go finds the cluster

When the platform pod is running inside Kubernetes with a ServiceAccount
mounted, `client-go` reads `/var/run/secrets/kubernetes.io/serviceaccount/`
and connects to `kubernetes.default.svc`. You do **not** need to set
`KUBE_API_URL`, `KUBECONFIG_PATH`, or any of the remote-cluster variables.

Fallback order (from `internal/k8s/client.go`):

1. `KUBE_API_URL` + `KUBE_BEARER_TOKEN` (remote API — matrix 2)
2. `KUBECONFIG_PATH` (explicit file path)
3. `KUBECONFIG` env var
4. **In-cluster config** — this is what matrix 1 uses
5. `~/.kube/config` fallback

## Verification

```bash
# Pod should be Running
kubectl get pods -n excalibase-platform

# Health check
kubectl port-forward -n excalibase-platform svc/provisioning 24005:24005 &
curl http://localhost:24005/healthz

```

Then register the first admin with the token from `setupToken`, sign in to
Studio and create a project; a self-hosted install uses the default
organisation. `POST /api/provision` needs a signed-in caller.

## Troubleshooting

- **`forbidden: cannot list resource ...`** — ClusterRoleBinding not applied
  or ServiceAccount name mismatch. Check `serviceAccount.name` in your values.
- **`dial tcp: lookup kubernetes.default.svc: no such host`** — pod isn't
  running in-cluster, or the ServiceAccount token isn't mounted. Check
  `automountServiceAccountToken`.
- **Edge functions fail with 503** — `DENO_RUNTIME_SECRET` not set or
  mismatched between platform and Deno runtime pods.
