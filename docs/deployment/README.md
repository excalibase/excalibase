# Deployment

Excalibase Provisioning ships as a single Go binary + React frontend. Pick a
deployment matrix based on where the platform runs and where it provisions
databases.

| # | Matrix | Platform runs on | Provisions to | Page |
|---|---|---|---|---|
| 1 | **K8s in-cluster** | Kubernetes | Same cluster (ServiceAccount) | [k8s-in-cluster.md](./k8s-in-cluster.md) |
| 2 | **K8s remote** | Binary / Docker / another cluster | Remote Kubernetes via API + bearer token | [k8s-remote.md](./k8s-remote.md) |
| 3 | **Docker local** | Docker host | Same host via `/var/run/docker.sock` | [docker-local.md](./docker-local.md) |
| 4 | **Docker remote + TLS** | Anywhere | Remote Docker host over TCP + TLS | [docker-remote-tls.md](./docker-remote-tls.md) |

To run without any cloud account (your own SMTP relay, manual vault unseal,
bundled object store), see [self-host.md](./self-host.md).

For what survives losing a server, and what an install needs for it, see
[high-availability.md](./high-availability.md).

For a production install of matrix 1 with the all-in-one Helm chart
(`charts/platform-aio` in `excalibase-service`) — prerequisites, secrets,
install order, day-2 and troubleshooting — follow
[production-k8s-runbook.md](./production-k8s-runbook.md).

All four support both deployment modes:

- **`DEPLOYMENT_MODE=selfhosted`** (default) — Postgres platform store and
  vault, single default org, no billing/tier enforcement. All features
  unlocked. On docker the vault auto-inits on first boot and auto-unseals on restart; on k8s the chart bootstrap Job does this.
- **`DEPLOYMENT_MODE=cloud`** — Postgres platform store and vault, multi-org,
  tier enforcement. Vault init/unseal is done by the bootstrap Job.

The platform store and the vault are **Postgres in both modes** —
`PLATFORM_DB_URL` is always required (SQLite and bbolt were removed to avoid
maintaining two backends). On a single host, run a Postgres container
alongside the platform for its own state (see docker-local.md).

## Serverless databases (experimental, off by default)

On Kubernetes, `serverless.enabled=true` in `charts/provisioning` lets idle Free
databases sleep. It needs a cluster that serves Cilium's policy API and applies
to PostgreSQL with one copy only. With it `false`, the default, no waker or warm
pool is installed and every database is always on.

**Upgrading an install that already has sleeping databases:** before the
upgrade, wake each one and switch it to always-on in its project settings, or
set `serverless.enabled=true`. With it off, nothing can wake a sleeping database.

## Which matrix should I use?

- **Running on Kubernetes and want to provision databases on the same
  cluster?** → matrix 1.
- **Running the platform outside Kubernetes (dev laptop, VM, different
  cluster) but want workloads provisioned on a target Kubernetes cluster?** →
  matrix 2.
- **Don't want Kubernetes, single host you control?** → matrix 3.
- **Don't want Kubernetes, dedicated remote Docker host?** → matrix 4.

> **Single-host ≠ Docker-only.** Single-node K8s distros (k0s, k3s, RKE2,
> MicroK8s — including rootless) are first-class production targets for
> matrix 1. Docker mode trades operational simplicity for a weaker isolation
> surface — the daemon is root-equivalent and there are no per-project
> namespaces or NetworkPolicies. Pick K8s mode when you want that surface;
> pick Docker mode when you want fewer moving parts.

Matrices 3 and 4 use the Docker provisioner (`PROVISIONER_MODE=docker`).
K8s provisioner is the default.

## Shared environment variables

These apply to every matrix. Matrix-specific pages cover the rest.

| Variable | Required | Default | Purpose |
|---|---|---|---|
| `DEPLOYMENT_MODE` | no | `selfhosted` | exactly `selfhosted` or `cloud` (any other value, even `Cloud` or an empty string, stops the boot); unset means `selfhosted`. Cloud serves no admin console unless `ADMIN_HOST` is set; with it, either `ADMIN_ACCESS_TEAM_DOMAIN` and `ADMIN_ACCESS_AUD` (Cloudflare Access) or `ADMIN_ALLOW_CIDRS` is required or it refuses to start |
| `PORT` | no | `24005` | Internal listener for in-cluster callers; X-Forwarded-For is ignored |
| `PUBLIC_PORT` | **yes** | — | Listener only the edge reaches; must differ from `PORT`. The server refuses to start without it. |
| `TRUSTED_PROXY_CIDRS` | **yes** | — | The edge's addresses; the public listener believes X-Forwarded-For only from them. |
| `CORS_ORIGINS` | yes | `https://app.excalibase.io` | Comma-separated allow-list. No default means no origin allowed — fail-closed. |
| `PUBLIC_BASE_URL` | yes | `https://api.excalibase.io` | Base URL for edge function invoke + SDK snippets. |
| `STUDIO_URL` | **yes** | — | Studio origin that verification and password-reset emails link to. The server refuses to start without it. |
| `ADMIN_ALLOW_CIDRS` | no | — | comma-separated addresses and CIDRs allowed to reach the admin host, for an install without Cloudflare Access. Needs `ADMIN_HOST`. A request from any other address gets 403 on the admin host; the address is the one the edge resolved through `TRUSTED_PROXY_CIDRS`, never a header the client wrote. A catch-all (`0.0.0.0/0`, `::/0`) or an unreadable entry stops the boot. With Access set too, both are demanded |
| `ADMIN_GITHUB_CLIENT_ID`, `ADMIN_GITHUB_CLIENT_SECRET` | no | — | GitHub OAuth app for sign-in on the admin host (needs `ADMIN_HOST`; set both or neither). GitHub allows one callback per app, so this is a second app whose callback is `https://<ADMIN_HOST>/api/auth/oauth/github/callback`. Without it GitHub sign-in on the admin host is refused. Google reuses the Studio client: add `https://<ADMIN_HOST>/api/auth/oauth/google/callback` as a second redirect URI. A sign-in finishes on the host it started on |
| `AUTH_INTERNAL_URL` | for SDK keys | — | excalibase-auth inside the platform network. Studio's SDK key management answers 503 without it. |
| `LOG_LEVEL` | no | `debug` | `debug`, `info`, `warn`, `error` |
| `STORAGE_PATH` | no | `../provisioning-data` | Folder the server keeps files of its own in. With the Docker provisioner, and for a server on k8s that is given no `POD_NAMESPACE`, the server has to be able to write in it, or to make it: it keeps the file `queue-note` there and does not start when it may not, also when `VAULT_UNSEAL_KEY` is set. Keep the file, and back the folder up. The Docker provisioner also keeps the auto-generated vault unseal key there (`unseal.key`), unless `VAULT_UNSEAL_KEY` is set; on k8s the bootstrap Job holds that key. |
| `PLATFORM_DB_URL` | **yes** | — | Postgres DSN for the platform store. Required in both modes (no SQLite fallback). |
| `VAULT_URL` | optional | — | If set, use remote vault over HTTP instead of embedded. |
| `VAULT_PAT` | with `VAULT_URL` | — | Personal access token for remote vault. |
| `NATS_URL` | optional | — | NATS server for policy-change events and CDC. |
| `DENO_RUNTIME_IMAGE` | k8s mode | none | Image for per-project edge function runtimes: `name@sha256:<64 hex>`, or a tag `X.Y.Z`, `vX.Y.Z`, `main-<sha>` or `release-X.Y-<sha>`. Any other tag (`latest`, `main`, `1.7`, `stable`) or none stops boot. Docker mode runs no function pods. |
| `DENO_NAMESPACE` | no | `serverless` | Namespace for the shared-fallback Deno runtime. |
| `DENO_RUNTIME_SECRET` | yes (for edge functions) | — | HMAC secret between platform and Deno runtime. |
| `EDGE_ON_NODES` | on a cluster of several nodes | `false` | `true` lets apps and functions call a public platform host that resolves to another node: TCP 80 and 443 of the other nodes, which the edge answers there, and nothing else of them. Needs the edge pods named (`EDGE_NAMESPACE`, `EDGE_POD_LABELS`, `EDGE_POD_PORTS`). Only where every node's 80 and 443 are the edge's: anything else listening there becomes reachable from every app. A running app gets the rule at its next deploy, a function runtime at its next deploy or allowlist change. No effect on one node. |
| `EDGE_NODE_ADDRESSES` | with `EDGE_ON_NODES` and `FUNCTION_EGRESS_POLICY=networkpolicy` | — | The nodes' addresses, comma-separated. Cilium policies know the nodes by themselves; a NetworkPolicy does not. |
| `FUNCTION_EGRESS_POLICY` | no | `networkpolicy` | How each project's function runtime is fenced: `cilium` admits the outbound allowlist by host name (CiliumNetworkPolicy `toFQDNs`, Cilium 1.19+); `networkpolicy` opens public addresses on the allowlisted ports. Anything else stops the server at boot. See [functions-egress.md](../functions-egress.md). |
| `EXCALIBASE_FN_EGRESS_DEFAULT_HOSTS` | no | — | Operator floor for edge-function outbound calls (`host`, `host:port`, `*.suffix`, comma-separated), unioned into every project's own allowlist. Empty = no egress until a project sets `PUT /api/projects/{id}/functions/egress`. See [functions-egress.md](../functions-egress.md). |
| `DB_EDGE_DATAPATH` | no (k8s) | — | Must be `cilium` to offer blocked addresses; the boot refuses anything else, and with it unset they are not offered. It is the operator's word that the cluster runs Cilium 1.17 or later with `bpf.lbSourceRangeAllTypes`, which reads `loadBalancerSourceRanges` as a deny list when the Service carries `service.cilium.io/src-ranges-policy: deny`. Under kube-proxy or an older Cilium the same Service would admit only the listed addresses. |
| `DB_GUARD_AUTO_*` | no (k8s) | dry-run | Automatic bans at one database's public port after failed logins or a connection flood; offered when blocked addresses are (`DB_EDGE_DATAPATH=cilium`) and `LOKI_URL` is set. Starts in dry-run. See OPERATOR.md 6.0.1 for every key. |
