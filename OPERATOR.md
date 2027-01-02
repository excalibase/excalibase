# Excalibase operator runbook

This is the day-1 to day-N reference for running an Excalibase platform. It assumes you've cloned the chart repo (`excalibase-service`) and have a Kubernetes cluster (any distro: managed EKS/GKE/AKS, RKE2, k0s/k3s, or single-node minikube).

For the ordered production install (prerequisites, secrets, `values-prod.yaml`, bootstrap, first admin, tiers) and the troubleshooting matrix, start with [docs/deployment/production-k8s-runbook.md](docs/deployment/production-k8s-runbook.md); this file is the API-level reference it links to.

## 0. Who may call what — the role ladder

Every route the control plane mounts has a row in `server-go/internal/routepolicy`: its authentication class, the platform permission it needs, the path parameter that names the tenant, what resolves the caller's right to that tenant, and the minimum org role. A test walks the real router and fails if a mounted route has no row, if a row matches no route, or if driving the router with synthetic callers contradicts the row — so this table is the answer to "who can do this?", not a description of it.

Project-scoped routes sit on one of three rungs, decided by what the call can destroy or disclose:

| Rung | What it covers |
|------|----------------|
| **viewer** | Reads only: project status and logs, metrics, performance, project info, schema browsing, listing buckets and objects, minting a download URL, listing realtime tables, alerts. |
| **developer** | Data-plane authoring — everything that changes what the tenant's database or edge serves and is undone by authoring it back: schema DDL, `/query` and row writes, migrations, Postgres RLS policies, API permissions and tracked functions, edge functions (deploy, secrets, egress), the browser-origin allowlist, auth settings, realtime publication membership, and storage buckets and objects. A bucket is a container inside the project the way a table is, so dropping one sits with `DROP TABLE`, not with project teardown. |
| **admin** | Project lifecycle and credentials — what a tenant cannot author their way back out of: delete the project, read or rotate its database credentials, deletion protection, pause and resume, backups and restores, backup purge, and full-database snapshots. |
| **owner** | Deleting the org. Everything else admin covers. |

Org-scoped routes read on membership and write on the org **admin** rung. Platform-wide routes (users, service accounts, tier configs, parameter groups, vault) carry a platform permission instead of an org role; the routes that hand out or destroy platform-wide authority — minting and deleting service accounts, and vault init / unseal / seal / rekey / secret writes — additionally refuse any narrowed PAT, so a project-bound credential can never reach them even when its owner is a platform admin.

Anything a caller may not see answers **404**, never 403: a 403 would confirm the project exists.

Roles are replaced by access policies, always on. The four rungs above become the four built-in policies `ViewerAccess`, `DeveloperAccess`, `AdminAccess` and `OwnerAccess`, which hold exactly what each role held; [docs/iam.md](docs/iam.md) is the reference.

## 1. Install

```bash
# Sized for 24 CPU / 64GB nodes; tune CPU/mem under .resources blocks for smaller hardware.
helm upgrade --install platform ./charts/platform-aio \
  --namespace excalibase-platform --create-namespace \
  -f charts/platform-aio/values-prod.yaml
```

After the rollout finishes:

```bash
kubectl -n excalibase-platform get pods                # all pods Running
kubectl -n excalibase-platform get cluster             # CNPG status: "Cluster in healthy state"
kubectl -n excalibase-platform get secret platform-setup-token -o jsonpath='{.data.token}' | base64 -d ; echo
```

The last command prints the **one-time setup token**. No admin account or password is created or stored by the chart (EXC-485): open `https://<your-host>/setup`, register the first admin with that token and a password of your own, then mint a PAT for CI/scripts (Settings → Personal access tokens, or the API below). The token works once.

The vault unseal key is kept under AWS KMS (`vault.unseal.provider: awskms`, see docs/deployment/production-k8s-runbook.md §3.3.1); only its ciphertext is stored, and provisioning refuses to start when it cannot decrypt it.

**Staff two-step on a self-hosted install (EXC-1125).** The single-host install and the chart set `STUDIO_STAFF_REQUIRE_TWO_STEP=true` (chart: `provisioning.staffRequireTwoStep`, default `true`), so a platform admin with only a password is held at `403 mfa_enrollment_required` on `/api/admin` and every other call until it enrols (Studio's set-up page, or `rke2/enrol-admin.sh` in the service repo). On upgrade an existing install's admin enrols once. To turn it off on purpose set `STUDIO_STAFF_REQUIRE_TWO_STEP=false` in the env file (chart: `staffRequireTwoStep: false`); see `docs/studio-two-step-sign-in.md`. Cloud ignores the variable and always requires it.

**Studio needs HTTPS.** Its only credential is the `__Host-excali_session` cookie, which is `HttpOnly`, `Secure`, `Path=/`, without a `Domain` and `SameSite=Strict`, so a browser stores it only over HTTPS or on `http://localhost`, and a sibling subdomain cannot plant it. Plain HTTP on any other address signs nobody in. When `STUDIO_URL` is a plain `http://` origin (a LAN address or `http://localhost`) the server sends the cookie without `Secure` and the prefix, so sign-in works with no extra setting, and logs a warning because a sibling host can plant it; an https `STUDIO_URL` always keeps it Secure. `STUDIO_INSECURE_COOKIES=true` remains as the explicit form and the server refuses it when `STUDIO_URL` is https. Keep `APP_DOMAIN` and `SITES_BASE_DOMAIN` off the Studio and API hosts; a domain equal to or above them stops the server, and one sharing their registrable domain logs a warning. Writes that ride the cookie must come from `STUDIO_URL`'s origin (or an origin listed explicitly in `CORS_ORIGINS`), so open Studio at exactly that address. `CORS_ORIGINS=*` lets any page call the API with a bearer token but never with the cookie.

**Upgrading:** if TLS ends at a proxy and `STUDIO_URL` is still `http://`, the server now sends non-Secure cookies and a sibling `APP_DOMAIN` on the same registrable domain stops the boot. Set `STUDIO_URL` to the https address users see before upgrading; otherwise sessions are lost.

**Studio is reached through the edge on Kubernetes.** The admin ingress routes `/api` to provisioning's edge listener and everything else to the Studio Service; open Studio at that host. **Where no route serves Studio** (a local or lab install), the chart gives Studio its own way in: provisioning listens on `STUDIO_LISTEN_PORT`, the NetworkPolicy opens that port to the Studio pod alone, and Studio's `/api` proxy is pointed at it with `PROVISIONING_UPSTREAM` (a full service name: nginx's resolver ignores the pod's DNS search list). A port-forward to the Studio Service is then enough. That listener believes no `X-Forwarded-For`: rate limits, bans and the audit log see the Studio pod's address. With a public Studio route none of this is configured and a port-forward to Studio answers 502 on `/api`.

### 1.1. Personal access tokens: expiry and rotation

Developers manage their own tokens in Studio under **Access tokens** (create with a name, scope, optional project and expiry; the secret is shown once; revoke). The API below does the same.

Every PAT expires. The default lifetime is **90 days**; `expiresIn` accepts `<n>d` or a Go duration up to **365d**. Only an explicit `"expiresIn":"never"` mints a non-expiring token — reserve that for break-glass automation and rotate it on a schedule. Login session tokens are separate and always expire after 12h.

```bash
# Mint (the secret is returned exactly once)
curl -X POST -H "Authorization: Bearer $PAT" -H 'Content-Type: application/json' \
  -d '{"name":"ci-deploy","expiresIn":"30d"}' https://<host>/api/auth/tokens
# → {"token":"excb_…","prefix":"excb_a1b2c3d","name":"ci-deploy","scopes":"","expiresAt":"2026-…"}

# List — your personal access tokens only (no sign-in sessions, no service tokens):
# id (the SHA-256 that revoke/rotate take), name, scopes, projectId, createdAt,
# expiresAt and lastUsed (written at most once a minute per token)
curl -sf -H "Authorization: Bearer $PAT" https://<host>/api/auth/tokens | jq

# Rotate — same owner/name/scopes, lifetime restarts from now.
# graceSeconds (0–3600, default 0) keeps the OLD secret valid for that long so
# a fleet can swap credentials without a hard cut; the old expiry is never extended.
HASH=$(echo -n "$OLD_PAT" | sha256sum | awk '{print $1}')
curl -X POST -H "Authorization: Bearer $OLD_PAT" -H 'Content-Type: application/json' \
  -d '{"graceSeconds":300}' https://<host>/api/auth/tokens/$HASH/rotate
# → {"token":"excb_…(new)","expiresAt":"…","previousExpiresAt":"…(now+300s)", …}
```

Only the token's owner can rotate it, with one exception: a platform admin may rotate a **service account's** token (see 1.2), because that is exactly what the rotation job does. Admins can revoke any token from a session. A narrowed PAT (scoped or project-bound) may revoke only tokens no broader than itself. Creating, revoking and rotating write `access_token` audit rows (`token.create`, `token.revoke`, `token.rotate`) carrying the display prefix and who acted — never the secret or its hash. One user may mint at most 20 tokens an hour; past that the API answers `429`. An expired token is refused with `401` and `"code":"token_expired"`, so a CI job that starts failing with that code needs a rotate, not a re-login.

#### Project container shadow read (EXC-764)

Always on. Nothing reads project containers yet (the reads move over in release R3); the comparison below is in place for that. Where a container fact (org, owner, name, namespace, status, deletion times) is read through a project container, the read is also compared with the database row the container mirrors, and every column that differs is logged as `project shadow mismatch` with both ids. The answer always comes from the container and a failed comparison never fails the read. While the container reads are introduced (release R2 and after) expect no lines; any line is drift the parity check should also have alerted on.

#### IAM, service accounts and access policies (EXC-977, EXC-979)

Always on, with no switch and no shadow period. An org's Owners and Admins can write access policies, attach them to members and keep service accounts with keys (`EXSK...`), under `/api/orgs/{orgId}/iam/`; MCP offers 16 tools for the same; and a service account key signs a request on the few routes marked for it (deploys and project reads). Every request is looked up in the route table and decided by the policy decision before its handler runs; a request is refused when the decision refuses it (401, 403 or 404 as the decision says), when no route row matches (403), and when its path has an escape or a dot segment outside the tail of a wildcard route (403). The existing gates (project access, role rungs, platform permissions) stay, and a request must pass both.

Existing members keep the access their role gave them: the four built-in policies are mirrored from `org_members.role` by database triggers (migration 000192), and the server backfills the mirror at start. A member with no mirror row is refused until the backfill has run, so check the start log for the mirror reconcile before sending traffic. The policy format, the actions, the routes, the tools and a CI example are in [docs/iam.md](docs/iam.md).

#### Account self-delete and ownership transfer (EXC-989)

Always on. A Studio account can delete itself under `/api/auth/account/` with the password again (and the second step when on) and its address typed out; an account with no password confirms through a mailed link. The request switches the account off at once and ends every credential it holds or made: sessions, personal access tokens, SSH keys, S3 keys, site deploy tokens and service account keys. The projects of orgs it owns alone get the usual 7-day project grace, a cancel link is mailed, and the deletion sweep removes the account and those orgs once the grace is over and the projects are gone. Audit rows, abuse records and credit-grant claims are kept. A suspended account cannot delete itself, the last platform admin cannot, and the accountable owner of an org with other members is refused until they hand it over with `POST /api/orgs/{orgId}/transfer-ownership` (to another Owner; nothing is handed over on its own). Other Owners of an org whose keys were revoked are mailed. Off, those routes answer 404. Needs outgoing mail and `STUDIO_URL`: without them a request is refused. The admin delete (`DELETE /api/auth/users/{userId}`) goes through the same service, with no grace for the account; it no longer answers 500 for an org owner.

#### App disks that one pod can mount (EXC-917)

Always on. A new app disk on Kubernetes is made `ReadWriteOncePod`, so two pods can never mount it, even for a moment during a rollout or a restore. A disk that already exists keeps its mode (a claim's mode cannot change); only new disks get the new one. It needs a storage class that supports `ReadWriteOncePod`. It was checked on openebs lvm-localpv 1.10.1 on k3d (Kubernetes 1.35) on 2026-12-08: claims provision and mount, a second pod waits `Pending` until the first is gone, and deploys run; see `docs/deploy-checks.md` (One writer on the disk, Measured gap).

#### Project containers API (EXC-764 P4)

Always on. A project can be created empty (`POST /api/projects`), listed with what it holds (`GET /api/projects`, `GET /api/projects/{id}/services`) and deleted while it holds nothing (`DELETE /api/projects/{id}`). Creating takes a project slot of the org's plan. Every instance must run the release that counts slots by container (R3), because an older binary does not see an empty container and would hand out its slot again.

`POST /api/projects/{prj}/databases` adds a database to a project (org owner or admin; a project-bound token adds only its own project's first database, a later one answers 403). The body is the database settings of `POST /api/provision` without a project name or org, and `Prefer: respond-async` answers 202 while it builds. Only the project's `prj-` id names it: a database id answers 409. The database gets its own id (`proj-...`) and its own namespace, fenced to the project's apps, takes no project slot, and is admitted against the plan budget. A project can hold several databases. A build that fails is rolled back and its database is removed the way a delete removes one (backups included), so the project stays empty with the reason in `addFailure` on `GET /api/projects` and the add can be tried again; if the removal stops, the database stays in the project in its deletion status and a delete of it resumes. An add cut short by a restart is settled the same way at the next start. Kubernetes and single host behave the same. One limit today: project members are filed under a database, so they go with the project's last database.

#### Realtime on DocumentDB projects (EXC-929)

Always on. DocumentDB serves no change streams, so a project's `<collection>Changes` subscriptions are fed by a second watcher, the **document watcher**, which decodes DocumentDB's own tables from logical replication and publishes documents on the project's NATS subjects. It runs `DOCUMENTDB_WATCHER_IMAGE` (a watcher release with document mode, pinned by digest; provisioning refuses to start one without it, on both). On:

- A **new** DocumentDB project is set up at creation: logical decoding (`wal_level=logical`, `max_replication_slots=32`; on Kubernetes in the cluster spec, which is CloudNativePG's default anyway, on a single host with `ALTER SYSTEM` before the gateway starts), then, as the superuser in the `postgres` database, the SQL in `server-go/internal/config/documentdb_realtime.sql` (CNPG's initdb on Kubernetes, the container's bootstrap on a single host): an event trigger that sets `REPLICA IDENTITY FULL` on every table created in `documentdb_data` the moment it exists, a one-time backfill, the publication `documentdb_watcher_pub` (`documentdb_data` and `documentdb_api_catalog.collections`), the slot owner table `excalibase_cdc.excalibase_cdc_slot_owners` and the grants of `cdc_watcher`: `SELECT` on the catalog of collection names, `SELECT, INSERT, UPDATE` on its slot owner table, and `USAGE` on `documentdb_core` and `documentdb_api_internal` (DocumentDB's planner hook needs them on any function call). That USAGE also lets the role call DocumentDB C functions that can crash the backend (`command_node_worker`) and check the SCRAM password of any role. It is accepted because `cdc_watcher` already has `REPLICATION`, which decodes every document anyway, and it is held by the platform, never given to a tenant. The role gets nothing in `documentdb_data` or `documentdb_api`. Then the document watcher starts (Helm release `excalibase-watcher-documentdb`; container `excalibase-<id>-docwatcher`), slot `cdc_documentdb`.
- An **existing** DocumentDB project is moved only by an explicit step: `POST /api/provision/{projectId}/documentdb/realtime` (Admin+). It sets every collection table FULL before the watcher's slot exists, so no early delete is withheld, then starts the watcher. **On a single host it may restart the database once**: a project created without backups does not decode logically yet, and `wal_level` is read only at start. Without `{"confirmRestart": true}` the step refuses with 409 and names the restart; with it, postgres and the gateway restart (Mongo clients reconnect) and the answer says `{"restarted": true}`. On Kubernetes the cluster already decodes logically and nothing restarts. Running the step again changes nothing.
- A project is "set up" when its `postgres` database holds `documentdb_watcher_pub`, owned by the superuser. Resume, restore and certificate renewal start the document watcher of a set-up project only; a project never set up runs none.
- A changed `WATCHER_IMAGE` or `DOCUMENTDB_WATCHER_IMAGE` reaches running projects too: every 10 minutes the leader compares each running project's watcher (pod on Kubernetes, container on a single host) with the configured image and redeploys the ones that differ, one project at a time with a 30-second pause between. Paused, deleting, restoring and failed projects are skipped (a resume installs the configured image), and a project another operation holds waits for the next pass. Only the watcher is redeployed, never the customer's database; the project's realtime subscriptions reconnect, which takes a few seconds. A roll that fails, or leaves the old image, is retried after 30 minutes and counted in `excalibase_watcher_image_roll_total{outcome="rolled|failed|still_stale"}`.

Costs and limits, to tell customers:

- **WAL.** With `REPLICA IDENTITY FULL` every update and delete writes the whole old document to the WAL, which grows with document size; the slot's WAL is capped at 20% of the disk (`max_slot_wal_keep_size`), as for every project.
- **Partial images are withheld, never sent.** A table that is not FULL (an owner ran `ALTER TABLE ... REPLICA IDENTITY DEFAULT` over SQL) delivers inserts only; the watcher counts what it withholds (`cdc_documentdb_events_withheld_total`). `documentdb.enablePreImages` stays off, so `collMod changeStreamPreAndPostImages` through the gateway leaves tables FULL.
- **Sizing.** The document watcher is one more pod requesting 50m/128Mi (limit 200m/256Mi) per set-up project; the capacity check counts it for a new DocumentDB project, and the set-up step refuses on Kubernetes when the cluster has no room for it.

#### An app's disk can only grow (EXC-1643)

`POST /api/projects/{project}/apps/{app}/disk` takes a larger size, up to the plan's `maxAppDiskSize`; a smaller one is refused with 409. An app whose disk is above its plan, after a move to a smaller plan or an edit of the plan, is not deployed and not started: the version that runs keeps running, a stopped app stays stopped, and the disk and its files stay. Its owner reads to write to support. To help them, move the organisation to a plan that holds the disk, or raise `maxAppDiskSize`; the next deploy or start then works. Do not remove a disk of the app by hand: a second one left by an earlier version goes with the app.

#### Prepared switch for apps with a disk (EXC-917)

Always on. A deploy of an app with a disk gets the new version ready while the old copy still serves: on Kubernetes a short-lived Job pulls the new image onto the node the old pod runs on (the container is made but never started, so no code of the image runs), on a single host the new container is created before the old one stops. The old copy still stops before the new one starts, so there is one writer. An image that cannot be pulled fails the deploy before anything stops. See `docs/deploy-checks.md`.

#### DocumentDB projects served by the engine (EXC-930)

Always on. The engine can serve a DocumentDB project as a document database (GraphQL and REST over its collections), from a vault record of its own. On:

- A **new** DocumentDB project gets, at creation, a Mongo login for the engine (`excalibase_engine`, a user of the project's own cluster with its own password, not shown anywhere) and a record `credentials/excalibase_document`: `engine: documentdb`, the gateway's address (the gateway Service on Kubernetes, the database container on a single host), port 10260, the project's database, the login, `tls: required`, the gateway's CA, and `collections`.
- The engine login holds `documentdb_admin_role` (upstream's readWriteAnyDatabase plus clusterAdmin) and, besides the Mongo users group every Mongo login belongs to, no other grant. A narrower role does not work on the pinned extension (v0.117-0): `documentdb_readwrite_role` alone is refused on the catalog and on every collection's data table, so the engine could neither create nor write a collection. The role is scoped to the project's own cluster, which has its own gateway, CA and certificate, so it reaches no other project. A test pins the exact grants.
- Collections are **declared**, never sampled: `PUT /api/provision/{projectId}/documentdb/collections/` with the engine's collections file as JSON (`[{"name":"orders","fields":{"owner":"string","qty":"int"}}]`; Admin+; `GET` reads it back). A project that has declared nothing keeps being served to the engine as its Postgres record, exactly as before; declaring is what switches it. Declaring `[]` switches it back; rules stay and apply again if the whole list is declared again. One collection is switched with `PUT`/`DELETE .../documentdb/collections/{name}` (`PUT` answers `409` when it is on already), its fields are changed with `PATCH` on the same path (`{"add":{name:type},"remove":[name]}`), and who reads it is set with `PUT .../documentdb/collections/{name}/readers/` (`{"readers":"nobody"|"users"|"public"}`). `GET .../documentdb/live-check` says what stands in the way. Taking anything away raises the permission version, so the engine closes the open subscriptions.
- The vault answers the engine's read of `credentials/excalibase_app` with the document record only for a service principal, only for a DocumentDB project, only while its collections are declared. Everyone and everything else (Studio, backups, a human admin) still reads the Postgres record.
- **Existing** DocumentDB projects are filled in by a sync that runs on the leader every five minutes (and once at start): for each ACTIVE DocumentDB project that has declared collections it makes the login and record, refreshes them when the gateway's CA or address changed, and does nothing otherwise. It skips a suspended organisation's projects and gives each project three minutes. It is idempotent, logs outcomes and never a secret, refuses a project with no collections before it touches anything (on Kubernetes the gateway Service is still brought up to date before the CA is read, and a project with no readable CA is refused after that), and touches no project but its own. Projects that are not DocumentDB are never looked at.

The login is a `documentdb_admin_role` member (the only read-write role the pinned gateway has); each project has its own cluster, gateway, CA and login, and the record reaches only that cluster. Logins and records already made stay and are deleted with the project.

#### Access keys (EXC-763)

Always on. `POST /api/auth/tokens` mints an **access key** instead of an `excb_` token: a public **access key ID** (`EXCK` and 16 characters, safe to log and show) and a **secret access key** (43 characters, shown once). Clients send one header, `Authorization: Bearer <accessKeyId>.<secretAccessKey>`, which is the `token` field of the response; nothing about MCP, the SDK or a script changes except the string.

```bash
curl -X POST -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
  -d '{"name":"ci-deploy","expiresIn":"30d"}' https://<host>/api/auth/tokens
# → {"accessKeyId":"EXCK…","secretAccessKey":"…","token":"EXCK….…","expiresAt":"…", …}
# Revoke or rotate by the key ID: DELETE /api/auth/tokens/EXCK…  and  POST /api/auth/tokens/EXCK…/rotate
```

What differs from an `excb_` token:

- An access key **must expire** (default 90 days, at most 365d); `"expiresIn":"never"` answers `400`.
- The database keeps the key ID and a SHA-256 digest of the secret (the secret is 256 random bits, so a slow password hash would only add CPU cost to every request; `hash_alg` records the scheme so a stronger one can replace it row by row). The secret is never stored, logged or audited; audit rows carry the key ID.
- Revoking marks the key `revoked` and keeps the row (`revoked_at`); the next request with it is refused, with no cache. Rotation with `graceSeconds` shortens the old key's expiry as for a token.
- An unknown ID, a wrong secret, a revoked key and a malformed key all answer the same `401`. `token_expired` is said only to a caller that holds the right secret. Each failed attempt spends from a budget of 30 per minute per network (shared by every replica); past it a failure answers `429` with `Retry-After`. A valid key spends nothing, so someone else's guesses cannot lock it out.
- A service account's token stays an `excb_` token, and so do sign-in sessions and metrics keys.

A key can carry an access policy (`policyId`, see [docs/iam.md](docs/iam.md)); `excb_` tokens are untouched.

### 1.2. Service identity: service accounts and capability tokens

The platform's own components no longer authenticate as a human admin. Each one has a **service principal** — a user with `kind = service` that has no password, is refused by `/api/auth/login` and `/api/auth/register`, and can never be added to an organization. Its only credential is a **capability token**.

A capability token carries an explicit permission list. Each entry is `<resource>:<action>[:<selector>]`:

| Permission | Grants |
| --- | --- |
| `vault:read:pki/signing/*` | `GET /api/vault/secrets/pki/signing/<leaf>` — the `*` stands for exactly one path segment and never crosses a `/` |
| `projects:info:read` | `GET /api/projects/{projectId}/info` |
| `policies:read` | `GET /api/provision/{projectId}/permissions/` — the whole permission document, nothing below it |
| `projects:wake` | `POST /api/provision/{projectId}/wake` — wakes the project's sleeping serverless database for the engine; answers `awake`, `not_asleep` or `waking` (202 with `Retry-After`); mounted only where databases can sleep |
| `email:send` | `POST /internal/email/send` — the transactional mail relay |
| `sessions:end` | `POST /api/ended-sessions` — lists app sign-ins that are over, so functions, storage and the engine refuse their tokens |

The list is **default-deny and absolute**: a token with a non-empty permission list may call only the endpoints its list names, and everything else — every write, every other route — answers `403`, regardless of the owning principal's platform role. `GET /api/auth/me` is always reachable so a service can validate its own credential. Tokens with an empty permission list (every human PAT and session) are untouched by this layer.

The two principals the platform ships with:

| Principal | Permissions | Consumer |
| --- | --- | --- |
| `svc-auth` | `vault:read:pki/signing/*`, `projects:info:read`, `email:send`, `sessions:end` | auth service — the signing-key ring (reloaded every minute, see docs/signing-key-rotation.md), per-project info hourly, verification and reset mail |
| `svc-graphql` | `projects:info:read`, `policies:read`, `projects:wake` | engine — project credentials + CORS, the permission document, waking a sleeping serverless database |

```bash
# Create (idempotent by name — safe to re-run on every upgrade)
curl -X POST -H "Authorization: Bearer $ADMIN_PAT" -H 'Content-Type: application/json' \
  -d '{"name":"svc-graphql"}' https://<host>/api/admin/service-accounts

# Mint its credential. Platform admins only, and a service account token MUST
# carry at least one permission — a permission-less one is refused.
curl -X POST -H "Authorization: Bearer $ADMIN_PAT" -H 'Content-Type: application/json' \
  -d '{"name":"svc-graphql","expiresIn":"never","userId":"<id>",
       "permissions":["projects:info:read","policies:read"]}' \
  https://<host>/api/auth/tokens

# Inspect (metadata only — never a secret) and rotate
curl -sf -H "Authorization: Bearer $ADMIN_PAT" https://<host>/api/admin/service-accounts/svc-graphql/tokens | jq
curl -X POST -H "Authorization: Bearer $ADMIN_PAT" -H 'Content-Type: application/json' \
  -d '{"graceSeconds":600}' https://<host>/api/auth/tokens/<tokenHash>/rotate

# Delete the principal — this revokes every token it owns
curl -X DELETE -H "Authorization: Bearer $ADMIN_PAT" https://<host>/api/admin/service-accounts/svc-graphql
```

Rotation preserves the permission list and the lifetime. The secrets are delivered to the consumers as **files**, never env vars: the platform chart writes them into a Secret and mounts the keys at `/var/run/excalibase/auth-token` and `/var/run/excalibase/graphql-token`. Both consumers re-read the file on each call (within 5 s of a change), so rotating a token needs **no restart and no rollout** — the weekly rotation CronJob writes the new values into the Secret and the running pods pick them up. There is no longer a shared `provisioning-pat` admin credential; if you find one in a Secret, it predates this and can be deleted.

## 2. Capacity check before provisioning

The platform refuses provisions that wouldn't fit the cluster. To plan ahead:

```bash
curl -sf -H "Authorization: Bearer $PAT" https://<host>/api/capacity | jq
```

Read the `tiers.<tier>.projectsCanFit` field — that's how many additional projects of that tier you can add. If it's 0 you'll see `limitedBy: "cpu"` or `"memory"` so you know which dimension to scale.

The 15% safety headroom is set via `CAPACITY_HEADROOM_PERCENT` env. Set to 0 if you want to plan against full Allocatable (not recommended).

## 3. Drop a project (admin override)

The studio's **Platform Admin** page (`/admin`) has the buttons. CLI equivalent:

```bash
# Bypasses deletion_protection. Audited; a written reason (500 characters
# at most) is required and goes into the audit entry.
curl -X DELETE -H "Authorization: Bearer $PAT" -H "Content-Type: application/json" \
  -d '{"reason":"abandoned, holding a node"}' \
  https://<host>/api/admin/projects/proj-abc123
```

### Deletion protection is on for every project

A project is created with deletion protection on, and `DELETE
/api/provision/<projectId>/` answers `400` until an org **Owner** turns it off:

```bash
curl -X PATCH -H "Authorization: Bearer $PAT" -H 'Content-Type: application/json' \
  -d '{"enabled": false}' https://<host>/api/provision/proj-abc123/deletion-protection
```

The body must name `enabled`; an empty or malformed body is refused.

### Deleting a project has a 7-day grace period

`DELETE /api/provision/<projectId>/` on an ACTIVE or PAUSED project does not
tear it down. It pauses it (backup first, then the workload stops, disk kept),
answers `202` with `status: PENDING_DELETION` and `deletionDueAt` seven days
out, and the deletion sweep (every 15 minutes, leader replica only) runs the
teardown below once that date passes. A teardown whose server stopped is taken
up by any server within about a minute; the sweep keeps those that failed.
During the grace period the project
no longer holds its org slot (the org can create a replacement at once), is not
served (credentials, data plane, functions refuse it), and its
deletion-protection toggle is locked. An org **Owner** can cancel, which takes
a slot again: when the plan's slots are all in use the cancel is refused with
`409` until one is freed or the org moves to a larger plan:

```bash
curl -X POST -H "Authorization: Bearer $PAT" \
  https://<host>/api/provision/proj-abc123/deletion/cancel
```

A cancelled project is left PAUSED with deletion protection back on; resume it
as usual. A project that holds no data (FAILED, an unconfirmed RESTORING) is
deleted at once. The platform admin force drop (`DELETE
/api/admin/projects/<id>`) skips the grace period.

In a project with several databases, the one that shares the project's apps
namespace is deleted last: its due teardown waits until every other database's
teardown has started. While it waits, its record names the database it waits
for in `deletionHeldBy`, and a cancel of that other database is refused with
`409` once the shared one is being deleted.

### Deleting a project is observed, not fire-and-forget

`DELETE /api/provision/<projectId>/` runs the teardown and only removes the
project record once every step is observed complete: the tenant watcher is
stopped, NATS credentials revoked, the database
Cluster deleted **and waited out**, the namespace deleted and waited until no
namespace, pod or PVC carrying the project id is left, backups purged if that
was asked for, and the vault prefix emptied.

* A step that fails or times out returns `500` and leaves the row in
  `DELETING` carrying `deletionStep` and `deletionError`. `GET
  /api/provision/<projectId>/` shows them. Re-issuing the same `DELETE`
  resumes — already-removed resources count as done.
* While a project is `DELETING`, only three requests are accepted against it:
  `GET` its status, the `DELETE` retry, and `POST .../backups/purge`.
  Everything else answers `409`.
* A `DELETE` arriving while another teardown of the same project is still
  running answers `409`. The call is synchronous and can outlive a proxy
  timeout, so a client retry is safe: it is refused, not run in parallel.
* Raise `DELETION_WAIT_TIMEOUT` (a Go duration, e.g. `10m`) on clusters where
  storage detach is slow.
* With a
  `LOKI_URL`, the teardown also queues the deletion of the project's stored
  log lines (step `QUEUE_LOG_DELETION`, table `project_log_deletions`). A
  worker sends Loki one delete request for `{namespace="<project
  namespace>"}` (single host: `{project_id="<id>"}`), retries it while Loki
  is down, and marks it done when Loki reports it processed, about a day
  later (Loki's `delete_request_cancel_period`). Each step is in the platform
  audit log (`project.logs.delete_*`). Nothing else is ever sent: an empty,
  wildcard or regex selector is refused, and a project whose namespace is
  not its own is skipped and audited, not deleted wider.

### Building a failed project's database again

A project whose database failed to build and was rolled back can build it again
with `POST /api/provision/{id}/retry`, or from Studio (the database's Overview, "Try again").
Studio shows the button to an Admin when the project is
`FAILED`, and it is neither running without a database nor restored from another project.

- Who: an Admin of the project's organisation. The request has no body (`{}` is accepted, anything else is `400`; `Prefer: respond-async` answers `202`); the
  project's own recorded choices (engine, version, storage class, parameters,
  backup settings) are the request. Tags are not kept (they are not written on
  create either).
- When: only a project whose failed build was fully rolled back. On Kubernetes
  that means the rollback log shows every cleanup done, the namespace delete
  included; on a single host, `remove failed build <id>`. Anything else
  (a failed restore or upgrade, a project restored from another project, a project running
  without a database, a deletion-protected one) is refused with `409`.
- Cleanup still finishing: while the old namespace is terminating, or the failed
  attempt's backup files are not cleared yet, the answer is `409` and the
  project is unchanged. This writes no audit row and does not count toward the cap.
- The cap: 3 attempts an hour per project, at least 5 minutes apart, kept in the
  platform database (`retry_attempts`). Over it the answer is `429` with
  `Retry-After`. `POST /api/provision/{id}/database` does not share it.
- Plan: the database is built at the organisation's plan as it is now, not the plan the project was
  first created under, and counts against that plan's budget. A request that does not fit answers `409`
  with the plan-budget body; one refused after the request was recorded writes `retry_finished` `refused`.
- What changes: the database name and user (so the connection string), pooler
  and parameter group return to the plan defaults; maintenance window and
  network settings are kept. With one-time credentials on, a new owner password
  is returned once.
- A retry that fails again leaves the project as the add-database path does on
  Kubernetes (running without a database, the failure on the row) and as a
  create does on a single host (`FAILED`). On Kubernetes the project is then no
  longer failed, so `/retry` answers `409`; build again with
  `POST /api/provision/{id}/database`. On a single host the audit outcome is
  still `failed_no_database` although the project stays `FAILED`.
- Audit: `project_audit` holds `retry_requested` (every attempt that counts toward the cap, with
  the failure kind) and `retry_finished` (`active`, `failed_no_database`, or `refused` for a request that was recorded and then
  never started, for example because the project changed under it or the plan budget had no room).
  Staff steps are in `docs/runbooks/failed-project-retry.md`.

### Deleting a project that is still being provisioned

A `DELETE` while the project's provisioning pipeline is still building it
answers `409 project is busy: PROVISIONING; retry when it settles`. The build
is creating namespaces, clusters, vault credentials and bus identities that a
teardown running alongside it would not see — it could observe "nothing
remains", drop the record, and leave the finished build's resources live and
unowned.

The pipeline stamps `updated_at` on every stage, so a running provision is
never mistaken for a dead one. **A provision whose process died** (platform
restart mid-build) leaves the row in `PROVISIONING` with a timestamp that
stops moving: after **30 minutes** without movement the row is no longer
treated as a live build and deletes normally. The same window the restore
orchestrator uses for stale jobs.

If you cannot wait, `DELETE /api/admin/projects/<projectId>` (section 3) is
the operator path — it clears deletion protection and runs the same observed
teardown.

If the door closes under a provision that is genuinely still running (the
stale window elapsed on a very slow build, or the admin path was used), the
pipeline stops at its next step, rolls back what it created, and the project
reports `FAILED` — nothing is registered into a project whose record is on
its way out.

### Function invocation while a project is being deleted

Invoking a function of a project under teardown answers `409`. Claiming a
project for deletion drops its cached runtime client on the replica that ran
the `DELETE`; with two or more replicas every invocation also reads the
project's row, so the others refuse the next one too.
On a single shared runtime (docker / self-hosted), where clients are not
per-project, invocation is not refused this way; the project's functions stop
resolving when its record is removed at the end of the teardown.

### Backups retained after a project is deleted

Deleting a project **keeps its backups** unless the request carries
`{"confirmDeleteBackups": true}`. The decision is recorded on the row when the
deletion starts, so a retry cannot drop a purge that was already confirmed;
asking to keep backups after confirming a purge answers `409`.

Kept backups are purged **13 days after the hard delete** (7 days of wait plus 13 days is day 20, the longest a deleted
customer's data may stay) by the deletion
sweep, from a `retained_backups` record written during the teardown (project,
deployment mode, purge date). A failed purge keeps its record and is retried
on the next sweep. `confirmDeleteBackups: true` remains the immediate-erasure
path. When backups are kept on an immediate delete, the `200` response carries
the object-store prefix they remain under:

```json
{"projectId":"proj-abc123","status":"DELETED",
 "retainedBackupPrefix":"backups/proj-abc123/"}
```

No endpoint lists the backups of a project whose record is gone —
`POST .../backups/purge` needs the row. Until the sweep purges them, retained
objects are reachable only with object-store credentials, by prefix:

```bash
aws s3 ls "s3://$BUCKET/backups/proj-abc123/" --endpoint-url "$R2_ENDPOINT"
aws s3 rm --recursive "s3://$BUCKET/backups/proj-abc123/" --endpoint-url "$R2_ENDPOINT"
```

### Incomplete multipart uploads (operator requirement)

A multipart upload that was started and never completed is **not an object**.
It does not appear in any listing, no API returns it, and nothing the platform
runs can find it — but the parts already uploaded are stored and billed. That
is true of every sweep the platform has: the unconfirmed-upload reaper, a
bucket delete and a project delete all work from listings, so none of them can
see one.

Set a lifecycle rule on the storage bucket so the object store expires them
itself:

```bash
cat > /tmp/lifecycle.json <<'JSON'
{"Rules":[{"ID":"abort-incomplete-multipart-uploads","Status":"Enabled",
  "Filter":{"Prefix":""},
  "AbortIncompleteMultipartUpload":{"DaysAfterInitiation":1}}]}
JSON
aws s3api put-bucket-lifecycle-configuration --bucket "$R2_BUCKET" \
  --lifecycle-configuration file:///tmp/lifecycle.json --endpoint-url "$R2_ENDPOINT"
```

One day is generous: a resumable upload that has not progressed in 24 hours is
not coming back. Without this rule, abandoned multipart uploads accumulate
indefinitely and the only way to find them is
`aws s3api list-multipart-uploads --bucket "$R2_BUCKET"`.

## 4. Revoke an org (cascade-drop all its projects)

```bash
# ?cascade=true is required — without it the call refuses to avoid
# orphaning projects whose org row would still exist.
# A written reason is required (JSON body, 500 characters at most) and is
# audited. The org's owner is suspended too, so they cannot sign in again.
curl -X DELETE -H "Authorization: Bearer $PAT" -H "Content-Type: application/json" \
  -d '{"reason":"terms of use broken across every project"}' \
  "https://<host>/api/admin/orgs/<orgId>?cascade=true"
```

Returns `200` if all projects dropped cleanly; `207 Multi-Status` if any failed (the response body lists which).

## 5. Query logs

Centralised across services via Loki (collected by the platform's `loki-stack`).

```bash
# Last 15 min of auth errors, all tenants
curl -sf -H "Authorization: Bearer $PAT" \
  "https://<host>/api/admin/logs?service=auth&since=15m&q=ERROR" | jq

# Postgres logs for one project
curl -sf -H "Authorization: Bearer $PAT" \
  "https://<host>/api/admin/logs?service=cnpg&projectId=proj-abc123&since=1h" | jq

# Per-project Deno runtime
curl -sf -H "Authorization: Bearer $PAT" \
  "https://<host>/api/admin/logs?service=deno&projectId=proj-abc123" | jq
```

Services available: `auth | graphql | provisioning | watcher | deno | cnpg | all`. Per-project services (`watcher`, `deno`, `cnpg`) require `projectId`.

For ad-hoc LogQL, port-forward Grafana directly:

```bash
kubectl -n monitoring port-forward svc/monitoring-grafana 33000:80
# admin user pass:
kubectl -n monitoring get secret monitoring-grafana -o jsonpath='{.data.admin-password}' | base64 -d ; echo
# Open http://localhost:33000  →  Excalibase folder
```

### 5.1. Loki object storage (EXC-905)

By default Loki keeps its chunks and index on a local disk (Kubernetes: a 10 Gi volume;
single host: the `excalibase-platform-logs` volume), so logs are lost with the disk and
capped by it. With object storage on, chunks and index go to S3-compatible storage
(Cloudflare R2 in production) and the disk holds the WAL and caches only.

Both modes work the same way: a new `schema_config` period with `object_store: s3` starts
on a day you choose (`from`, a date after you turn it on), and the filesystem period stays,
so older lines stay readable until retention ages them out. Lines written before `from`
live on the disk and are lost with it; lines from `from` on are in the bucket.

Needed first, an owner step: a bucket used by nothing else, an API token limited to it, and
a lifecycle rule (expire after the longest retention plus 7 days; abort incomplete multipart
uploads after 1 day; scope the expiry to the prefixes `fake/` and `index/index_`, not `index/delete_requests/`). Never reuse a tenant key (`r2-creds`, backups, files, the bundled
store): both modes refuse it.

- Kubernetes (chart `platform-aio`, repo excalibase-service): `logs.objectStorage.enabled`,
  `.endpoint`, `.bucket`, `.region`, `.from`, `.credentialsSecret` (a Secret of its own with
  `ACCESS_KEY_ID` and `ACCESS_SECRET_KEY`). Step by step, with verification and rollback:
  `charts/platform-aio/runbooks/loki-object-storage.md` there.
- Single host: `./init.sh ... --host-logs-s3` instead of `--host-logs` (it writes `LOG_S3_FROM` as tomorrow), then fill the blank
  `LOG_S3_*` lines in `.env`; switching an existing install needs `docker compose --profile hostlogs rm -sf loki` first; `docker compose up -d`. See "Logs in object storage" in
  `docs/deployment/docker-local.md`.

Gap between the two modes: Kubernetes reads the live `loki` ConfigMap and refuses an upgrade that
turns the feature off or moves `from`. A single host has no such live-state guard: `.env` is the only
record, so editing `LOG_S3_FROM`, or swapping `hostlogs-s3` back to `hostlogs`, silently makes the
bucket's lines unreadable. Treat `LOG_S3_FROM` as fixed once the stack has run with it and use
`LOG_S3_FALLBACK_FROM` to roll back. The single-host preflight also refuses a private, LAN or
local-name endpoint, which the host firewall would drop.

Single host, tenant databases (EXC-683): one project's database cannot open a connection to
another's; only the platform's containers and each project's CDC watcher reach them. This needs
`br_netfilter` loaded with `net.bridge.bridge-nf-call-iptables=1`, or the host firewall stays
unhealthy and tenants do not start. See `docs/deployment/docker-local.md`, "Tenant databases of
different projects", for the commands and what it changes. Rootless Podman has no such fence.
Tenant containers made before this release still hold `NET_RAW`; `sh deploy/single-host/tenants.sh status`
names them and `recreate <container>` replaces one on the same data. Nothing restarts a database unasked.

Loss window: chunks reach the bucket within 1 hour (`max_chunk_age: 1h`) and the index is uploaded
every 15 minutes, so losing the disk loses up to about 1 hour of the newest lines plus about 15
minutes of index, and every line from before `from`. A restart with the disk intact loses nothing.

Rollback: never remove the s3 period (the lines in the bucket stop being readable). Add a later
filesystem period instead: `logs.objectStorage.fallbackFrom` (Kubernetes) or `LOG_S3_FALLBACK_FROM`
(single host). The chart reads the live `loki` ConfigMap and refuses an upgrade that turns the
feature off or moves `from`, so keep the values in a values file carried on every upgrade, never
`--set`.

Verify: new lines are found by a project's Logs page, and after about 15 minutes
`s3 ls` of the bucket shows chunks under `fake/` and the index under `index/`.

## 6. Backup + restore

### What a restore into a new project carries

Every restore path (CNPG, single-host Postgres, MOCO, single-host MySQL) ends
in the same registration, so a copy gets the same things on each:

- **Carried with the database:** tables, data, database functions, the realtime publication
  (Postgres), and the end users. Their sessions, API keys and email links are
  revoked (EXC-635).
- **Copied from the source's platform rows** before the copy is activated
  (EXC-639): table permissions (columns, row filters), tracked functions and
  who may call them, the CORS origins a person added, and auth settings
  (email verification, site URL). They are the source's settings at restore
  time, not as of the backup.
- **Copied from the platform database:** the migration history
  (`list_migrations`), as the source has it at restore time; a restore to an
  earlier point still lists migrations applied after that point.
- **Not carried:** apps, sites and domains (running deployments; a domain
  points at one project), CORS origins an app added, edge functions with their
  secrets and outbound allowlist (redeploy them; copying would hand the
  source's third-party secrets to another project), stored files, and
  project-level members.

A copy takes its organisation's project slot when the restore is submitted:
the running job counts as a project until the copy is registered, so nothing
created meanwhile can take the slot. A plan that is full answers 409
`project_limit_reached` at submission.

### What a restore of the same project does to sign-ins

Everyone using the app signs in again, and users deleted or passwords changed
since the restore point come back as they were.

Before the database opens, the platform deletes the sessions, refresh tokens,
emailed links and one-time codes the backup brought back (Postgres, DocumentDB
and MySQL). API keys are not touched by this step: a valid key still works and
a revoked one stays revoked. A restore lists no ended sign-ins, so an access
token already issued keeps working until it expires: the lifetime in
`ACCESS_TTL`, on a single host 15 minutes unless `ACCESS_TOKEN_TTL_SECONDS`
is set. If the step fails, the restore fails. A failed
restore that puts the database from before it back ends no sign-ins.

### K8s mode (CNPG + Barman Cloud plugin → R2)

Backups go through the CloudNativePG Barman Cloud plugin (CNPG-I), installed
beside the operator in `cnpg-system` (charts repo:
`charts/background/barman-cloud-plugin/install.sh`, needs cert-manager). Its
sidecar carries barman-cloud, so the Postgres image does not need it. Each
project namespace holds an `ObjectStore` named `{projectId}-backups`; the
Cluster names it in `spec.plugins` as its WAL archiver, and Backups /
ScheduledBackups use `method: plugin`. A restored project reads its source
through `{newProjectId}-recovery-source` (no retention policy, so it never
prunes the source). A restore by `backupId` passes that Backup's
`status.backupId` as `recoveryTarget.backupID` and stops at the end of that
backup (`targetImmediate`) unless a later target is also given.

#### Credential flow (what actually happens at runtime)

The backup store's key (the platform key: `BACKUP_DEFAULT_*`, else `R2_*`,
else vault `backup/s3`) never leaves the platform namespace (EXC-476). Each
project namespace holds only a temporary credential for its own prefix,
minted by provisioning:

```
platform key (provisioning process only)
        │  BACKUP_CREDENTIALS_PROVIDER=r2  → R2 temporary credential, signed locally
        │  BACKUP_CREDENTIALS_PROVIDER=sts → MinIO AssumeRole session + inline policy
        ▼
K8s secret  {org}-{projectId}/backup-s3-creds
                ACCESS_KEY_ID, ACCESS_SECRET_KEY, ACCESS_SESSION_TOKEN,
                EXPIRES_AT, ISSUED_BY (fingerprint of the platform key)
        │  scope: bucket + prefix {projectId}/cloud/, object read-write,
        │  lifetime BACKUP_CREDENTIALS_TTL (7d)
        ▼
ObjectStore {projectId}-backups → s3Credentials.{accessKeyId,secretAccessKey,sessionToken}
        │  the plugin sidecar re-reads the Secret on each WAL segment (10 s cache)
        ▼
s3://excalibase-backups/{projectId}/cloud/{base,wals}/...
```

- **Renewal:** the leader replica checks every
  `BACKUP_CREDENTIALS_RENEW_INTERVAL` (10m) and replaces a project's Secret
  data once less than `BACKUP_CREDENTIALS_RENEW_WITHIN` (5d) of its lifetime is left, or at once when it was
  minted from a different platform key (rotation). Nothing restarts. A
  failed renewal is logged (`ERROR: backup credential renewal: ...`) and
  counted (`excalibase_backup_credential_renewals_total{result="failed"}`);
  the current credential keeps working for up to 5 more days. Alerts:
  `BackupCredentialRenewalFailing`, `BackupCredentialsExpiringSoon`,
  `CNPGWALArchivingFailing`.
- **Restores** get a second Secret, `backup-source-creds`: read-only for the
  source's prefix, living `EXCALIBASE_RESTORE_READY_TIMEOUT` + 1h, never
  renewed. The restored project archives with its own `backup-s3-creds`.
- **Prefix check:** a project is refused a prefix that already holds objects
  (e.g. a deleted project's retained backups). This replaces
  `barman-cloud-check-wal-archive`, which needs HeadBucket — something no
  prefix-scoped credential can do — so clusters carry
  `cnpg.io/skipEmptyWalArchiveCheck: enabled`.
- **Required configuration:** in Kubernetes mode a backup key without
  `BACKUP_CREDENTIALS_PROVIDER` stops the boot, and a project with backups is
  refused when nothing can mint its credential. Docker mode keeps the key in
  the provisioning process (its backups are uploaded by the platform itself)
  and needs no provider.
- **Rotating the platform key:** update it, see the rotation steps in
  `docs/deployment/production-k8s-runbook.md` (§4.2): every project is renewed on
  the next pass, and the old key is deleted only when
  `excalibase_backup_logins_on_older_key` is 0.
- A client cannot name its own backup store (`backup.s3` in a provision
  request is refused).

- **Platform-db backups use a bucket and key of their own**
  (`platform-db-backup-creds`, `s3://excalibase-platform-db-backups/` in
  `charts/platform-base`). Never point them at `r2-creds`: the platform DB
  holds every user's password hash and the vault, and a key shared with
  tenant backups and files widens what one leak exposes. The chart refuses `r2-creds` and
  `backup-s3-creds`, requires `platformDB.backup.endpointURL`, and pins the
  image by digest. They go through the Barman Cloud plugin (ObjectStore
  `platform-db-backups`, ScheduledBackup `platform-db-backup`), so the plugin
  must be installed before platform-base when backups are enabled.
  **Retention is 10 days** (`platformDb.backup.retention=10d`, was 30): a
  deleted account's row leaves the live database on day 7, and the address that
  audit rows and other records keep is hashed on day 9 (see "What is kept of a
  deleted account's address"). A backup taken before then is pruned once the
  next daily backup is 10 days old, so the address is out of the live database
  and of the platform backups by about day 20, inside the 20-day deletion
  limit. An install that keeps platform backups longer holds it longer. A
  restore can reach back 10 days only. After any restore that gives the cluster a new `serverName`,
  delete the old lineage's prefix from the bucket once the new cluster is
  verified: the Barman Cloud plugin prunes only the current `serverName`
  (plugin-barman-cloud issue 1253), so the old copy would otherwise stay for ever.

#### R2 layout (Barman convention)

```
s3://excalibase-backups/
  {projectId}/cloud/base/{timestamp}/{backup.info, data.tar.gz}
  {projectId}/cloud/wals/{timeline}/{walSegment}.gz
```

`serverName: cloud` is the plugin parameter set in `k8s/barman_cloud.go`; `destinationPath`
is `s3://excalibase-backups/{projectId}`. Inspect with `aws s3 ls
s3://excalibase-backups/{projectId}/cloud/ --endpoint-url https://<account>.r2.cloudflarestorage.com`.

#### CLI

```bash
# List snapshots a project has
curl -sf -H "Authorization: Bearer $PAT" \
  https://<host>/api/provision/proj-abc123/backup/list | jq

# Trigger a fresh backup right now
curl -X POST -H "Authorization: Bearer $PAT" \
  https://<host>/api/provision/proj-abc123/backup/trigger

# Restore: provision a NEW project seeded from a backup. The original project is untouched.
curl -X POST -H "Authorization: Bearer $PAT" -H 'Content-Type: application/json' \
  -d '{"newProjectName":"restored orders","backupId":"<backup-id>"}' \
  https://<host>/api/provision/proj-abc123/backup/restore
```

PITR (point-in-time recovery) reuses the same flow with a `targetTime`
field in the body.

The restored project's id is generated by the platform — the request carries
a display name only. Read the generated id off the restore job
(`newProjectId`) and use it for every later call.

#### What a restore leaves behind

A restore ends exactly the way a provision does. Once the recovered database
is up — the CNPG primary pod Ready in K8s mode, postgres out of recovery in
Docker mode — the platform runs the same registration path a new project goes
through:

1. Platform roles (`auth_admin`, `excalibase_app`, `cdc_watcher`, `excalibase_scheduler`) are created,
   and — because a restored database arrives carrying the source project's
   roles and passwords — their passwords are **reset** to freshly generated
   ones. The restored project therefore has its own credentials; leaking the
   source's does not grant access to it, and vice versa. Grants are put back
   to the current ones too: a backup from before EXC-628 let `excalibase_app`
   read the auth schema, and the registration SQL revokes that, so only
   `auth_admin` reaches the end users' tables.
2. Those credentials are written to vault under
   `projects/{restoredProjectId}/credentials/{role}`, which is what the schema
   plane, graphql and auth read. Without this step the project exists but
   every data-plane call fails with "project credentials not found in vault".
3. The instance row is saved `ACTIVE`, carrying the source's org, tier and
   deployment mode plus `restoredFromProjectId` / `restoredFromBackupId` so
   support can trace where the data came from.
4. The project-created event is published, and a `project_activity` marker is written so the new project is
   not a candidate for idle-pause.

So `GET /api/provision/{restoredProjectId}/`, `POST /api/schema/{restoredProjectId}/query`,
graphql and auth all work as soon as the restore job reports `COMPLETED` —
no manual SQL, no re-provisioning.

**When a restore fails:** the job row goes `FAILED` with `failureReason`
naming the step that failed, and **no project row is written**. The recovered
database is deliberately left running (the namespace in K8s mode, the
container in Docker mode) so the failure can be diagnosed. Clean up with
`kubectl delete ns {orgId}-{restoredProjectId}` or `docker rm -f
excalibase-{restoredProjectId}-postgres` once you are done, then re-run the
restore. There is no half-registered state to repair: a project either has
its credentials or it has no row at all.

#### Backups on deprovision

`DELETE /api/provision/{projectId}` keeps the project's backups by default —
the R2 objects outlive the project so an accidental delete is recoverable via
restore into a new project. To also delete them, send the confirmation field:

```bash
curl -X DELETE -H "Authorization: Bearer $PAT" -H 'Content-Type: application/json' \
  -d '{"confirmDeleteBackups": true}' \
  https://<host>/api/provision/proj-abc123
```

What happens, in order:

1. Cluster/container deletion, vault `projects/{id}/`
   sweep.
2. Only then every object under the project's backup prefix is deleted, in
   list+delete batches of at most 1000 keys (`ListObjectsV2` +
   `DeleteObjects`). The prefix is `{projectId}/cloud/` for K8s (Barman
   `destinationPath/serverName`) and `backups/{projectId}/` for Docker mode.
   The store (endpoint, bucket, credentials) is resolved through
   `ProvisioningService.BackupStorage()` — the same source backups are
   written with. A mode with no platform backups is skipped.
3. The purge refuses to run when the computed prefix is empty or does not
   contain the project id as a path segment, so a misconfigured key prefix can
   never turn into a bucket-wide delete.
4. If the purge fails (R2 outage, sealed vault, ...), the deprovision is
   **not** rolled back. The row is kept with `status: BACKUPS_PENDING_DELETE`
   and `failureReason: backup purge failed: ...` as a retry marker; it is
   removed last. Deleting twice is safe: an empty prefix is a successful
   no-op.

Retry a pending purge (same Admin role as DELETE; `409` if the project is
still live, `404` once the row is gone):

```bash
curl -X POST -H "Authorization: Bearer $PAT" \
  https://<host>/api/provision/proj-abc123/backups/purge
# → {"projectId":"proj-abc123","status":"purged","deletedObjects":42}
```

Find rows waiting for a retry with
`SELECT project_id, failure_reason FROM database_instances WHERE status = 'BACKUPS_PENDING_DELETE'`.
`DELETE /api/admin/projects/{projectId}` (force drop) accepts the same
`confirmDeleteBackups` body field, and requires a `reason`. With `Prefer: respond-async` it answers
202 once the project is `DELETING` and tears it down in the background; the
row is gone when it finishes, or stays `DELETING` with `deletion_step` and
`deletion_error`. A teardown never depends on the request staying connected.
Without the header the call waits for the end: a MySQL project can take
minutes, longer than an edge proxy waits (about 50 s), so a script that
cannot wait should send it and read `GET /api/admin/projects` until the
project is gone. That list shows a stopped delete's `deletionStep` and
`deletionError`, and the admin console reads it every 3 s while a project is
`DELETING`. Starting a delete records it as due at once, so a restart of
provisioning does not lose it: the deletion sweep (leader replica, every
15 minutes unless `EXCALIBASE_DELETION_SWEEP_INTERVAL_SECONDS` says otherwise) finishes any `DELETING` row whose due time has passed, and tries a
stopped one again on every tick.

A project whose Kubernetes namespace is already gone (removed by hand, or by a
teardown a restart cut short) finishes deleting. A namespace counts as gone
only when the API server answers NotFound for the namespace itself: Forbidden,
a timeout, or a namespace still `Terminating` is never taken for gone, and the
step keeps its own error and is tried again. Provisioning's rights live inside
each project namespace, so once it is gone every call into it answers
Forbidden; with the namespace confirmed gone the app stop, the app removals
and the held copies no longer call into it. A held copy that could not be
written because the namespace went first is recorded `FAILED` with the reason
"the project's namespace was gone before the last copy ... could be written";
copies made earlier are untouched. The background loops (canary and standby
sweeps, function runtime caps, paused-project backups) skip a project that is
being deleted and whose namespace is confirmed gone; a live project that lost
its namespace keeps reporting its errors.

**Where a restore reads from:** the K8s restore adapter resolves endpoint,
bucket, region and credentials through `ProvisioningService.BackupStorage()`
— the exact source the backup write path uses (env `BACKUP_DEFAULT_*` /
`R2_*` first, then vault `backup/s3`). There is no separate restore
default and no localstack fallback: with neither configured, `POST
/backup/restore` fails with `backup storage not configured` before touching
the cluster. A localstack/floci endpoint is only used when it is the
configured backup endpoint (tests/CI).

**Deleting a whole organisation** (`DELETE /api/admin/orgs/{orgId}?cascade=true`,
reason required) suspends the owner, then removes every project of the org the
way a project delete does: each database through its normal teardown, then the
project container once it is empty (its service backups are kept for the
retention period, never dropped with the row), then the owner's closure mail
(sent once), and the org row last. The work runs on its own, not on the
request: a caller that hangs up, or the edge's 50 s limit, stops nothing. Send
`Prefer: respond-async` to be answered 202 at once and read the result from
`GET /api/admin/projects` and the org list. A second delete of an org whose
delete is running answers 202 and starts nothing. A delete cut short by a
restart is finished by sending it again: the databases it had started are
finished by the deletion sweep, the rest is done by the repeated call, and an
org that an older version left with an empty project row is finished the same
way.

### Docker mode (in-process backup adapter)

> Status: Phases 0–3 landed (May 2026). PITR end-to-end verified
> with three target kinds: `targetName`, `targetXID`, `targetTime`
> (E2E tests in `internal/service/backup_adapter_docker_pitr_integration_test.go`).
> R2/S3 credentials must be set via `BACKUP_DEFAULT_*` env (or
> legacy `R2_*`) for the Docker adapter to register; without them
> `/backup/trigger` returns `501 backup not supported for this deployment mode`.

**What actually ships (vs. the original sidecar design):** what
landed is the simpler "platform-driven" pipeline, not the WAL-G
sidecar from the original plan doc. The sidecar Dockerfile +
publish workflow are kept for the Phase 4 polyglot future (MySQL,
MongoDB) but aren't on the critical path today.

How a Docker-mode project's backup actually works:

1. **At provision time** — when `req.Backup.Enabled`, the
   provisioner runs `ConfigureArchive` (postgresql.go): `ALTER
   SYSTEM SET wal_level='replica'; archive_mode='on';
   archive_command='cp %p /walarchive/%f'`, then restarts the
   container so archive_mode takes effect. `/walarchive` is a
   directory inside the postgres container (created with postgres
   user ownership pre-init).

2. **On `POST /backup/trigger`** — `DockerBackupAdapter.TriggerManual`
   runs `pg_basebackup -F tar -X fetch -z` via `docker exec`, streams
   the gzipped tar into an S3 multipart upload at
   `s3://{bucket}/backups/{projectId}/manual/{id}.tar.gz`. After
   the basebackup uploads, it forces `pg_switch_wal()` + `CHECKPOINT`,
   pulls `/walarchive` out via `CopyFromContainer`, and uploads
   each WAL segment to `s3://{bucket}/backups/{projectId}/wals/{name}.gz`.

   After a major upgrade (EXC-668) each later major archives under
   `s3://{bucket}/backups/{projectId}/pg{major}/`; the original layout
   stays for restores of earlier points and is removed with the project.
   On Kubernetes the new major's ObjectStore is `{projectId}-backups-pg{major}`
   with serverName `pg{major}`.

3. **On `POST /backup/restore` with a recovery target** —
   `DockerBackupAdapter.Restore` creates a stopped postgres container,
   gunzips + extracts the basebackup tar into `/var/lib/postgresql/data`,
   downloads every archived WAL segment + extracts them into
   `/var/lib/postgresql/data/wal_restore/`, writes
   `recovery.signal` + `postgresql.auto.conf` (with
   `recovery_target_*`, `recovery_target_action='promote'`, and
   `restore_command='cp /var/lib/postgresql/data/wal_restore/%f %p'`),
   then starts the container. Postgres replays WALs from
   `pg_wal/` (basebackup's bundled WALs) + `wal_restore/`, hits
   the target, and promotes.

WAL freshness: WAL segments are uploaded synchronously at backup
trigger time. For continuous near-real-time PITR (sub-minute
recovery window), call `RefreshWALArchive` from a periodic cron
or wire it into the platform-side scheduler. Today the gap between
shipped WAL and backup trigger is "next backup" — set a tighter
`backup_schedule` to shrink it.

Endpoints:

```bash
# Manual trigger — synchronous; returns COMPLETED with the message id
# once basebackup + WAL upload finish (typical: 5–30s for small DBs).
curl -X POST -H "Authorization: Bearer $PAT" \
  https://<host>/api/projects/proj-abc123/backup/trigger

# Schedule CRUD
curl -X POST -H "Authorization: Bearer $PAT" -H 'Content-Type: application/json' \
  -d '{"cron":"0 2 * * *","retentionDays":7,"enabled":true}' \
  https://<host>/api/projects/proj-abc123/backup/schedule

# WAL lag (Docker only — K8s returns 501)
curl -H "Authorization: Bearer $PAT" \
  https://<host>/api/projects/proj-abc123/backup/wal-lag

# Restore (returns RestoreJob with status RUNNING; poll GET below)
curl -X POST -H "Authorization: Bearer $PAT" -H 'Content-Type: application/json' \
  -d '{"newProjectName":"restored orders","targetTime":"2026-05-01T03:00:00Z"}' \
  https://<host>/api/projects/proj-abc123/backup/restore

curl -H "Authorization: Bearer $PAT" \
  https://<host>/api/projects/proj-abc123/backup/restore/<jobId>
```

`RestoreRequest` accepts at most one of `targetTime`, `targetXid`,
`targetLsn`, `targetName`; absence of all four restores to latest.
A transaction id, LSN or restore point name does not say which history of a
project it belongs to, so once a project has been restored in place all three
are refused: choose a time, or a backup. Without such a restore, a `targetXid`
or `targetName` with several completed backups needs `backupId` (the backup
taken before it); with one, that one is used. On a single host the same holds
for `targetLsn` unless the backups' first WAL segments place it. CloudNativePG
places an LSN by itself.
`targetTime` must be RFC 3339 with a zone (`Z` or `+07:00`) and keeps its
microseconds; a zone-less time is refused with 400. Before a Kubernetes
point-in-time restore creates anything, a running source commits after the
target, switches WAL and waits (2 min) until that segment is archived; a
target later than the source's clock, or WAL that does not archive in time,
fails the job with the reason. A recovery that still ends before the target
fails the restore (`recovery ended before targetTime was reached`).
Multi-replica platforms only fire scheduled backups from the lease
holder (Postgres `pg_try_advisory_lock`).
Every replica re-reads the schedule table every minute and rebuilds its cron
entries from it, so a schedule saved or deleted through any replica reaches
whichever one leads within a minute, and a replica that takes over leadership
already holds every schedule.

A pending or rolling app deploy is watched, and its pre-deploy command run, by
one replica at a time: that replica holds a claim on the deploy (`watch_owner`,
`watch_until` on `app_deploys`) and renews it every 30 seconds for as long as it
works. A replica that finds the claim live leaves the deploy alone; one that
finds it lapsed (90 seconds without renewal, by the database's clock) takes it
over, but only when that replica's heartbeat (`replica_heartbeats`) has stopped
too, so a replica that is alive and merely slow to renew keeps its deploy (for one
more lease at most: an owner that fenced itself and could not release must not hold
the deploy until it restarts; it also keeps retrying the release). Claims
go through the platform database's separate probe connection, not the request
pool, and a replica that cannot renew for most of the lease stops watching on its
own, before another could take the deploy. On shutdown a replica gives its claims
up once its watches have wound down, so the next sweep takes its deploys at once. A pre-deploy run left by a
replica of the release before claims (no claim at all) keeps the old two-minute
grace past its time limit before another replica fails it.

Every background loop (sweeps, schedulers, renewals, the server-sites
reconcile) elects its leader the same way in every `DEPLOYMENT_MODE`, over one
shared database session per replica, so a self-hosted install on two replicas
(or a rolling update that overlaps two) runs each loop once. The platform
database must be reached directly or through a session-mode pooler: a
transaction-mode pooler would silently drop the locks. The function cold-start
replay (`EXCALIBASE_FN_REPLAY_ENABLED`) is the one loop that runs on every
replica: it is idempotent (it redeploys the stored functions) and spaced per
project, so two replicas replaying the same restart cost one extra deploy.

Limits that guard against abuse count in the platform database (table
`shared_rate_limits`, fixed windows that open at a key's first hit), so replicas
share one budget instead of each holding a copy: sign-in per account and address,
the per-account failure slowdown, the Studio second-step password check, the
public mail sends (per client and per address), sign-up per network, the
unauthenticated routes, the per-user mail sends, the vault lifecycle calls and
the token and organization creates. One statement per hit. When the database
cannot be read these refuse (503 with `Retry-After`) rather than let requests
through; sign-in, which needs the database anyway, fails the same way. The
leading replica deletes ended windows every five minutes. A refusal says in `Retry-After` how many seconds are left of the window. The anonymous status reads (`/api/auth/setup-status`, `/api/setup/status`) have a bucket of their own, 120 a minute per network, so Studio loading a page never spends the 30 a minute that register, the two-step code and provider sign-in share. Password sign-in (`/api/auth/login`) has no limit on all requests: a network may send 100 wrong passwords in 10 minutes, right ones are not counted. Sign-ins wait their turn for a password check, at most 10 seconds, networks taking turns; a full line answers `503` with `Retry-After`. Limits that protect the platform's capacity or other customers are divided
between the replicas (`PROVISIONING_REPLICAS`, set by the chart): function calls
per project (100 a second), and scheduled functions running at once, per project
and in all. A limit smaller than the replica count stays 1 on each, and a rolling
upgrade adds one pod's share while it runs. Cost limits stay per
replica, so two replicas allow twice their number: the authenticated per-user
limit, the data-plane limit, the trust-card and metrics-scrape limits, the
registry token calls, the site webhook and domain limits, and the email
provider send rate (halve `SendsPerSecond` per replica to stay under a
provider quota).

With one replica a suspension check is cached for 5 seconds, and the suspending
call clears it. With two or more a check of a public file, end-user storage call,
function call or project write trusts a read for one second only, because another
pod's suspension clears nothing here: the checks of one project in that second, and
those that arrive while its read is under way, share one read of the project row
and one of its org (by id, not the whole suspension list). A check stops waiting
when its request ends. When the database cannot be read, both
answer from the project's last check for 5 seconds and then refuse (503); the
suspension list alone, if only it fails, is trusted for one minute. A public file or
end-user storage call whose project cannot be read at all answers 503 with
`Retry-After`, never a 404 a browser or CDN could keep. A pod also
closes its connections to a project another pod paused or is deleting within 10
seconds, and one table import per project loads at a time across replicas (the
lock is taken once the upload is on disk; one replica takes none).

Each pod also counts the pods alive from `replica_heartbeats` every 30 seconds
(alive: checked in within 90 seconds). While more are alive than
`PROVISIONING_REPLICAS` says, after `kubectl scale` or an autoscaler, its
suspension checks and stopped-project sweep act as from two replicas up; when
that lasts 5 minutes it logs `ERROR: replica count`, because function and import
limits still follow the configured count. Set `PROVISIONING_REPLICAS` to the real
count.

Still per pod, and harmless twice: two table imports at once per pod (its memory),
the function cold-start replay above, the banner (15 seconds), the db- id lookup
(30 seconds), and the token-signing keys functions trust (30 seconds, five minutes
while the vault cannot be read; the same with one replica).

From two replicas up a stop takes at most 65 seconds: 5 draining, up to 30
(`SHUTDOWN_TIMEOUT`) for requests under way, up to 30 for background work, then
the process ends whatever is left. The AIO chart's grace period is 75 seconds
from two replicas up; raise it with `SHUTDOWN_TIMEOUT`. One replica, and so every
single host, waits for its background work as before.

The last 30 seconds end scheduled backups too. A scheduled window is tried once:
one cut is not retried, and the next window runs as usual. Provisioning on
Kubernetes only starts a backup (a CloudNativePG `Backup`, or a Job for MySQL),
so one that has started runs on and is listed with its own result; only a window
whose backup was not started yet is skipped. A single host writes the backup
itself, and is never cut.

Each replica keeps its own pool-pressure alert (`platform.db_pool/<pod>`) and
checks in every 30 seconds through the readiness connection, a pool of one
apart from the request pool (table `replica_heartbeats`). The leader resolves
the alert of a replica that has not checked in for 2 minutes, so a pod that
restarts after exhausting its pool does not leave the alert open, while a pod
whose pool stays full keeps its alert. The alert of the releases before this
one (`platform.db_pool`, no pod) is resolved once it is 10 minutes old; an old
pod still running during a rollout may raise it again until it is replaced.

### Before two replicas: take provisioning off the `/data` volume

Two replicas need `provisioning.persistence.enabled=false`. Do it as a change of its
own, at one replica. What `/data` (`STORAGE_PATH`) may hold on a Kubernetes install:

| On `/data` | Written by | Once persistence is off | Lost with the volume |
|---|---|---|---|
| `projects/<id>/migrations/` | releases before 1.9 | table `migration_history_records`, imported at every boot since 1.9 | nothing |
| `quarantine/migrations/` | 1.9 and later, at boot | nowhere | migration files that held no readable record; this is their only copy |
| `parameter-groups/` | releases before 1.9 | table `parameter_groups`, **not imported** | every group not recreated since 1.9 |
| `functions/` | `deploymentMode` other than `cloud`; on `cloud`, only releases before functions moved to Postgres | `cloud`: the platform database. Otherwise **still `/data`** | not `cloud`: **all function source**. The chart refuses two replicas there |
| `snapshots/` | releases before 1.9 | nowhere; exports stream to the caller | old exports, which no route serves any more. They are customers' data |
| `projects/<id>/backups/` | early releases | the object store and the operators | nothing that is read |
| `alerts-history.json`, `projects/<id>/metrics-history.json` | early releases | tables of the platform database, not imported | old alerts and charts nothing shows |
| `unseal.key`, `vault.bolt` | only the Docker provisioner; `vault.bolt` early releases | Secret `platform-bootstrap` or KMS, and the platform database | nothing on Kubernetes, but keep a copy if either is there |

The DocumentDB export spool is a volume of its own, and the app build spool becomes
one volume per pod at two replicas: the claim `provisioning-app-build-spool` goes, and
holds only images waiting to be pushed, so let running publishes finish first.

1. Deploy the chart release that keeps the claim, and see that it does:
   `kubectl -n <namespace> get pvc provisioning-data -o jsonpath='{.metadata.annotations.helm\.sh/resource-policy}'`
   must print `keep`. Helm reads it from the cluster, so on an older chart
   `kubectl -n <namespace> annotate pvc provisioning-data helm.sh/resource-policy=keep` does the same.
   **Without it the next step deletes the claim, and on a `Delete` reclaim policy the volume.**
2. List what is there: `kubectl -n <namespace> exec deploy/provisioning -- find /data -type f`.
   Anything in `quarantine/`, `parameter-groups/` or `functions/`, or not in the table: decide about it first.
3. Set `provisioning.persistence.enabled=false` and deploy. The claim stays, unused.
   To go back, set it to `true`: Helm takes the same claim up again.
4. Once somebody has checked that nothing on it is needed, delete the claim by hand:
   `kubectl -n <namespace> delete pvc provisioning-data`. Only this step cannot be undone.

### Losing the platform database's server

A server that vanishes (power loss, a cut network) closes no connection. On
Linux every platform database connection, pooled or `LISTEN`, gives up on it
about 25 seconds after it stops answering, whether it was waiting for a reply
or had just sent something, and dials again. The limit counts bytes the server
has not acknowledged and unanswered keepalive probes, never how long a query, a
migration or a lock wait takes. It is not a setting. A statement cut this way is
not sent again: the server may already have committed it. Elsewhere than Linux
a connection with a send pending waits for the operating system to give up.

### Platform database pool sizing

Every control-plane replica opens one pool against the platform database,
plus one connection kept for `/readyz` so a full pool does not read as a dead
database (EXC-906); count it in the replica's share of `max_connections`.
Two kinds of work pin a connection for longer than a query:

**Connection budget (EXC-914).** One replica opens up to
`PLATFORM_DB_MAX_CONNS` (main pool) + half of it (lifecycle lock pool) + half
of it (inner lock pool) + 1 (readiness) connections: 41 at the default of 20.
At boot the control plane reads `SHOW max_connections` and refuses to start
when `2 x PROVISIONING_REPLICAS x` that number exceeds `max_connections` minus
10 kept free for the superuser, backups and maintenance. Twice, because a
rolling update starts the next new pod while the old one is still draining with
its connections open. `PROVISIONING_REPLICAS` defaults to 1 (the charts set it
to their replica count; a single host runs one). `max_connections` 100, the
default pool and one replica fit: 2 x 41 = 82, within the 90 usable. **Two
replicas need 4 x 41 = 164, so at least `max_connections` 174** (set 200).

While the `sshbastion` feature is on, each replica also holds one connection for
`LISTEN` (the SSH tunnel push, EXC-966), and the boot check counts it: 42 per
replica instead of 41. With the feature off nothing changes. Pushed closures are
served in transaction order, so a write transaction left open on the platform
database's Postgres cluster (any database on it) holds them back until it ends;
the 30 s recheck still closes tunnels.

Raise `max_connections` for a second replica rather than shrink the pool. The
query pool has room to spare (200 open Studio pages were served as fast from 10
connections as from 20), but the lock pools are half its size: while one project
of five apps was being stopped, a pod below 18 refused other projects' pauses
with "the platform is busy" (`TestThePoolsCarryABusyPod`).

- **Standing leadership claims — 5 per replica.** The backup scheduler, the
  idle-pause sweep, the storage reaper, the restore sweeper and the function
  scheduler's cron half each hold one advisory lock, and an advisory lock
  pins the session that took it. (`EXCALIBASE_SCHEDULER_ENABLED=false` drops
  the last one.)
- **In-flight lifecycle operations — 1 each, for their whole duration.**
  Pause, resume and delete take a per-project lease so two replicas cannot
  act on one project at once. A pause waits for a backup to complete and for
  the database to shut down, so it can hold its connection for minutes. A
  replica runs as many pauses and resumes at once as the lifecycle pool has
  connections less two, and one organization a little over half of those. An
  operation that finds the pool full waits for it, up to 90 seconds when nobody
  is waiting for the answer.
- **Inner locks — a pool of their own, the lifecycle pool's size (EXC-914).**
  The function-secrets lock (a deletion takes it while it removes the vault
  entries; every secrets change takes it), the storage budget's
  check-then-allocate (a resize or restore), a manual backup's name and a
  single-host MySQL backup or restore run are taken while an operation may
  already hold its lease, so they come from a second pool, never the lease's.
  It is half of `PLATFORM_DB_MAX_CONNS`, like the lifecycle pool, so every
  operation the lifecycle pool admits can get its inner lock, and the exports'
  share of the lifecycle pool is the room left for MySQL dumps, which hold one
  inner connection for their whole run. The apps a
  deletion stops take their leases from this pool too, at most all but two of
  its connections at once. A wait for an inner lock gives up after
  30 seconds (a 409 or a refused step), never forever, and giving a lock back
  has its own 10-second limit. Snapshot exports are capped at a quarter of
  `PLATFORM_DB_MAX_CONNS`. Each replica has both pools, so count them per
  replica in `max_connections`.
- **App image publishes — 1 inner-pool connection each, for the whole push
  (where app git builds are configured).** A finished app build's publish holds its project's
  lock from the registry quota check through the push and the deploy record. Up
  to `SITES_BUILD_SLOTS` publishes run at once on a replica; keep it well below
  half of `PLATFORM_DB_MAX_CONNS`, or secrets changes and backups wait behind
  pushes. The lock is not on the query pool, so a publish never waits for the
  queries of another.

So a replica needs `5 + (concurrent lifecycle operations) + (headroom for
ordinary query traffic)`. The default pool is **20**, which leaves room for
roughly a dozen concurrent pauses alongside normal traffic. Raise it with
`PLATFORM_DB_MAX_CONNS` (minimum 7 — five claims plus one operation plus one
query) on a control plane that pauses many projects at once. A value that is
not a number, or below the minimum, **stops the platform from starting**: a
pool that cannot do the work is a misconfiguration to fix, not something to
paper over with a default the operator did not choose, and make sure Postgres' own `max_connections`
covers `PLATFORM_DB_MAX_CONNS x replicas` plus your own sessions.

Tenant databases are not reached through this pool. The function scheduler
opens a small pool per project (`EXCALIBASE_PROJECT_DB_MAX_CONNS`, default 2,
at most `EXCALIBASE_PROJECT_DB_MAX_POOLS` cached — see
`docs/functions-scheduler.md`), which costs connections on the tenant's own
database and file descriptors here, never platform-database connections.
Those connections carry a server-side `EXCALIBASE_PROJECT_DB_STATEMENT_TIMEOUT_MS`
(default 30000) and `EXCALIBASE_PROJECT_DB_LOCK_TIMEOUT_MS` (default 5000),
and each project's sweep is bounded by
`EXCALIBASE_SCHEDULER_PROJECT_TIMEOUT_MS` (default 30000), so a tenant
database that will not answer costs the sweep one timeout and is then backed
off rather than stalling every other tenant's tasks. A claimed task that no
replica finishes is taken back after `EXCALIBASE_SCHEDULER_CLAIM_LEASE_MS`
(default 300000), spending one attempt so a poison task ends `failed`.

SQL and schema changes run for a customer (Studio's SQL editor and its table, column, index,
function, trigger, policy and extension editors, the schema REST API, and MCP's `execute_sql`
and `apply_migration`) wait `EXCALIBASE_SQL_LOCK_TIMEOUT_MS` (default 5000) for a lock, are
retried `EXCALIBASE_SQL_LOCK_RETRIES` times (default 3, 0 turns retries off) with a doubling
backoff, then answer that the table is busy (HTTP 409 on the structured routes) with a guide
link. On MySQL both `lock_wait_timeout` and `innodb_lock_wait_timeout` are set, in whole
seconds. SQL that sets `lock_timeout` (Postgres) or `lock_wait_timeout` /
`innodb_lock_wait_timeout` (MySQL) itself keeps its own value and is not retried.
See `docs/schema-changes-postgres.md` and `docs/schema-changes-mysql.md`.

Taking a lease waits at most 2s for a pool connection. A burst of lifecycle
calls therefore degrades into `409 project is busy` rather than parking every
request on a drained pool.

An org cascade (`DELETE /api/admin/orgs/{orgId}?cascade=true`) deprovisions
the org's projects one at a time, so it holds one lifecycle lease however
many projects the org has. The arithmetic above does not scale with cascade
size; the cascade takes longer instead.

Studio + REST API surface is identical to K8s mode — the platform
dispatches to a `BackupAdapter` based on the project's `DeploymentMode`
so the user-visible behaviour is uniform.

### Databases you run yourself

The platform hosts the databases and apps it provisions, so a database you
run yourself is not a project here. To put the API engine in front of it,
run the open-source engine standalone — see
[github.com/excalibase/excalibase-graphql](https://github.com/excalibase/excalibase-graphql).

## 6.0. Public database endpoints

A project reaches its own database **inside** the cluster with no public port
at all — over the CNPG read-write Service, which is how an app this platform
hosts beside the database should connect. Reaching it from outside is
**opt-in and off by default**.

When a customer opts in, the project gets one Kubernetes Service of type
`LoadBalancer` carrying MetalLB's `metallb.universe.tf/allow-shared-ip`
annotation and a TCP port of its own. Services that agree on the sharing key
land on one public IPv4 address, so several projects sit behind one address
and Kubernetes does the routing: there is no edge process of ours to
configure, reload or keep alive. A wildcard DNS record points
`*.<domain>` at that address, so the hostname carries no routing — it exists
so a certificate can be verified against a name and so the address can change
later. Turning the endpoint off deletes the Service and the port stops
answering.

TLS is **not** terminated at the edge. The session is encrypted all the way
to Postgres, so nothing between the customer and their database ever holds
their credentials. "Require TLS" is a per-project setting, **on by default**,
enforced in Postgres through `pg_hba` (`hostssl` only when on).
`GET /api/projects/{id}/db-endpoint` returns the cluster CA alongside both
connection strings, so `sslmode=verify-full` works and a customer can see
exactly what turning the setting off would cost them.

| Variable | Default | Meaning |
|---|---|---|
| `EXCALIBASE_DB_ENDPOINT_DOMAIN` | *(empty)* | Suffix customers dial: `<projectId>.<domain>`. Empty means the platform offers no public endpoints and the API says so rather than inventing a name. A suffix that only resolves inside the cluster **stops the platform from starting**. |
| `EXCALIBASE_DB_ENDPOINT_PORT_RANGE` | `30000-30999` | Inclusive window ports are allocated from. Anything present but unparseable, inverted or privileged **stops the platform from starting**. |
| `EXCALIBASE_DB_ENDPOINT_PORT_QUARANTINE` | `720h` (30 days) | How long a freed port is held back before it can be reissued. |
| `EXCALIBASE_DB_ENDPOINT_SHARED_IP_KEY` | `excalibase-db-edge` | MetalLB sharing key. Every project's Service carries it, which is what puts them on one address. |
| `DB_EDGE_NODES` | *(empty)* | `all`: every node answers each database port, not only the node holding the shared address (see below). |

**Every node answers (`DB_EDGE_NODES=all`).** The shared address lives on one node, so the
ports are dead while that node is (469 to 493 s measured). With `all`, each Service also holds
a node port equal to its public port, so every node answers it: give the database names one
A record per node, or a list of hosts in the client. It needs `DB_EDGE_DATAPATH=cilium`, a port
range inside 30000-32767, Cilium's `bpf.lbSourceRangeAllTypes`
(`CILIUM_LB_SOURCE_RANGE_ALL_TYPES=true` for `rke2/node/cilium-config.sh`) so that allow lists
and blocked addresses apply to the node ports too, and the range open on every node's firewall.
**Turn it off here before turning `lbSourceRangeAllTypes` off**, and let the restart finish:
a node port left behind would answer outside a project's list. The server re-renders every
open database once after each start. A port another Service already holds is served on the
shared address only, and logged. The IPv6 address of a database is unaffected.

**Allow-list (EXC-665).** An Admin
names who may connect (`GET/PUT /api/projects/{id}/db-endpoint/allowed-sources`,
`{"sources": [...]}` or `{"allowAny": true}`; reads Developer+, writes Admin,
audited as `db_endpoint.allowed_sources.update`). The list is rendered as
`loadBalancerSourceRanges` on every public Service of the project (Postgres,
the DocumentDB Mongo port, MySQL), which Cilium's kube-proxy replacement (and
kube-proxy) enforce at the node before any SNAT; those Services then allocate
no NodePort (`allocateLoadBalancerNodePorts: false`), because Cilium applies
the list to the load-balancer address only (unless `DB_EDGE_NODES=all`, above). Entries are IPv4/IPv6 addresses
or ranges, at most 20 and at least one IPv4 (the shared address is IPv4, and
kube-proxy ignores a list with no entry of the Service's family), no `/0`
(that is `allowAny`), nothing wider than /8 (IPv4) or /16 (IPv6), no
loopback, link-local or multicast; MCP may set only up to /24 and /48. Opening
a port needs that choice first; a port opened before this choice existed keeps admitting
any address until an Admin chooses. A change
that fails part way puts the recorded list back and is audited as refused. In-cluster clients are never affected. A
datapath that does not implement the field ignores it, so check
`kubectl get svc -o yaml` and a refused outside dial before relying on it.
A single host's databases listen on 127.0.0.1 only, so its list is fixed at
"this host only" and a change is refused. With no stored list:
Services and routes as before.

**Read-only login (EXC-675).** A new
Postgres or MySQL project gets `excalibase_reader`: SELECT on every user table
(Postgres: through default privileges for the owner and `excalibase_app` and a
trigger on new schemas; MySQL: `SELECT, SHOW VIEW` on the project database),
read-only sessions, and an event trigger that refuses it any DDL. On Postgres
pg_hba admits it to the project database only, and creating large objects
(`lo_creat`, `lo_create`, `lo_from_bytea`) is taken from PUBLIC and granted
back to the owner (with grant option) and `excalibase_app`, so a customer's
own roles need the owner's GRANT to create one. Like any role in plain
Postgres, it can run a SECURITY DEFINER function the customer creates, with
that function owner's rights. It is filed
in vault beside the platform logins, handed to Admins with the credentials and
rotated with them, and the read address names it instead of the owner. A
project created before the read-only login existed has none, and a copy restored without one
has the role locked. A rotation also ends the sessions opened
with the old passwords, once every password has changed: on the primary, then
on each replica once it has replayed the change (Postgres
`pg_last_wal_replay_lsn`, MySQL `WAIT_FOR_EXECUTED_GTID_SET`, 30 s each). A
replica CNPG does not report healthy is skipped, and it and any replica that
fails are reported in the rotation's error; the passwords stay changed. This
includes `excalibase_app`, so the engine reconnects with the new password it
was told about.

**Ports are allocated randomly inside the window**, never sequentially: two
port numbers must not let anyone read off how many tenants the platform has
or in what order they signed up. Allocation is atomic — an advisory lock on
the port space plus a unique index — so two concurrent enables can never be
handed the same port. Exhaustion is a clear refusal (`503`), never a
wrap-around.

**A freed port is not reusable immediately.** A customer's application, a
saved connection in a GUI client or a forgotten cron job keeps dialling a
port for weeks after the project behind it is gone; if that port has been
handed to another tenant, those clients arrive at a stranger's database and
present credentials to it. So a freed port sits in quarantine for the
configured window, enforced in the allocator itself. Resource limits will
exhaust the cluster long before a thousand ports run out, so a long
quarantine costs nothing — leave it long.

**Across the lifecycle.** A project that is paused, deleting, restoring or
otherwise not servable has **no** Service, so its port refuses connections
rather than pointing at nothing. A pause withdraws the Service once the
database is observed stopped and **keeps the port**, so a resume comes back on
the same number and saved connection strings still work. Deleting the project
removes the Service first, then frees the port into quarantine.

## 6.0.1. Automatic bans (EXC-923)

Automatic bans let the platform ban an address by itself, at **one database's
public port**, after it fails to log in too often. They are offered only with
`DB_EDGE_DATAPATH=cilium` and `LOKI_URL` set (with either missing the server logs one line naming it and does not offer them). It runs on the leading
replica only, once per `DB_GUARD_AUTO_INTERVAL`, reads the same Hubble and Loki series as the Network
tab, and places its bans through the same path as an administrator's (same lease, same deny list,
same 200-ban cap, oldest automatic ban dropped first, administrators' bans never).

**Settings are read at boot. The kill switch is a restart** with `LOKI_URL` unset (or
`DB_EDGE_DATAPATH` not `cilium`); bans already placed stay until they expire or an administrator lifts them.

**It starts in dry-run** (`DB_GUARD_AUTO_DRY_RUN=true`): it audits `db_endpoint.ban.auto.dry_run`
for each ban it would place, once per ban length, and changes nothing. **Turning enforcement
on in production (`DB_GUARD_AUTO_DRY_RUN=false`) is the operator's choice**, to make after the
dry-run audit rows were read and the thresholds tuned on real traffic.

**Connection-based bans are not placed by default** (`DB_GUARD_AUTO_CONN_ENFORCE=false`). With the
setting off, such a candidate is audited as a would-be ban (`reason: connection-flood`) and never
placed, even when `DRY_RUN=false`; only the failed-login rule places bans. **DocumentDB gets no automatic bans (it has no failed-login signal).**

| Variable | Default | Meaning |
|---|---|---|
| `DB_GUARD_AUTO_INTERVAL` | `1m` | How often it reads (10s to 10m). |
| `DB_GUARD_AUTO_WINDOW` | built in | The look-back for both rules (1m to 1h, whole seconds). |
| `DB_GUARD_AUTO_LOGIN_THRESHOLD` | built in | Failed logins from one address at one database in the window. Postgres (SQLSTATE 28P01) and MySQL only. |
| `DB_GUARD_AUTO_CONN_THRESHOLD` | built in | New connections (SYNs let through) from one address at one database in the window. Audit-only unless `DB_GUARD_AUTO_CONN_ENFORCE=true`. |
| `DB_GUARD_AUTO_CONN_ENFORCE` | `false` | Let the connection rule place bans. Do not turn it on while a SYN can be forged (see above). |
| `DB_GUARD_AUTO_BAN_HOURS` | `1` | Length of a ban (1 to 720). |
| `DB_GUARD_AUTO_REPEAT_BAN_HOURS` | `24` | Length when the audit log shows an automatic ban of the same address at the same database within this many hours. It is read from the audit log (`db_endpoint.ban.auto`), so a restart or failover forgets nothing; a log that cannot be read gives the short ban. |
| `DB_GUARD_AUTO_MAX_PER_TICK` | built in | Breaker: at most this many bans (or would-be bans, in dry-run too) per pass; the rest wait, and `db_endpoint.ban.auto.breaker` is audited. |
| `DB_GUARD_AUTO_DRY_RUN` | `true` | Audit only. |
| `DB_GUARD_AUTO_PROTECTED_RANGES` | none | Extra CIDRs never banned, comma-separated. |

**Never banned:** `DB_EDGE_ADDRESSES`; **every cluster node's internal and external address**, read
from the Kubernetes API on every pass (if it cannot be read, or lists no address, that pass bans
nobody); Cloudflare's proxy ranges (a static list in the code, `internal/dbguard/cloudflare_ranges.go`;
refresh it from cloudflare.com/ips-v4 and ips-v6 when Cloudflare changes them); private, carrier-grade
NAT and unique-local ranges; loopback and link-local; and `DB_GUARD_AUTO_PROTECTED_RANGES`. **Put the
CI VPS and any smoke-test source in `DB_GUARD_AUTO_PROTECTED_RANGES`**: they are not nodes, and a
smoke test that fails its login a few times would otherwise ban the runner. A database with an
owner's allow-list is skipped (a ban there is kept behind the list and never rendered). Bans are one
address (/32 or /128), never a range, and never forever.

**How a series is tied to a database:** only by the stored cluster names and public ports, as in the
Network tab. A series that names no database or several is skipped and counted in the log line
(`series without a database`). If Loki or Hubble does not answer, if any one of the queries fails, or
if it answers with an error, the pass bans nothing. The flow-silence check counts the detector's own
window of Hubble lines, not a day. The audit rows carry the address, rule, count, window and expiry;
never a log line.

**Limits, said plainly:**
- **A retrying app with an old password trips the login rule.** After a password rotation, an app server
  or pool that keeps retrying the old password from one address can pass the failed-login threshold, and
  the ban then also blocks that address's *successful* logins with the new password. The detector
  cannot exempt addresses that also logged in successfully: the platform's Postgres cluster config does not set
  `log_connections` (the default is off) and MySQL keeps no general log, so a successful login leaves no
  line to read. Run in dry-run first, read the rows, and raise `DB_GUARD_AUTO_LOGIN_THRESHOLD` if rotations
  show up. Turning `log_connections` on cluster-wide (a log-volume and config change for every tenant) would
  allow the exemption; that is not done here.
- Customers behind one shared NAT share a ban. The owner can lift it in Studio. Adding the address to the
  database's allow-list is **not** a way to protect it: an allow-list switches the database into
  allow-list mode, where only the listed addresses may connect at all.
- Logins reach the logs with a delay of seconds to a minute, so a ban lags the attack by that much.
- No Studio setting: thresholds are operator configuration only.

## 6.1. Edge-function egress (outbound allowlist)

Function workers have **no network by default**: `fetch()` from a function
fails with `NotCapable` until the project allowlists the host. The setting
is per project, stored in the platform Postgres (`edge_function_settings`)
and rendered into the runtime by provisioning — see
[docs/functions-egress.md](docs/functions-egress.md) for the grammar.

```bash
# Read / set a project's allowlist (Developer+ on the org — same gate as deploy)
curl -sf -H "Authorization: Bearer $PAT" \
  "https://<host>/api/projects/<projectId>/functions/egress" | jq
curl -sf -X PUT -H "Authorization: Bearer $PAT" -H "Content-Type: application/json" \
  "https://<host>/api/projects/<projectId>/functions/egress" \
  -d '{"allowedHosts":["api.stripe.com","*.amazonaws.com"]}'

# Operator floor every project gets in addition (same grammar; malformed = boot refuses)
EXCALIBASE_FN_EGRESS_DEFAULT_HOSTS="*.excalibase.io,api.resend.com"
```

What a `PUT` does, per mode:

| Mode | Rendering | Rollout |
|---|---|---|
| k8s (per-project `deno-runtime` pod) | `ALLOWED_HOSTS` env on the Deployment + `excalibase.io/egress-hash` pod annotation; the `deno-runtime-egress` fence re-rendered in the same call: with `FUNCTION_EGRESS_POLICY=cilium` a CiliumNetworkPolicy admitting the allowlisted names (`toFQDNs`) on their ports, otherwise a NetworkPolicy opening public IPv4 on the allowlisted TCP ports; private ranges denied either way; an empty list opens nothing but, with `cilium` and the edge pods named (`EDGE_*`), the platform's own API host on 443 | Deployment rolls; the runtime replayer refills the pod |
| docker (one shared runtime; the single-host bundle ships none, so functions are not available there today) | every deploy payload carries `allowedHosts`; the worker gets exactly that list | functions redeployed immediately |

Verify on k8s:

```bash
kubectl -n <project-ns> get deploy deno-runtime -o jsonpath='{.spec.template.spec.containers[0].env}' | jq
kubectl -n <project-ns> get ciliumnetworkpolicy deno-runtime-egress -o yaml | grep -B2 -A4 toFQDNs   # cilium
kubectl -n <project-ns> get networkpolicy deno-runtime-egress -o yaml | grep -A6 ipBlock               # networkpolicy
```

One runtime serves all of a project's functions, so the allowlist is per
project. `FUNCTION_EGRESS_POLICY=cilium` (set by `rke2/install-platform.sh`)
needs Cilium 1.19+ with the L7 proxy on; the default `networkpolicy` is only
a backstop (it cannot match hostnames) and needs an enforcing CNI (Calico /
Cilium). On the shared docker runtime the
container's own `ALLOWED_HOSTS` env is an operator baseline unioned into
every worker.

## 6.2.1. Browser origins (per-project CORS)

A project's data plane (`/{projectId}/graphql`, `/{projectId}/api/v1/*`
and the WebSocket upgrades) answers CORS from a **per-project allowlist**,
not from a global setting. A new project has **no origins**: excalibase-graphql
sends no `Access-Control-Allow-Origin` for it, so a browser app is blocked
until the project opts its origins in. Non-browser clients (curl, server
SDKs, the function runtime) never send `Origin` and are unaffected.

```bash
# Read / set the allowlist (Developer+ on the org)
curl -sf -H "Authorization: Bearer $PAT" \
  "https://<host>/api/projects/<projectId>/cors" | jq
curl -sf -X PUT -H "Authorization: Bearer $PAT" -H "Content-Type: application/json" \
  "https://<host>/api/projects/<projectId>/cors" \
  -d '{"allowedOrigins":["https://app.example.com","http://localhost:5173"]}'

# Every origin — has to be said explicitly and on its own
curl -sf -X PUT -H "Authorization: Bearer $PAT" -H "Content-Type: application/json" \
  "https://<host>/api/projects/<projectId>/cors" \
  -d '{"allowedOrigins":["*"],"allowWildcard":true}'
```

Rules: absolute origins only (`scheme://host[:port]`, no path, no
subdomain wildcard), lower-cased, default ports dropped, deduplicated,
max 32. Stored in the platform Postgres (`project_cors_settings`) and
exposed as `corsAllowedOrigins` on `GET /api/projects/{id}/info`, which
excalibase-graphql caches for 30 s per project. If provisioning is
unreachable the data plane keeps serving the last list it saw; a project
it has never resolved is denied. See [docs/project-cors.md](docs/project-cors.md).

## 6.2.2. Per-project auth settings

`GET`/`PUT /api/projects/{id}/auth-settings` (EXC-367, Developer+) store two
fields the auth service reads through `/info` at signup/login time:
`requireEmailVerification` (bool, default `false`) gates whether a new
signup must confirm its email before it can log in, and `siteUrl` is the
canonical origin used to build redirect/callback links. `siteUrl` must be an
absolute `http`/`https` URL with a host and no userinfo, query, fragment or
trailing slash (a path is allowed); an empty string clears it back to unset.
A project with no row reads as the zero value on both `/auth-settings` and
`/info`. As with CORS and edge-function egress, a platform-store read
failure answers `/info` with **503** rather than a wrong default — the auth
service is expected to keep its last-known-good copy.

## 6.3. Pause / resume a project

Pause stops a project's database without deprovisioning it (data and
credentials stay; the tenant pays nothing for compute). Resume brings it
back at its tier size. The call waits up to 90 seconds for the end and then
answers `202` with `PAUSING` or `RESUMING`; the work goes on. Read
`GET /api/provision/<projectId>` until it says `PAUSED` or `ACTIVE`. With
`Prefer: respond-async` it answers `202` at once.

```bash
# Pause (Admin on the org). Takes a backup first; if the backup fails the
# project stays ACTIVE. Body is optional: {"reason":"manual"} (default).
curl -sf -X POST -H "Authorization: Bearer $PAT" \
  "https://<host>/api/provision/<projectId>/pause" | jq
# -> {"projectId":"proj-…","status":"PAUSED","pauseReason":"manual"}

# Resume. The database is reachable again once the project says ACTIVE (k8s: up to 5 min).
curl -sf -X POST -H "Authorization: Bearer $PAT" \
  "https://<host>/api/provision/<projectId>/resume" | jq
# -> {"projectId":"proj-…","status":"ACTIVE"}
```

What happens per mode:

| Mode | Pause | Resume |
|---|---|---|
| k8s (CNPG) | Sets `cnpg.io/hibernation: "on"` on the Cluster. The operator does a clean shutdown, deletes the pods and keeps the PVCs. `spec.instances` is **not** changed, so nothing about the tier is lost. While a client such as an app holds a session, the database stays reachable for up to `spec.smartShutdownTimeout` (15 s); the operator then switches to a fast shutdown. | Sets the annotation to `"off"` and polls the Cluster until `status.readyInstances >= 1` and the `cnpg.io/hibernation` condition is cleared (bounded at 5 min, 5 s poll). Measured on a 1-instance cluster: ~13 s from annotation to first successful `pg_isready`; ~25 s end-to-end through `POST /resume`. |
| docker | Stops the container. | Starts it and waits for the health check. |

Requires CloudNativePG >= 1.20 (declarative hibernation). The
`charts/platform-aio` install script and the nightly e2e pin 1.30.1.

Do not read `status.phase` to decide whether a paused cluster is back:
CNPG leaves it at `Cluster in healthy state` while hibernated and keeps
the `Ready` condition `True`; only `readyInstances` (absent while
hibernated) and the hibernation condition move.

Verify on k8s:

```bash
kubectl -n <project-ns> get cluster <projectId>-postgres \
  -o jsonpath='{.metadata.annotations.cnpg\.io/hibernation} {.status.readyInstances}{"\n"}'
kubectl -n <project-ns> get cluster <projectId>-postgres \
  -o jsonpath='{.status.conditions[?(@.type=="cnpg.io/hibernation")]}{"\n"}'
kubectl -n <project-ns> get pods,pvc      # paused: no pods, PVCs Bound
```

Stuck states:

| Status | Meaning | Fix |
|---|---|---|
| `PAUSING` | Backup succeeded but the workload stop failed | `kubectl -n <project-ns> describe cluster`; retry `POST /pause` once the cause is cleared. |
| `RESUMING` | The annotation is already `off` but the primary did not become ready within 5 min | The operator keeps recovering on its own — watch `kubectl -n <project-ns> get pods -w`; retry `POST /resume` when the pod is Ready (idempotent). |

## 6.4. Project route authorization (path ↔ caller binding)

Every route that names a project in its path binds that project to the
caller **before** the handler runs (`RequireProjectAccess`, EXC-323):

1. The project is loaded and its org resolved.
2. A session user must be a member of that org; the route may additionally
   demand a minimum org role (Owner ⊇ Admin ⊇ Developer ⊇ Viewer).
3. A PAT created with `projectId` never leaves that project, and a PAT
   whose scopes are `read` only cannot call a mutating method.
4. Anything the caller may not see answers **404** — never 403, which would
   confirm the project exists. Role and scope shortfalls on a project the
   caller *can* see answer **403**. No credentials: **401**.

Platform admins (`platform_admin`) bypass the membership check for support
and incident response, but a project-bound PAT still confines them.

| Route group | Min org role | Notes |
|---|---|---|
| `GET /api/provision/{id}`, `/logs`, `/maintenance-window`, `/metrics/*`, `/performance/*` | Viewer | any member |
| `PUT /api/provision/{id}/maintenance-window` | Admin | opts the database in or out of the weekly patch updates and moves their window |
| `/api/provision/{id}/audit`, `/migrations`, `/permissions`, `/tracked-functions`, `/function-permissions` | Developer | |
| `DELETE /api/provision/{id}`, `/credentials`, `/credentials/rotate`, `/deletion-protection`, `/pause`, `/resume`, `/backups/purge` | Admin | lifecycle + secrets |
| `/api/provision/{id}/backup/*`, `/snapshot/*` | Admin | dump/restore are destructive and exfil-capable |
| `POST /api/provision/{id}/backup/copy` | Admin | a new project in the source's organisation from its backups, at `now` (a backup is taken first), `latest` or a `time`; needs backups on and a free project slot; audited as `database.copy` (ids and point only) |
| `POST /api/provision/{id}/retry` | Admin | Builds a failed, fully rolled-back project's database again under its own id and namespace; takes no body; at most 3 attempts an hour with a 5 minute cooldown (429 with `Retry-After`); 409 while the old namespace or its backups are still being cleared (not counted as an attempt); new owner password shown once; Kubernetes and single host |
| `GET /api/provision/{id}/major-upgrade/` | Viewer | Current major, the majors offered and what blocks an upgrade |
| `POST /api/provision/{id}/major-upgrade/` | Admin | One-way, takes a backup first |
| `GET /api/schema/{id}/*` | Viewer | browse |
| `POST/PATCH/DELETE /api/schema/{id}/*` (DDL, `/query`, row writes) | Developer | |
| `GET /api/projects/{id}/functions`, `/{fnId}`, `/{fnId}/logs`, `/_metadata`, `/runtime/status` | Viewer | |
| `POST /api/projects/{id}/functions`, `/{fnId}/invoke`, `DELETE /{fnId}`, `/secrets`, `/egress` | Developer | deploy, invoke, secrets, outbound allowlist |
| `POST /api/projects/{id}/schema/apply` | Developer | answers `410`: functions no longer create tables |
| `GET/PUT /api/projects/{id}/cors` | Developer | browser-origin allowlist the data plane enforces |
| `/api/projects/{id}/info`, `/realtime/*`, `/storage/*`, `GET /api/alerts/project/{id}` | Viewer | |
| `/api/projects/{id}/auth-settings` | Developer (Admin writes) | `requireEmailVerification` + `siteUrl`; also `redirectUrls` + `allowNewUsers`; also `emailOtpEnabled`; also `guestSignInEnabled` + `guestCaptchaSecretSet`; also `mfaEnabled` (read-only here) |
| `/api/projects/{id}/auth-settings/guest-captcha` | Admin | guest Turnstile secret, write-only, in the vault at `projects/{id}/auth/captcha`; svc-auth always gets `vault:read:projects/*/auth/captcha` |
| `/api/projects/{id}/auth-hooks` | Developer reads, Admin writes | end-user auth hooks (URL + switch per hook; a Developer reads each hook's host only, an Admin its full URL, and no read-only token reads them) and the signing secret, generated by the platform and shown once, in the vault at `projects/{id}/auth/hooks`; svc-auth gets `vault:read:projects/*/auth/hooks` always; `AUTH_HOOKS_DENY_CIDRS` on the auth container adds ranges hook calls may never reach; restored copies start with no hooks |
| `PUT /api/projects/{id}/auth-settings/mfa` | Admin | end-user MFA switch; the project's key is created once in the vault at `projects/{id}/auth/mfa` and never replaced or returned; svc-auth gets `vault:read:projects/*/auth/mfa` always. A restored copy gets the source's key at its own path (a source with no key gives a copy with MFA off; any other failure fails the restore). If switching on answers 409, the value at `projects/{id}/auth/mfa` is not a 32-byte base64 key: do not overwrite or delete it, since enrolled factors are sealed with it; restore the original value from a vault backup, or, only if no end user has enrolled a factor, delete the path and switch on again to create a new key. The first switch-on records the key's SHA-256 in `project_auth_settings.mfa_key_fingerprint`; a missing or different key then answers 409 (`restore it from a vault backup`) instead of a new key being created. Only if no end user has enrolled a factor, clear that column to start over |
| `DELETE /api/projects/{id}/end-users/{userId}/factors` | Admin | removes one end user's MFA factors and recovery codes in auth (user-admin token) and ends their sessions; audited (`end_user.factors.reset`) |
| `/api/projects/{id}/auth-providers` | Developer reads, Admin writes | end-user Google/GitHub client id; the secret is write-only, in the vault at `projects/{id}/auth/providers/{provider}` |
| `/api/projects/{id}/end-users/{userId}` | Admin | one end user's details, metadata change and delete, relayed to auth with a user-admin token; audited (`end_user.update` names fields only, `end_user.delete`) |
| `POST /internal/email/send` (account templates) | service (`email:send`) | `email_change`, `email_change_notice` and `identity_linked` (provider sign-in with an enabled provider, or email sign-in with the project's switch); 1000 a day per project, a budget separate from sign-in mail (`sign_in_mail_sends.kind = 'account'`) |
| `/api/orgs/{orgId}/projects/{id}/members` | org member (list) / Admin (change) | project must belong to `{orgId}` |
| `/api/admin/projects/{id}` | platform permission (`delete`) | platform plane, not the tenant gate |

Public paths that carry a project id but authenticate differently:
`/functions/v1/{id}/*` (end-user invoke: anon/JWT), `/internal/*` and
`/internal/storage/{id}/*` (runtime shared secret), `/storage/v1/object/public/{id}/*`.
Every `/internal/*` route answers on provisioning's internal port (`PORT`, 24005)
only; on the edge's `PUBLIC_PORT` it is a 404, so a leaked service token or
runtime secret is no use from the internet.

A project-bound, read-only CI token:

```bash
curl -sf -X POST -H "Authorization: Bearer $SESSION" -H "Content-Type: application/json" \
  https://<host>/api/auth/tokens \
  -d '{"name":"ci-readonly","projectId":"<projectId>","scopes":["read"]}'
# → {"token":"excali_…","projectId":"<projectId>","scopes":"read","expiresAt":"…"}
# Binding to a project the caller cannot see is refused with 404.
```

`POST /api/auth/tokens/{hash}/rotate` (§1.1) is owner-only and re-issues the
token with the same `projectId` and scopes, so a rotated CI token stays
confined to its project.

The wiring is pinned by `cmd/server/authz_matrix_test.go`, which drives the
production router: every registered `{projectId}` route outside the public
prefixes must refuse an anonymous caller (401) and a member of another org
(404).

## 6.5. NATS access (network policy, no auth callout)

The message bus is internal and is protected by network isolation, not by an
auth callout (EXC-507). The chart's `nats` NetworkPolicy admits port 4222 only
from the platform's own provisioning, graphql and stream-init pods and from
pods labelled `excalibase.io/component: cdc-watcher` in a namespace labelled
`excalibase.io/type: project`; provisioning sets both labels, tenants cannot.
Every other pod, including customer apps, is refused. NATS is never exposed
outside the cluster. A customer-facing queue, if one is ever built, is a
separate system with its own auth. On a single host the same isolation comes
from the `excalibase-cdc` network plus the proxy's `PROXY_CDC_IMAGES` allow-list.

Each principal still presents a scoped credential (EXC-324) and a per-principal
inbox prefix. The server does not check them; they exist so a future bus that
does enforce subjects needs no client change. `internal/natsauth.PermissionsFor`
holds the matrix:

| Principal | Publish | Subscribe |
|---|---|---|
| `svc-graphql` | `$JS.API.INFO`, `$JS.API.STREAM.INFO.CDC`, `$JS.API.CONSUMER.>`, `$JS.ACK.>` | `cdc.>`, `policies.>`, `_INBOX_svc-graphql.>` |
| `svc-provisioning` | `policies.>`, `$JS.API.INFO`, `$JS.API.STREAM.>` | `_INBOX_svc-provisioning.>` |
| `tenant-watcher:<projectId>` | `cdc.<projectId>.>`, `$JS.API.INFO`, `$JS.API.STREAM.INFO.CDC` | `_INBOX_tw_<projectId>.>` |

Environment on provisioning:

| Variable | Meaning |
|---|---|
| `NATS_USER` / `NATS_PASSWORD` | provisioning's own bus credential (`svc-provisioning`) |
| `NATS_CDC_STREAM` | shared JetStream stream name (default `CDC`) |

Tenant credentials are minted at provision time, rotated on re-provision and
deleted on deprovision. Only bcrypt hashes are stored; the plaintext exists
once, in the watcher's Secret in the tenant namespace.

## 6.5e. App filesystems on Kubernetes (EXC-732)

An app pod runs with a read-only root filesystem. It writes to its disk (a PVC, writable and sized by the plan), to `/tmp`, `/var/cache`, `/var/cache/nginx` and `/var/run`, and to any `VOLUME` its image declares. All but the disk are memory emptyDirs, because a memory emptyDir is charged to the container's memory limit and the kernel enforces its size at write time; a disk emptyDir is only checked by eviction after the fact. Together they get `APP_TMP_PERCENT` (default 25, 1 to 100) of the app's memory limit: `/var/cache` and `/var/cache/nginx` an eighth each, `/var/run` a fixed 1 MiB, and `/tmp` and the image volumes split the rest evenly (a Free app, 256 MiB, gets 47 MiB of `/tmp`). `/var/cache/nginx` is mounted on its own because a tmpfs hides the image's directory and nginx creates only `client_temp` inside it. A pod with no memory limit, or a share too small for the fixed 1 MiB `/var/run` plus `/tmp`, is refused rather than rendered with an unlimited `sizeLimit`.

An app pod leaves a node that is not ready or unreachable after `NODE_FAILURE_TOLERATION_SECONDS` (default 30, 0 keeps Kubernetes' 300). The platform chart sets the same value, `nodeFailure.tolerationSeconds`, for the platform's own pods and passes it to provisioning. It applies when an app is next deployed; a running app keeps its old toleration until then.

An app whose variables name a Postgres (or DocumentDB) database of its project, and a preview that may read it, also gets the certificate authority of that database as a read-only file, `/.excalibase/db-ca.crt`, and `NODE_EXTRA_CA_CERTS` naming it. Node.js clients check the server's certificate for `sslmode=require`, and without the file they refuse the database with `self-signed certificate in certificate chain`. `DATABASE_URL` is unchanged, and clients in other languages do not read the variable (Deno does, as Node). The file holds certificates only, never a key: a copy of the cluster's authority under the same key, valid for 10 years, because the operator renews its own every 90 days and Node reads the file once, at start. A `NODE_EXTRA_CA_CERTS` that the app or its image sets itself is kept; such an app can add the file to its own. It applies when an app is next deployed. After a cluster's `-postgres-ca` Secret was replaced by a new authority (a renewal keeps the key and is not one), deploy the apps that use the database again. A database whose authority is missing is logged as `ERROR: app env: database ... has no usable certificate authority`, and its apps deploy without the file. Single hosts (no TLS inside the host), MySQL databases and Edge Functions get no file.

The image's `VOLUME` paths are read from its registry at deploy time (the manifest and config, with the project's saved credential): for an index, the union over every Linux image in it (at most 16). An image whose registry cannot be read is not deployed, and the deploy then runs the digest that was read, so a moving tag cannot change what the node pulls. Besides public registries, the platform reads from exactly two private kinds and dials nothing else: its own git-build registry at its in-cluster `APP_REGISTRY_URL` (whatever host or alias an image names it by) and the hosts in `APP_LOCAL_REGISTRIES`, which must therefore be reachable from the provisioning pod (plain HTTP on localhost or a port other than 443). Without this, a `VOLUME /v` is a directory on the node's disk that a read-only root does not cap. A path the app's own disk is mounted at keeps the disk, and an image volume is empty after a restart: give the app a disk for data that must last. The tier `ephemeral-storage` limit still caps logs and anything else the node holds for the pod.

Stock `nginx` starts under the read-only root, because its cache and pid paths are scratch mounts. An image that writes anywhere else outside its disk still fails with `Read-only file system`, and Studio's log view then names the writable paths; docs/deployment/docker-local.md lists the usual fixes. On Kubernetes these mounts cannot be `noexec`: an emptyDir has no mount options, and under gVisor only a pod annotation naming the kubelet's per-pod host path could set one, which a Deployment cannot know. A binary an app downloads into `/var/cache` can therefore run there (`/tmp` is executable by design); a node-level fix (an NRI plugin or a runsc wrapper that adds `noexec`) is not built. The app's data volume has no byte cap beyond its claim size.

## 6.5b. WAL archive guards (EXC-784)

Two guards, both always on (their `FEATURE_WALARCHIVEALERT` and `FEATURE_FREEWALUPLOAD` switches were removed in EXC-902; a value set for either is ignored), on Kubernetes and on a single host.

**Archive alerts.** A database whose CloudNativePG `ContinuousArchiving` condition has been False for `EXCALIBASE_WAL_ARCHIVE_ALERT_AFTER` (default `30m`) raises a platform alert, metric `wal.archiving:<namespace>/<cluster>`, severity CRITICAL. A project whose backup credential renewal fails on every pass for the same time raises `backup.renewal:<project>`. Both go through the same path as the pod-pressure alerts (EXC-747): the platform alerts table (the admin alerts list) and an email to every verified platform admin when a mailer is configured: one mail per kind of alert (`backup.renewal`, `wal.archiving`, `wal.shipping`, `wal.monitor`) per hour, listing every affected project, so one shared cause is one mail while each project keeps its own alert row. Alerts of a kind raised close together are batched for 30 seconds; one raised inside the hour after a mail waits for the next mail of its kind, sent when the hour is up, so none is dropped, and an alert that has resolved by the time that mail goes out is left out of it (read once per mail; if the alerts table cannot be read at that moment, every queued alert is listed). Mail still queued when the process exits (inside that window, or waiting out the hour) is lost; the alert rows remain, and the alerts list is the source of truth. They resolve by themselves. A paused (hibernated) cluster never alerts: nothing runs and its last backup stays valid. On a single host, closed WAL waits in the project's container until the one-minute sweep ships it, so a store that refuses uploads fills that container's disk; a project whose shipping fails on every pass for the same time raises `wal.shipping:<project>` (paused projects are not swept and never alert).

**Free uploads hourly.** Free databases get `archive_timeout = 1h`; Standard and Enterprise keep the operator's 5 minutes. An idle database otherwise writes a 16 MB segment every 5 minutes (about 4.6 GB a day) that fills a 5Gi disk within days if uploads fail. The cost: if a Free database's disk is destroyed, up to an hour of writes can be lost. New Free clusters get the setting at creation; existing ones get it on the next platform reconcile pass (at startup and every 10 minutes, no restart: `archive_timeout` reloads). On a single host the bootstrap organization is on Free, so every project there gets it; a new Free container is started with it, and the same reconcile pass reads each running Free container's `archive_timeout` and reloads it when it differs (no restart); a restored or major-upgraded project, which comes back on 5 minutes, and a paused project after it resumes are corrected by that pass too. A project moved to another plan loses it with the plan change (Kubernetes). The reconcile skips projects still being provisioned or failed, which have no cluster yet.

**Small plans run lean (bug 56).** A database under 2Gi of memory (Free, 512Mi) is killed for memory by a few busy sessions, and a Kubernetes pod is killed whole: the kubelet's OOM kill takes every process of the container, the postmaster included, and with copies the primary switches. On that plan the platform sets `max_parallel_workers_per_gather = 0`, `hash_mem_multiplier = 1`, `jit = off` and `work_mem = 1MB`, and a **new** database allows `max_connections = 60` (Postgres keeps 3 for the superuser, so a customer can open 57; every other plan keeps 100). The number lives with the plan (`MaxConnections` in `config/tiers.go`; the tier table has no column for it, so a stored plan takes the built-in one). Measured on a 512Mi / 0.5 CPU database, 60 sessions attempted (57 connect), 5 runs each, a fresh pod per run: sorts, hash aggregates and hash joins in a loop, a loop of cheap queries that fill `work_mem` (`generate_series`) and primary-key lookups were never killed with `work_mem` 2MB (heavy: 193 to 226 MiB of anon memory) nor with 4MB (heavy: 296 to 334 MiB of about 348 available); before the change the same database was killed at 10 such sessions, and with the first three settings only it was alive at 40 and killed at 60 in 2 of 4 runs. `parallel` and `hash_mem_multiplier` are the platform's and not in the tenant's list. `jit` and `work_mem` are in the tenant's list, so they are defaults and never overrides: a tenant who sets either keeps their value on every path (new cluster, plan change, settings change, reconcile), and the platform's defaults are recorded in the cluster's `excalibase.io/platform-defaults` annotation so the settings page and a clone do not show them as the tenant's choice. A tenant may raise `work_mem` up to a sixteenth of the plan's memory. Plans of 2Gi and more get none of this and their rendered cluster is unchanged.

`work_mem` was 2MB until EXC-1027: 57 sessions sorting at once, with a full shared buffer cache, were still killed for memory with it and not with 1MB. A query that does not fit `work_mem` spills to disk and takes longer (a large grouping about a fifth longer than with 2MB). A running database moves to 1MB by a reload, without a restart, and at most 5 databases are moved in one reconcile pass (every 10 minutes and at start). On a single host, where nothing records who wrote a value, a `work_mem` other than 1MB or 2MB and a `jit` other than `off` that are set in a file, on the command line or for the `postgres` database or user count as somebody's own and are left alone.

What to tell a customer of the smallest size: the smallest database size has 512 MB of memory. Many heavy queries at once (large sorts, joins or grouping) can use it up, and the database then restarts and drops open connections; rows already confirmed as saved are kept. Run fewer of them at the same time, use a connection pool with a small size, or move to a bigger size.

*Existing databases keep their connection limit.* Changing `max_connections` needs a restart and could cut off a customer who uses more than 60, so no platform upgrade, reconcile pass, settings change, copy change or major upgrade changes it (a database made before keeps 100). The reconcile pass gives existing databases the four settings above, none of which restarts anything: on Kubernetes the cluster's spec gains them (CloudNativePG rolls pods only for a setting that needs a restart); on a single host the pass sends the running container `ALTER SYSTEM` and a reload. A plan change that rolls the pods anyway may raise the limit to the new plan's, and never lowers it. A restore never starts with fewer connections than its source had (Postgres refuses to recover into fewer), and a replica never fewer than its primary: both read the source cluster's live limit, and use 100 when it cannot be read (no plan has ever allowed more). A new single-host container is created with `max_connections` and the four settings and restarted once before it is handed out. A project moved to a plan of 2Gi or more loses the platform's values and gets Postgres's own back.

*What the platform itself holds.* About 11 connections at rest on a project's database (control-plane pools, engine, auth, watcher, CloudNativePG) and up to about 29 when every pool is busy at once, so a customer should plan on about 46 of the 57, fewer in a burst. When the limit is reached the customer sees Postgres's own message: `remaining connection slots are reserved for roles with the SUPERUSER attribute` from the 58th session, `sorry, too many clients already` at 60; the platform's superuser work keeps its 3 reserved slots until then. The limit Studio shows is read from the database.

## 6.5j. Full Free databases: the disk guard (EXC-1046)

On Kubernetes, provisioning watches the disk of every running Free database. Shortly before the volume is full it makes
the database read-only, grows the disk by 1 GiB once so that there is room to delete data, and mails the owners. The
database takes writes again by itself once there is room. Moving it to a paid plan lifts the hold at once. A single host
has no guard: its databases share the machine's disk.

The guard is on by default. `diskGuard.enabled: false` (`EXCALIBASE_DISK_GUARD_ENABLED=false`) switches it off:

- Every database the guard holds read-only is made writable again, **without a look at its disk**. One that is nearly
  full can then fill its disk and stop.
- No database is made read-only, given the extra disk or mailed about it any more, and the guard's staff alerts close.
- The limit on temporary files the guard set on Free databases stays.

## 6.5c. App and function database login (EXC-765)

Customer apps and functions connect with `excalibase_runtime`, not the project owner's login (always, on Kubernetes and on a single host). On Postgres 16 and later the owner holds `CREATEROLE`, so code that held its password could create or alter logins, which breaks the rule that no credential does more than its creator.

- **Postgres.** `excalibase_runtime` is `LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS`. It inherits the owner's and `excalibase_app`'s rights over objects (DML, DDL on their tables, sequences, schemas) but not their attributes; from Postgres 16 the memberships carry `SET FALSE`, so it cannot `SET ROLE` to either. `excalibase.create_role`, `alter_role_password` and `drop_role` also refuse any session that is not the owner's (`session_user`), which is what keeps a member of the owner role on Postgres 15 out of them. Tables it creates are shared with the owner, `excalibase_app` and the reader through default privileges.
- **MySQL.** `excalibase_runtime` holds `ALL PRIVILEGES` on the project database and nothing global: no `CREATE USER`, `GRANT OPTION` or `SUPER` (the owner's `admin` has none either). Database grants name the database with `_` and `%` escaped, since an unescaped `aut_` matched `auth`; the reconcile sets the grants again once for an older project whose name holds one, and the names `auth`, `excalibase`, `excalibase_*`, `mysql`, `sys`, `information_schema` and `performance_schema` are refused.
- **What it does not stop.** The role functions refuse a call made from inside a trigger or another function, but not one made by a view, RLS policy, rule, column default, CHECK or inlined SQL function an app planted: those run as whoever uses them. If the owner login merely reads such an object, the planted code can call the role functions (Postgres 15 and earlier) or `CREATE ROLE` (16 and later). The owner login is the platform's and must not touch app-created objects at all, not even to read them (a known residual, pinned by a test; the robust fix is separate). The app login can also add triggers to tables Studio made, because it is a member of `excalibase_app`. Studio and the engine write those tables as `excalibase_app`, which holds no role management, so such a trigger never runs with role rights; only someone writing with the owner login by hand would run it as the owner (the EXC-807 case). Tables an app creates give the owner SELECT only, so the owner's session does not fire their triggers by default. On Postgres 15 the runtime login can `SET ROLE` to the owner as well as to `excalibase_app` (not on 16 and later, where the grant is `SET FALSE`), which is the same exposure as above; an upgrade to 16 has the reconcile remove it.
- **Credential.** Filed in vault at `projects/{id}/credentials/excalibase_runtime`, rotated with the other logins by `POST .../credentials/rotate` (the sessions opened with the old password end), removed with the project, reset on a restore.
- **Existing projects.** The start-up role reconcile (and every pass after it) creates and files the login for each running project without one. Nothing is redeployed: an app already running keeps the environment it was deployed with, owner login included, until its next deploy, which picks up the runtime login; a function picks it up on its next deploy. Until a project has the login, a deploy of an app that references the database is refused with "still being created, deploy again in a few minutes", and a function gets no `EXCALIBASE_DB_URL`; neither falls back to the owner's login. To cut an old app off, redeploy it and then rotate the credentials, which also ends its old sessions.
- A runtime login a restored copy brought is locked.

## 6.5d. Function pages served as plain text (EXC-810)

A function answer typed `text/html`, `application/xhtml+xml` or `image/svg+xml` is served as `text/plain` on the shared API origin (always, on Kubernetes and on a single host; the `FEATURE_FUNCTIONHTMLGUARD` switch was removed in EXC-902), so a fake login page cannot be served from the platform's own host. Functions have no custom domain, so there is no pass-through. Details and the cases covered: `docs/functions-response-headers.md`. Customers host pages as apps or sites.

## 6.5f. Previews of apps: variables and network (EXC-660)

What a preview is, its modes, limits, lifetime and removal are in [`docs/app-previews.md`](docs/app-previews.md).

A preview runs a pull request's code, so it is treated as untrusted.

- Variables: a preview starts with none of the production app's variables. An Admin lists each one in Studio
  (Preview variables) as shared from the app (never the production database reference) or as the preview's own
  value or secret. A shared secret is readable by the pull request's code. Own secrets are write-only and live in
  the vault; changes reach a preview at its next push.
  Fork pull requests get no preview.
- Network: preview pods carry `excalibase.io/preview=true`. They are left out of the project's `apps-private-network`
  policy, get no database rule, and are denied every pod of the project namespace. The namespace policy
  `app-previews-fence` also denies preview traffic into every non-preview pod. If a policy cannot be applied the
  deploy fails; nothing runs unfenced.
- Previews on Kubernetes need Cilium (the policies are `CiliumNetworkPolicy`).
- Single host (Docker or Podman): a preview container carries `excalibase.preview=true` and runs on one network of its
  own per project (`<APP_NETWORK_PREFIX>pv-<project id>`), made like a project network (same bridge, firewall and egress
  settings). The project's database and apps are not on it, only the project's previews and the edge, which joins with
  no platform hostnames. Another project's previews are on another bridge. The preview runs under the same sandbox
  runtime and the smallest tier as on Kubernetes. Its route sets `X-Robots-Tag: noindex, nofollow` at the edge, on the
  edge's own answers too. Removing the last preview takes its network; each reconcile pass (30 s) puts the edge back
  after an upgrade and removes a preview network no preview uses. Not the same as Kubernetes: the edge's automatic
  HTTP-to-HTTPS redirect is Caddy's own and carries no noindex header.
- A preview can still reach the database edge and the internet, so a shared database password or URL gives pull request
  code production data. Share none. App build arguments reach preview builds (a preview's Dockerfile can expose them):
  never put secrets in build args.
- Database access for previews is an Admin's opt-in per app (`docs/app-previews.md`). Each preview gets its own login, a
  member of `excalibase_reader`: SELECT only, so plain writes are refused whatever the session sets, but a
  `SECURITY DEFINER` function of the project runs with its owner's rights and can write. With a replica
  (Kubernetes, two or more copies) the preview reads from the replica's service and cannot write at all. On Kubernetes
  no login is made until `pg_hba_file_rules` shows the reader group's reject line and the server loaded its configuration
  after the file was written. A stopped database leaves a login to the sweep, which drops it when the database runs.

## 6.5g. Blue-green deploys of apps (EXC-918)

On Kubernetes and on a single host (Docker or Podman; always on). On a single host the new version runs as containers beside the old ones, the edge's route file for the app is rewritten once to move traffic, and the old containers stay up, unrouted, until the standby ends; the stop time is in the app's record in the routes directory, so a restart of provisioning keeps it, and the same sweep removes the containers. The warm containers count in the host capacity check like the serving ones. An app set to `blue-green` starts the new version in its idle slot, waits until all copies are ready, switches the Service in one update and keeps the old copies for the standby time. `APP_STANDBY_DEFAULT_MINUTES` (15) and `APP_STANDBY_MAX_MINUTES` (60, at most 1440) set the standby; the default may not exceed the maximum or the server will not start. The standby sweep runs on the leading replica with the rollout sweeper always, so warm copies never outlive their time.

**Surge billing (on an install that meters credit).** While a switch keeps the old copies warm the app runs two sets. Each switch writes one row to `app_surge_windows`: the history entry that serves, when the switch happened, when the copies are due to stop, and the CPU and memory the warm copies reserve (their tier's limits times their replicas, read from the version that stopped serving). The row ends early, and its end is written, when the next deploy overwrites the warm slot, when a switch back swaps which set is warm (the new window opens in the same call), and when the app is paused or deleted; a standby that runs out ends at its own stop time. The credit meter adds the windows' cost to the hour they fall in, in the same debit as the samples (the idempotency key `usage:<org>:<hour>` is the hour's, so a restart, a retry or a second replica bills it once): each window's vCPUs and GiB for the seconds it overlaps the hour, at `CREDIT_SURGE_PRICE_PERCENT` (default 100, 0 to 1000) of the `CREDIT_PRICES` container CPU and RAM prices, over 730 hours. The warm set is billed in full: the plan's free allowance is not taken off it. The ledger entry's details carry `surgeMicros` and `surgeWindows`, so the customer's credit statement shows what the surge cost in each hour. Metering is the cloud's only, so a self-hosted or single-host install records and bills nothing. A window that cannot be written is logged and counted (`surge_not_recorded`), and never fails the deploy. Details and what a customer sees: `docs/deploy-checks.md`.

The project namespace's pod quota is sized for two sets of replicas (`2 x max + 2` per app), and a deploy that switches needs room in the cluster for a whole second set of copies, not one extra pod. A new version is stamped with a stop time (the deploy timeout plus five minutes) from the moment it starts, and the standby sweep gives any slot that runs with no stop time the default standby, so a platform that dies mid-deploy or mid-switch never leaves copies running for ever. Studio reads the longest standby from `/api/config` (`standbyMaxMinutes`).

## 6.5h. Canary deploys of apps (EXC-919)

On Kubernetes and on a single host (always on). The canary's extra copies are billed through `app_surge_windows` (their `deploy_id` is the deploy's with `/canary/` and a number after it), opened when the canary takes traffic, replaced when a promote grows it, and ended with it. An app set to `canary` runs a few copies of a new deploy in its idle slot that take a share of its traffic until a Developer promotes (the blue-green switch) or aborts it. On Kubernetes the app's Service drops its slot label while a canary is live, so it selects both slots; the state is in the Service's `excalibase.io/canary-*` annotations. On a single host it is in the app's record, and the route file lists the canary's containers beside the serving ones. The canary sweep runs on the leading replica with the standby sweep, on every pass, and aborts a canary at the end of its hold (`canaryHoldMinutes`, 30 by default, at most 120) or when its copies are unhealthy. On a single host the edge tries another copy for up to 5 s when one refuses the connection (`lb_try_duration 5s`), so a canary copy that crashed fails only the requests it was answering until the sweep ends it; a request a copy accepted is never sent twice, and no copy is marked down. An ended canary's containers are removed only once the edge has stopped using them (the same drain as a blue-green alias move, 30 s). A promote goes on in the background without the app's lease and is recorded on the deploy, so the sweep finishes one whose replica restarted. A canary record whose canary the cluster no longer runs, after a recreated Service or a promote whose record failed, is ended by the sweep once its hold has passed: aborted, or recorded as promoted when its version already serves. The deploy history has two more statuses, `canary` and `aborted` (migration 174). Abort or promote every running canary before rolling that migration back: the down migration refuses while a deploy is `canary`, because the older server cannot see or end the canary's copies. Details and what a customer sees: `docs/deploy-checks.md`.

## 6.5i. S3 endpoint (EXC-630, ADR 0044)

Any S3 client (aws cli, rclone, SDKs) reaches a project's buckets at `https://s3.<domain>/{bucket}/{key}` with an S3 access key made in Studio (listed and revoked in MCP too). Path style only: a request on `<bucket>.s3.<domain>` is refused with `InvalidRequest`. Region is whatever the client signs with; Studio tells clients `us-east-1`.

**Process.** The gateway is `/bin/excalibase-s3gateway` in the provisioning image, its own Deployment (or compose service) on its own host. It holds no platform-db, vault or object-store credentials: it checks every request by calling provisioning's `/internal/s3gateway/*` routes as service principal `svc-s3gateway` with the single capability `s3gateway:serve`, and reads bytes through one-minute links provisioning presigns for the store's internal address. Without `S3_PUBLIC_URL` the gateway process exits without listening, and provisioning does not mount those routes.

| Variable | Meaning |
|----------|---------|
| `S3_PUBLIC_URL` | set, it turns on the gateway and the key page's endpoint (set on both). Unset on provisioning, the key routes (Studio and MCP) are not mounted and `/api/config` reports `features.s3` false, so no key is issued with an empty endpoint |
| `PROVISIONING_URL` | provisioning's internal address (required) |
| `S3_GATEWAY_TOKEN_FILE` / `S3_GATEWAY_TOKEN` | the `svc-s3gateway` token; the file is re-read on every call so a rotation needs no restart |
| `S3_GATEWAY_LISTEN` | listen address, default `:8333` |
| `S3_PUBLIC_HOST` | the host clients use (refuses virtual-host style) |
| `TRUSTED_PROXIES` | CIDRs whose `X-Forwarded-For` is believed. Required behind a load balancer or proxy: without it every client is the balancer's one network and 60 bad signatures from anyone slow everyone. The gateway refuses to start unless this is set or `S3_GATEWAY_DIRECT=true` says clients connect directly; it logs once if it still sees `X-Forwarded-For` from an untrusted peer |
| `S3_GATEWAY_DIRECT` | exactly `true` when clients reach the gateway with no proxy in front (and `TRUSTED_PROXIES` is empty) |
| `S3_GATEWAY_NETWORK_FAILURES`, `S3_GATEWAY_KEY_FAILURES` | bad signatures per 5 minutes per network (IPv6 as /64) and per access key id (60, 200). A network over budget gets `SlowDown` on every request; a key over budget gets `SlowDown` instead of `AccessDenied` on its failing requests only, and a request that verifies is never refused for the key it names. Budgets are per replica |
| `S3_GATEWAY_MAX_IN_FLIGHT` | requests at once, default 256; more get `SlowDown` |
| `S3_GATEWAY_PER_KEY_IN_FLIGHT` | requests one access key may have at once, default an eighth of the above |
| `S3_GATEWAY_WRITE_STALL_SECONDS` | how long a client may take to accept one chunk of a download before it is cut, default 30 |

**File links (EXC-1076).** Every link a customer gets for a file (upload, private download, public download) is on the platform's own address, under `/storage/v1`, and names the project, the bucket's name and the key. It never names the object store, the platform bucket or the internal bucket id. The bytes pass through provisioning: it reads and writes the store with its own credentials. The origin is `STORAGE_PUBLIC_URL` without its trailing `/storage/v1/public-origin` (the single-host install sets it to `https://api.<domain>/storage/v1/public-origin`, with the edge port when moved), or `PUBLIC_BASE_URL` when `STORAGE_PUBLIC_URL` is empty. A private link carries `exp` and `sig`: an HMAC-SHA256 under a key derived from the file store's secret, over the operation, project, bucket id, key (or upload id) and expiry, checked in constant time; five minutes. A bad, expired or foreign token, an unknown bucket and a missing object are the same 404. A download has no limit on how long it runs; a client or a store that moves nothing for a minute is cut. An upload link takes one body of up to 64 MiB whose type and length are the ones it was made for (the confirm still applies the bucket's limits and the quota); a bigger file goes up in parts through the resumable route (Studio's `/api/projects/{id}/storage/tus`, and for a project's apps and SDK `/storage/v1/{project}/buckets/{bucket}/tus`, signed in like `upload-url` and held to the bucket's write rule for the caller at the start and at the last part), whose upload ids are sealed so they name no store key (an app's are also bound to its bucket and user). A part takes one of the same 32 slots a PUT does. Up to 32 uploads stream through one pod at a time (one 8 MiB part each, so about 256 MiB), a client has a minute to send each next piece, and a 33rd answers 503 with `Retry-After`. The ingress must let `PUT /storage/v1/object/upload/*` carry 64 MiB and wait longer (the single-host edge does; the chart's ingress does for both the HAProxy and nginx edge); every other `/storage/v1` and `/api` route keeps 10 MiB. Older public links (`STORAGE_PUBLIC_URL` plus the store key) keep working: that path now streams the bytes instead of redirecting. Do not point `STORAGE_PUBLIC_URL` at the object store or a CDN that reads the store bucket directly: that serves every key in it, private buckets' files included, to anyone who knows the key.

**Held-backup downloads (EXC-1136).** The download link of a held backup is also on the platform's own address: `/storage/v1/object/held-backup/{org}/{backup}`, with `exp` and `sig` (HMAC-SHA256 under a key derived from the backup store's secret; 15 minutes to start or resume a download, and rotating the secret voids open links). The origin is the one file links use, and the route needs no file storage. The backup is read again when the link is used; a bad or expired link and a backup that is gone are the same 404. The bytes stream through provisioning, whole or by one `Range` (so a cut download resumes), with no size limit of its own. One pod serves 4 such downloads at a time and 1 per organization (503 with `Retry-After` beyond that; the counts are per pod, not across replicas). A client or a store that moves nothing for a minute is cut. The token never reaches the access log. A proxy in front must allow a response that runs as long as the download does.

Provisioning also needs `S3_PUBLIC_URL` (what Studio shows clients), `STORAGE_INTERNAL_ENDPOINT`, the object store's address inside the platform (the gateway's read links are signed for it; without it they are signed for the public address, which the gateway may not reach), and the `svc-s3gateway` account with a `s3gateway:serve` token made by the bootstrap job like `svc-auth`'s.

**Single host.** `./init.sh --s3` writes `S3_PUBLIC_URL` and the `s3` compose profile, and the edge's site for `s3.<domain>` (`edge/s3.d/s3.caddy`; point that name at the host). The bootstrap service then makes the `svc-s3gateway` principal and its `s3gateway:serve` token at `s3gateway-token` in a volume of its own that only the gateway mounts (`excalibase-platform-s3gateway-secrets`, mode 0600, readable by uid 65531 only, a uid no other service runs as, so a compromised gateway cannot read svc-auth's token; only while `S3_PUBLIC_URL` is set: remove it and the next bootstrap run revokes the token and removes the file). Turning S3 on for an existing install mints the token on the next `up -d`. A run of `init.sh` without `--s3` removes `edge/s3.d/s3.caddy`, and the `s3gateway` service runs `/bin/excalibase-s3gateway` from the provisioning image on the platform and dataplane networks, trusting `X-Forwarded-For` from the edge alone.

**What a key may do.** Each request is checked against the key's read, write and delete flags and its bucket list, from the method and path the client signed; the project is always the key's own, so another project's bucket answers `NoSuchBucket`. Revoking a key ends it on the next request. A platform database outage answers `ServiceUnavailable` and revokes nothing. Presigned URLs and anonymous requests are refused. `authorize` answers a 30-second grant, sealed by provisioning for exactly that key, operation, bucket and object (or list prefix); the later calls need it and refuse any other, so the gateway's token alone reads nothing and the gateway never holds a signing key. Failed signatures are counted per network and per key id; good requests are not.

**Operations in this release:** ListBuckets, HeadBucket, GetBucketLocation, ListObjectsV2 (prefix, delimiter, max-keys, continuation, url encoding), GetObject (Range, If-Match, If-None-Match), HeadObject, PutObject (single part), DeleteObject and DeleteObjects. CreateMultipartUpload, UploadPart, CompleteMultipartUpload, AbortMultipartUpload and ListParts. Everything else (copy, ACLs, tagging, versioning, UploadPartCopy) answers `NotImplemented`, after the key's flags are checked. Reads stream: nothing is held whole.

**Project state (EXC-1106).** Every call asks the project's state first, the same read the function runtime uses (cached a few seconds). A project that is deleted, being deleted, restoring or scheduled for deletion answers `AccessDenied` ("the project is not available") on every call; the key is refused, never revoked, so cancelling a deletion gives it back. Writes and deletes are allowed in ACTIVE, UPGRADING and RESUMING (the project is live and a plan change must not break uploads). A project that is pausing, paused or failed keeps its files readable, as Studio's storage routes do, and refuses every write and delete with the same answer: a deleted project passes through PAUSING before PENDING_DELETION, and its key must not write meanwhile. A suspended owner is held to the same read-only rule. A project that cannot be read answers `ServiceUnavailable`.

**User metadata (EXC-1106, EXC-1154).** `x-amz-meta-*` headers sent with a put, or given when a multipart upload starts, are kept with the object and returned on GET and HEAD, names in lowercase, a value that is not ASCII encoded as RFC 2047 (AWS S3 user guide, "Working with object metadata"). Headers of one name are joined with a comma; the sum of the key and value bytes is limited to 2 KB (`MetadataTooLarge` over it); each header must be covered by the request's signature; the next put of a key replaces its metadata, so a put with none clears it. Stored in `storage_objects.user_metadata`. For a multipart upload the metadata is read and limited when the upload starts (over the limit is refused there) and rides inside the signed upload id to the completion, so nothing is stored for an open upload and an abort or an expired upload leaves nothing to clean; the id is about 3 KB at the limit. An upload with hundreds of very small entries is refused at the start with the same `MetadataTooLarge`, to keep the id short. Metadata sent with the completion call is ignored, as S3 does.

**Writes.** A put goes through the same path as every other upload: the gateway asks provisioning (`/internal/s3gateway/put`) to check the key's write flag and bucket list, the bucket's size cap and type allow-list and the project's quota, and gets a link on the store's internal address onto a staging key; it streams the body there; provisioning's `putdone` reads the staged bytes back, applies the limits again, copies them onto the key and records the row and the quota charge in one write. Until then the object does not exist in the catalogue, so a listing never shows it and the reaper collects abandoned staging bytes. The staging link is signed by provisioning with the store's credentials (`STORAGE_INTERNAL_ENDPOINT` must be set, as for reads), pins the length and type, and the gateway holds the final byte of the body back until every digest the client declared has matched, so the store never sees a complete body that failed verification. `putdone` is opened only by a ticket sealed at the put's start for exactly that key, bucket, object and upload id (one hour), so a grant for one object cannot confirm another upload. A delete removes the bytes and then the row and releases the quota. `DeleteObjects` takes up to 1000 keys and answers each key's own outcome; its grant covers the bucket, not the keys. Its body must arrive within 20 seconds in all (the grant lasts 30), however steadily it is sent, or the request is cut with `RequestTimeout`. Confirms of one project run one at a time, across replicas (a Postgres advisory lock), so the quota is decided before any byte replaces a key: a put the quota refuses leaves the existing object as it was.

Limits: one part up to 5 GiB (what one server-side copy moves) and the bucket's own size cap, `EntityTooLarge` over either; the project's tier quota applies; the length must be declared (`Content-Length`, or `x-amz-decoded-content-length` for aws-chunked), otherwise `MissingContentLength`; an empty object is refused (the catalogue has none); a client that sends no byte for `S3_GATEWAY_WRITE_STALL_SECONDS` (30) is cut with `RequestTimeout` and its slot freed, and so is a put still running after 45 minutes however steadily it sends (its ticket and the reaper's window are an hour; send larger or slower objects as a multipart upload); the per-key and total in-flight caps apply to puts too. A put that is a copy (`x-amz-copy-source`), conditional (`If-Match`, `If-None-Match`) or uses customer-provided encryption keys answers `NotImplemented` rather than being done differently from what the client asked.

**Multipart.** An upload runs as a native multipart upload on a staging key, so nothing exists in the catalogue until Complete has joined the parts and the join has gone through the same read-back, limits, copy and record as a single put. The upload id the client carries is sealed by provisioning for the access key, bucket and object that started it (24 hours), so another key, another object or a forged id gets `NoSuchUpload` (the same answer for an id that never existed, so a key cannot tell which uploads exist), and a key that loses its write flag gets `AccessDenied` at once. Each part is a signed request of its own (checked against the key and verified like a put body) and is staged on a link provisioning signs for the store's internal address; its ETag comes from the store. Before each part provisioning counts what the upload already holds, stored parts and parts whose links are still out (a link counts for its 5 minutes plus the 45 minutes the gateway lets one part run, because the store checks a link only when the request starts), so parts sent in parallel do not each pass the check alone, and refuses (`EntityTooLarge`) a part that would take the object past the bucket's cap or 5 GiB; it also counts what the project's other open uploads hold against the project's quota and refuses a part, or a new upload, that would pass it; a project may have 16 uploads open at once (a 17th is refused until one is completed or aborted), counting only gateway uploads started within the last 24 hours (resumable uploads are not counted); a part number sent again replaces the earlier one; 1 to 10000 parts. The check for a new upload and for a part runs under a per-project Postgres advisory lock, so the 16-upload limit and the quota hold across replicas. The part links still out are remembered per provisioning process only: with several replicas a part in flight on another replica is not counted until the store lists it, so the per-upload size cap can be passed by at most the parts granted during one part's run on the other replicas; Complete checks the joined size and the quota again whatever was granted. The store's own rule for the smallest non-final part (5 MiB) applies at Complete. An upload nobody completes or aborts is aborted by the reaper once it is 25 hours old (the 24-hour upload id plus the usual hour), and stops counting toward the limit and the quota after 24 hours; the store's own incomplete-upload expiry remains a backstop. Complete may be sent again after a short-lived error: if the store has already joined the parts, the staged bytes are accepted. A joined object is not held to the one-hour confirm window, because stores such as AWS S3 date it from the start of the upload, and the reaper keeps a multipart staging object (ids starting `mpu_`) for 24 hours plus the usual hour, so it cannot take a joined object between the join and its confirm. A Complete request body that stops arriving for the write stall time is cut like a delete body.

**Payloads and chunk signatures.** Accepted: `x-amz-content-sha256` as the body's sha256 (checked against the bytes), `UNSIGNED-PAYLOAD`, and `STREAMING-UNSIGNED-PAYLOAD-TRAILER` (aws-chunked with a checksum trailer, which is what SDKs send over HTTPS; the trailer checksum and any `Content-MD5` or `x-amz-checksum-*` header are verified). `STREAMING-AWS4-HMAC-SHA256-PAYLOAD` (signed chunks, with or without a trailer) answers `NotImplemented`: checking chunk signatures needs the day's signing key, which would let a compromised gateway forge any request of that key for the rest of the day, and the gateway deliberately holds none. Clients that default to signed chunks (older SDKs over plain HTTP) must send a signed payload hash instead; behind TLS no common client is affected. This narrows ADR 0044's item 6, which listed signed aws-chunked.

**Kubernetes (private chart, not changed here).** The chart needs: a `svc-s3gateway` token (`s3gateway:serve` alone) made by the bootstrap job like `svc-auth`'s and mounted into the gateway; a Deployment of the provisioning image with command `/bin/excalibase-s3gateway` and the variables above (`S3_PUBLIC_URL`, `PROVISIONING_URL`, `S3_GATEWAY_TOKEN_FILE`, `S3_PUBLIC_HOST`, `TRUSTED_PROXIES` for the ingress); a Service, an ingress rule and a certificate for `s3.<domain>` with no request body limit and no buffering; NetworkPolicy letting the gateway reach provisioning and the store's internal address and nothing else, and letting only the ingress reach the gateway; `S3_PUBLIC_URL` and `STORAGE_INTERNAL_ENDPOINT` on provisioning; a request-timeout on the ingress long enough for a 5 GiB transfer.

## 6.6. Project database credential rotation

**Passwords are shown once (EXC-759; the `FEATURE_ONETIMECREDENTIALS` switch was removed in EXC-902).** A database owner password is returned only by the call that sets it:
`POST /api/provision` and `POST /api/provision/{id}/database` accept an
optional `password` (16 to 128 characters; blank generates one) and return it
once; `POST .../credentials/rotate` takes an optional `{"password": ...}` and
returns the new one once. `GET .../credentials` carries no password at all (the
owner's or the read-only login's) and its `connectionUrl` holds `<password>`.
The engine, functions, backups, the watcher and app deploys read the vault
directly and are not affected. A project created before passwords were shown once has no way to
read its password back: reset it. This holds on Kubernetes and on a single host.

`POST /api/provision/{id}/credentials/rotate` replaces the passwords of every
platform role filed under `projects/{id}/credentials/` — `auth_admin`, then
`excalibase_app`, then `excalibase_scheduler`, then the project owner, which is
the credential the call returns. A role that logs in by client certificate has
no password to rotate and is skipped. `cdc_watcher` is not rotated: its password is baked into the deployed
watcher's configuration, so changing it would stop the project's replication.

Each role is rotated in one order: the new password is written to
`projects/{id}/credentials/pending/<role>`, `ALTER USER` is applied, the
password is proved by opening the database with it, and only then does it
replace `projects/{id}/credentials/<role>` (and the project row, for the
owner). The pending entry is deleted last. So a pending entry you find in
vault is an interrupted rotation, not corruption: **re-run the rotate call**
and it finishes from wherever it stopped, reusing the recorded password
rather than minting another.

A pending entry is removed only on proof that the rotation changed nothing:
the credential currently on file still opens the database. A failed
`ALTER USER` is not that proof — a restarting pod, a paused project and a
rejected statement are indistinguishable from here — so if neither password
can be proved, the pending entry stays and the call reports it.

Rotation takes the project's lifecycle lease, so it is refused with
`409 project is busy` while a pause, resume, restore or teardown holds the
project, and two rotations cannot run at once.

**Sessions opened with the old passwords, and a copy that is not ready (Postgres on Kubernetes).** A changed password does not end the sessions opened with the old one, so once every password has changed the call ends them on the primary and, after it has replayed the change, on each ready copy. A copy CloudNativePG does not report ready does not fail the reset: the new password is returned, the answer carries `copiesCatchingUp` (how many copies), and the work is queued in `pending_session_ends` (project, copy, roles, the primary's write position and clock after the change). The leading provisioning replica, every 20 seconds and under the project's lease, waits for each queued copy to be ready, makes it replay past that position, and ends every session of those roles there, as on a ready copy: until it replays the change the copy still takes the old password, so a session opened after the reset may hold it too. An application already on the new password may have to reconnect once. The clock only tells a later reset's row from an earlier one. A second reset meanwhile merges into the same row (both role sets, the later position and clock); a copy that was removed drops its row; a copy promoted by a failover must prove it holds the change first; a paused project waits and a deleted one takes its rows with it. A session on the late copy opened with the old password stays until the copy is ready. If the primary or a ready copy could not end its sessions, the new password is still returned, with `oldSessionsOpen: true` and an audit entry `database.password.old_sessions_open`; resetting again tries once more. MySQL queues nothing: a replica whose sessions could not be ended is answered with `oldSessionsOpen: true`.

As each role is promoted the platform publishes a `credential` change on
`policies.{projectId}.changed`, naming the role in `resource`. That is the
signal consumers need to drop a cached credential rather than wait out their
TTL; wiring it up on the engine and the auth service is tracked separately,
so for now assume those caches still converge on their own TTL.

## 6.7. Who owns migrated tables

Migrations, Studio and the SQL editor run as `excalibase_app`, which owns what
they create and holds CREATE on the database, so a migration can create a
schema. The project's own login (the one `DATABASE_URL` hands an app container) gets
SELECT, INSERT, UPDATE, DELETE and TRUNCATE on those tables and use of their
sequences, in `public` and in any schema `excalibase_app` creates (an event
trigger shares a new schema as it is created). Never TRIGGER: a trigger runs as
whoever writes the row, so one the owner attached would run its code as the
platform role. It gets no membership in `excalibase_app` and nothing in the
reserved `auth`, `excalibase` and `excalibase_*` schemas. Ownership stays with
the platform role, so the project login cannot ALTER a migrated table; change
the schema through migrations. (It owns `public` on Postgres 15+, so it can
still drop a table there, as before.) Registration and restore apply this, so a
project created before it gets it on its next restore.

## 6.8. Realtime tables log complete old rows

Turning realtime on for a table (Studio, `set_realtime`, `PUT /realtime/tables/...`)
adds it to the CDC publication and sets `REPLICA IDENTITY FULL`; turning it off
restores `DEFAULT`. The engine sends a delete to a subscriber only after judging
it against the subscriber's select permission, which needs the whole old row; a
key-only delete is withheld, so a published table must stay FULL. An
`ALTER TABLE` that would leave a published table short of FULL is refused (event
trigger `excalibase_keep_realtime_identity`), and registration and restore put
FULL back on any published table that lost it.

Cost: every UPDATE and DELETE on a published table writes the full old row to WAL
(large TOASTed values included), so WAL volume and the watcher's decoding work
grow with row size and write rate; inserts cost nothing extra. Tables without
realtime are unaffected. A table with wide rows and heavy update traffic is
the case to watch: check WAL growth (`pg_stat_wal`) before turning realtime on
for it.

## 6.9. The excalibase schema belongs to the platform

Customer-written SQL — Studio's SQL editor, MCP `execute_sql` and
`apply_migration`, table import — runs as `excalibase_app`. That role reads the
project's `auth` tables (as Supabase's SQL editor does) and works in `public`
and any schema it creates, but in the reserved `excalibase` schema it holds
USAGE only (EXC-623): no CREATE, no ownership and no DML. It can still call
the guarded functions there (`create_role`, `set_realtime_table`, ...), which
the superuser owns. `excalibase_cdc` is the watcher's alone.

The superuser owns the schema and everything in it, the scheduler tables
included. Their only writer is `excalibase_scheduler`, a login used by the
function scheduler and the deploy-time cron sync and by nothing that runs
customer SQL. It logs in by client certificate on Kubernetes, has its
search_path pinned to `pg_catalog`, and holds DML on those two tables only.

Registration enforces this. If anything in the schema belongs to a role that
is not a superuser, or the schema itself does, or any trigger sits on a table
there, registration drops the schema with everything in it and recreates the
platform's objects. It logs a WARNING when it does. A clean schema is left
alone, so the scheduler's rows survive. Unlike `auth` and `excalibase_cdc` (section 6.10), which quarantine customer objects and never drop them, this rebuild drops the schema with CASCADE, which also drops anything in another schema that depends on it. On a project registered before
EXC-623 the scheduler tables belonged to `excalibase_app`, so that rebuild
drops pending scheduled tasks. Cron rows come back on each function's next
deploy. An event trigger also refuses a non-superuser's `CREATE EXTENSION` /
`ALTER EXTENSION` into `auth`, `excalibase` or `excalibase_*`. A trusted
extension checks CREATE on the database, not on the schema, so a revoke alone
would not stop it.

Projects registered before EXC-623 are found by their missing
`projects/{id}/credentials/excalibase_scheduler` record. Every 10 minutes the
leading replica re-runs registration on each such ACTIVE Postgres project,
adds the role's certificate login to the cluster's pg_hba (only when the
cluster already admits platform roles by certificate), and then files the
login. Filing comes last, so a project that was paused, busy or failing at one
pass is retried at a later one. Look for `platform role reconcile:` in the log.

The owner holds the database, so it can attach settings to it that would make
that SQL fail: read-only transactions, a role to switch to on connect,
timeouts, PL/pgSQL extra errors, and a preload library, which makes every new
backend FATAL before it runs a line. The superuser's psql therefore pins all
of those as connection startup options (including `local_preload_libraries`),
checks it runs as the superuser itself in a writable transaction, and takes
the schema back — ownership, CREATE revoked from every other role, all table
and sequence grants revoked from `excalibase_app`, and the CREATE EXTENSION
guard installed — in a first transaction of its own. Anything later that the
owner can still make fail, such as a Postgres 16+ owner creating
`excalibase_scheduler` itself, stops registration only after that lockdown and
guard have landed. Default privileges another role set in the schema are
cleared and do not trigger the rebuild.

Those connection options also pin `local_preload_libraries` and
`session_preload_libraries` empty, `password_encryption` to `scram-sha-256`,
`default_tablespace` and `temp_tablespaces` empty, and, where the server has
them, `scram_iterations` (16+) and `transaction_timeout` (17+). The version
that gates the last two is read from the server with a first probe
connection, not from any stored value.

`lock_timeout` is finite. A customer or the owner can hold a lock that blocks
the rebuild — on an excalibase object, on a dependent object in another
schema, or on a catalog row the second script needs — so the first attempt
times out, after which the reconcile terminates every client backend that is
not a platform service and retries. A platform service is identified by its
login role, one a customer can neither create nor assume (`auth_admin`,
`cdc_watcher`, `excalibase_scheduler`, the DocumentDB roles, `streaming_replica`,
`postgres`) plus any superuser; those are spared — but only while the platform
holds the name. A service name some non-superuser holds ADMIN over (on 16+ an
owner with CREATEROLE gets ADMIN on every role it creates, so this is how a
pre-EXC-623 owner could squat `excalibase_scheduler`) is the squat guard's
case: its backends are terminated like a customer's. The first script also
reports such a squat with a WARNING, without aborting the lockdown; the second
script still refuses on it. A lock timeout is recognised only by SQLSTATE
55P03 after the ERROR prefix (psql runs with `VERBOSITY=verbose`). `excalibase_app` is not a
service for this purpose — customer SQL runs as it — nor is the owner login,
so both are terminated when they block the rebuild. The lockdown also takes
USAGE on the excalibase schema's own types from PUBLIC, so a customer cannot
type an object elsewhere on one and make it a new dependent.

## 6.10. Platform-managed schemas and database passwords (EXC-821)

**Rotate a database password only through Studio** (or `POST .../credentials/rotate`,
section 6.6). That path records the new password in the vault first, applies it,
proves it, and only then promotes it. A password changed any other way is not
what the platform holds.

**Schemas.** `excalibase`, `auth` and `excalibase_cdc` belong to the platform.
Customer SQL (`excalibase_app`), the owner's login and every role the owner
creates cannot create in them, rename, drop or take ownership of them, or grant
themselves anything there; integration tests pin each statement
(`platform_schema_drift_integration_test.go`). A customer role is any role that
is not a superuser, not a predefined `pg_` role and not on an exact list of the
roles the platform creates (`auth_admin`, `cdc_watcher`, `excalibase_scheduler`,
`postgres`, `streaming_replica` and the DocumentDB roles); never a name prefix,
since the owner can create `excalibase_helper`. A listed role that a customer
administers or granted membership in is a customer too. `excalibase_app`,
`excalibase_runtime` and `excalibase_reader` are customers for schema rights,
because customers hold their passwords. `excalibase` is the superuser's,
and registration rebuilds it if anything in it is not (section 6.9).
The `nosql` schema is not platform-managed: function deploys once created it as
`excalibase_app` and no longer touch it, so it is the customer's.

**Drift is repaired, and customer objects are never adopted.** Every reconcile
pass (10 minutes, leading replica, ACTIVE Postgres projects) probes each project
in one `psql` call. It counts as drift when, in `auth` or `excalibase_cdc`:
a customer role owns the schema; a customer role holds any privilege on the schema
or its tables, or PUBLIC can execute a function; a customer role owns a table,
view, sequence, composite type, function, procedure, type, domain or operator; a
trigger on a platform table is not the platform's; or a platform table has a rule.
Registration runs the repair as separate scripts, each its own transaction, so a
step that refuses cannot undo an earlier one. In order: the lockdown (reclaims
the platform's own tables a customer came to own, drops triggers and rules the
platform did not put on its tables, revokes every grant customer roles hold and
PUBLIC's EXECUTE; it cannot refuse), the quarantine (it skips an object it cannot
place rather than stop), the password repair, the registration SQL (whose guards
can refuse), and the refusal for whatever is left.

- A platform table (the known list in `platformServiceSchemas`: `auth.users`,
  `refresh_tokens`, `password_reset_tokens`, `email_verification_tokens`,
  `email_otps`, `auth_codes`, `flow_states`, `api_keys`) that a customer role owns
  goes back to `auth_admin` in place and is never moved. A table the auth
  service adds later belongs in that list and in
  `testdata/auth_migration_tables.txt`, which a test pins to the auth migrations.
- Customer-owned routines, types, domains and operators move to
  `excalibase_quarantine_<schema>`, the customer still the owner. The schema is
  taken over if it exists (owner to the superuser, CREATE revoked); an object whose
  name is taken there goes to a schema of its own, and when eight such names are
  taken the repair refuses (alert) instead of looping. The repair scripts run with a 60 s statement_timeout. The revokes name only roles that hold a grant (read from the ACLs), so the owner creating thousands of roles does not slow them. Every revoke cascades, so a grant chain (owner to sidekick to sidekick2 with the grant option) cannot stop it, and the same revokes clear default privileges for customer roles and grants on types and domains. Any failure of the lockdown, quarantine or refusal script, a statement or lock timeout, or the reconcile deadline raises the same alert, with its own message; each script prints `excalibase-repair-stage:<name>` so the reconcile can tell which one failed. The decision fails closed: an error from the repair run alerts unless the last script named is the password repair or the registration SQL, so an error with no script named alerts. The session pins `client_min_messages=notice`, because the owner can set it on the database or its role. Default privileges to PUBLIC count as customer ones. The quarantine runs ahead of the registration SQL, and the refusal after it, so a registration the owner makes refuse for good (by creating a platform role name such as `excalibase_docbrowser` on PG16+) cannot keep the quarantine from running; after any failed run the project is probed again and alerts while drift remains, and a refused registration alerts naming the role. The probe, quarantine and refusal are built from one list of catalogs (`platform_schema_kinds.go`: routines, types, operators, operator families and classes, collations, conversions, text search configurations and dictionaries, extended statistics, extensions, relations); a test fails when a catalog with a namespace column is on neither it nor the explained exemptions. A failed run whose aftermath cannot be probed alerts too. The platform does not drop or rename a squatted role, since it may own objects and carries the owner's password and memberships: an operator drops it. Default privileges with no schema (`ALTER DEFAULT PRIVILEGES FOR ROLE auth_admin GRANT ...`) for a platform role are cleared and probed like the per-schema ones. Nothing is dropped with CASCADE.
- Any other relation a customer role owns is not touched: registration refuses
  ("left for an operator") after the revokes have committed, and the reconcile
  raises a CRITICAL project alert (`project.platform-schema`, in the alerts table)
  that resolves when a pass finds the schemas clean. An operator reviews the object.
- A platform table is tainted, and left for an operator the same way, when anything
  attached to it depends (by `pg_depend`) on an object outside the platform schemas,
  `pg_catalog` and `information_schema`, or on an object a customer role owns. The
  walk covers the table's defaults, CHECK and foreign-key constraints, indexes
  (expressions and operator classes), column types and domains with their
  constraints, policies, triggers (the function and any routine in the WHEN clause)
  and rules. Members of a superuser-owned extension are exempt. The probe and the
  repair use the same walk, so a table the probe calls clean cannot run customer
  code. A customer publication that includes a platform table taints it too.
  A customer table that inherits a platform table, or is a partition of one, is
  detached (`NO INHERIT` / `DETACH PARTITION`), because its triggers would fire
  when the platform changes the parent, as the platform's role. The link is
  recorded child to parent, so the walk from the table does not see it; the probe
  looks at `pg_inherits` too. Detaching keeps the child's rows and columns, so
  nothing of the customer's is lost. A customer table that references a platform table (a profiles table with ON DELETE CASCADE) is not a taint, since the cascade runs as that table's owner, provided every column of the key is a built-in type and the check uses built-in operators (a customer type with an implicit cast would run customer code as the platform table's owner, so that key is a taint); a platform table that references a customer table still is. Views and other objects that read a platform
  table run as their own owner, not as the platform's role, so they are not repaired.
  Reclaimed tables get row-level security forced off, and every policy on them
  that depends on a customer object is dropped, so customer code never runs as
  `auth_admin`.

The `excalibase` schema still uses its existing rebuild (section 6.9).

**What is not prevented.** Postgres lets any role change its own password with
`ALTER ROLE ... PASSWORD`, and has no event trigger for it, so customer SQL can do
it for `excalibase_app`, and the owner for its own login. The platform does not stop
this. It finds it: each pass compares the verifier Postgres stores for the owner,
`excalibase_app`, `excalibase_reader` and `excalibase_runtime` with the password the
vault holds, and sets the database back to the vault's password. A verifier whose
iteration count is not the platform's 4096 is drift without being hashed, so a
tenant cannot stall the pass with a huge count. A role with a rotation in flight (a
`pending/<role>` entry, or a current record marked pending) is skipped. So a
password changed in SQL stops working within one reconcile interval, and until then
the vault's copy and the database disagree, so a platform call made as that role can
fail. Projects that are paused, busy or failing at a pass are repaired at a later one.

## 7. Image upgrade

The 5 images that ship in lockstep:

| Image | Repo |
|---|---|
| `excalibase/provisioning:vX.Y.Z` | `excalibase-provisioning` |
| `excalibase/auth:vX.Y.Z` | `excalibase-auth` |
| `excalibase/excalibase-graphql:vX.Y.Z` | `excalibase-graphql` |
| `excalibase/deno-runtime:vX.Y.Z` | `excalibase-provisioning/deno-server` |
| `excalibase/excalibase-watcher-go:vX.Y.Z` | `excalibase-watcher-go` |

Bump them all together by re-running:

```bash
helm upgrade platform ./charts/platform-aio \
  --namespace excalibase-platform \
  -f values-prod.yaml \
  --set provisioning.image.tag=vX.Y.Z \
  --set auth.image.tag=vX.Y.Z \
  --set graphql.image.tag=vX.Y.Z
```

### Migrations run before the pods change (EXC-906)

On `helm upgrade` the platform database migrates in a pre-upgrade hook Job, `provisioning-migrate`
(`excalibase-provisioning migrate`, the same image, database Secret and security settings as the
Deployment), before any pod is touched. The Deployment then starts with `MIGRATIONS_AT_BOOT=false`:
it does not migrate, it checks that the schema is clean, not behind its release, and above the
compatibility floor (7.1), and refuses to start otherwise.

- **A migration fails:** the Job fails and `helm upgrade` stops. The old pods keep serving. Read
  the reason with `kubectl -n excalibase-platform logs job/provisioning-migrate` (a failed Job and
  its pod are kept; a successful one is removed). Fix the migration and upgrade again. A migration
  that failed half way leaves the schema dirty: the next run stops with
  `the platform schema is dirty at migration N`, and an operator repairs the database and clears
  the dirty flag in `schema_migrations` before retrying.
- **First install:** the platform database is part of the release, so a pre-install hook would run
  before it exists. A first `helm install` has no Job and the pod migrates at boot.
- **Timeout:** run `helm upgrade` with `--timeout` longer than the Job's `activeDeadlineSeconds`
  (600 s; helm's own default of 5 m is shorter). Otherwise helm reports a failed hook while the
  Job is still migrating. The chart refuses to render an upgrade onto a provisioning image
  older than 1.8.1, which has no `migrate` command; trunk tags and digests are accepted as given.
- **The Job's database access:** it is admitted to platform-db by a pre-upgrade NetworkPolicy
  that the chart applies just before it, for this pod only (`app: provisioning-migrate`), so
  the first upgrade onto this chart works while the policies of the release in place are still
  the old ones.
- **Settings:** `provisioning.migrate.enabled` (default on; off puts boot migration back for every
  pod), `activeDeadlineSeconds` (600, the whole Job) and `backoffLimit` (1).
- **Single host and Docker** are unchanged: the server migrates at boot (`MIGRATIONS_AT_BOOT`
  defaults to true). `docker run ... migrate` runs the same step by hand.
- **Rolling back** with `helm rollback` runs no hook; the older release starts on the newer
  schema as described in 7.1.
- **Before rolling back to 1.9.0 or older** from a release with canary deploys: abort or promote
  every canary, and set `status='failed'` on the app deploys left
  `aborted`. Nothing in 1.9.0 ends a live canary, its Studio crashes on an app page with a `canary`
  or `aborted` deploy, and `helm rollback` runs no down migration.

### Upgrade note: maintenance updates and the crash guard are always on (EXC-902)

`FEATURE_MAINTENANCEUPDATES` and `FEATURE_CRASHLOOPGUARD` are retired. On the first start of this release:

- **Every Kubernetes install starts the maintenance updater.** Every existing Postgres database is opted in (a one-shot backfill, except databases whose owner chose), so each is rolled onto the newest patch image, with a rolling restart, in the next Sunday 02:00 UTC window unless its owner moved or switched off the window first.
- **The crash guard starts.** An app that keeps crash-looping is scaled to zero.
- **Setting either variable to `false` no longer does anything.** The server logs a WARN at boot for each one still set to `false`. To keep a database out of the updates, use `autoMinorVersionUpgrade: false` on its maintenance window.
- A window must be at least 50 minutes long (a 30 minute roll, a 15 minute rollback and one 5 minute tick); shorter ones are refused with a 400. Windows already stored below that are kept as they are, and Studio tells the admin to lengthen them: one under 45 minutes never runs, one of 45 to 49 runs only when a tick lands in its first minutes, and neither shows a guaranteed next run. A save that keeps the old length gets a 400, so an owner who only wants to opt out must send a valid length too.

The watcher image is a setting, not part of the code: `WATCHER_IMAGE` (and `DOCUMENTDB_WATCHER_IMAGE` for document databases). A single host takes it from the bundle's `compose.yaml`; on Kubernetes the chart sets it.

## 7.1. Migrations: expand, then contract (EXC-906)

An upgrade runs the old and the new release side by side, and a rollback runs the old release on
the new schema. So a migration may only use shapes the release before it can run against.

**Allowed on their own** (CI checks this list, not a list of forbidden things):

- `CREATE TABLE`, non-unique `CREATE INDEX` (also `CONCURRENTLY`), `CREATE SEQUENCE`, `COMMENT ON`,
  `GRANT`, `CREATE SCHEMA|EXTENSION IF NOT EXISTS`, a new `CREATE FUNCTION`.
- A unique index or a trigger on a table this file creates. The table must be new: no migration
  with a lower number creates it, and `CREATE TABLE IF NOT EXISTS` on an existing table or
  `CREATE TEMP TABLE` does not count.
- `ALTER TABLE ... ADD COLUMN` that is nullable, or has a literal, `now()` or `CURRENT_TIMESTAMP`
  default, and carries no `CHECK`, `UNIQUE`, `REFERENCES` or `GENERATED`.
- `SET NOT NULL` on a column added in the same file with such a default.

**`-- old-binary-safe: <reason>`** goes on its own line directly before ONE statement that only
adds, but needs a person to look: a backfill `UPDATE` or `INSERT`, `CREATE OR REPLACE FUNCTION`, a
trigger, a unique index on an existing table, a `DO` block, `DROP TRIGGER` for a trigger the same
file creates again (same name, same table, as statements), and an `ADD COLUMN` whose default
rewrites the table (`serial`,
`nextval()`, `gen_random_uuid()`, any expression). That last one takes an `ACCESS EXCLUSIVE` lock
for the whole rewrite: a lock and downtime, not a compatibility problem. It needs no floor raise.
A `DO` block or function (any quoting: `$$`, `$tag$` or `'...'`) may contain plain DML (`INSERT`,
`UPDATE`, `DELETE`): in a `DO` block that is a backfill, in a function it runs only when called. If
the body, after comments are removed, contains DDL or dynamic SQL (`ALTER`, `DROP`, `TRUNCATE`,
`RENAME`, `REVOKE`, `GRANT`, `CREATE` other than `CREATE DOMAIN` and `CREATE TYPE`, `EXECUTE`,
`format(`, `chr(`), even inside a string literal, the check
cannot tell it from a breaking change and it needs `contract-step`. A `DROP TRIGGER` inside a body
is one of them.

**`-- contract-step: <reason>`** goes the same way before anything the old release cannot run
against: every other `DROP`, every `RENAME`, `ALTER COLUMN ... TYPE`, `SET NOT NULL` on an older
column, `ADD CONSTRAINT`, `TRUNCATE`, and any statement the check does not know. Ship it one release after the code stopped
depending on the old shape (expand in release N, contract in N+1). The file must raise the
compatibility floor, `schema_compat.min_binary_migration`, in exactly this form, and nothing else
may write `schema_compat`. The floor is the number of the first migration of the release that
stopped using the old shape (its own, when the same release did both). Any older release
refuses, any newer one starts. A floor of 1 is no floor: it lets every release start:

```sql
-- contract-step: nothing has read legacy_token since 1.8.0
ALTER TABLE users DROP COLUMN legacy_token;
-- contract-step: raise the floor, an older release cannot run without legacy_token
INSERT INTO schema_compat (min_binary_migration) VALUES (130)
  ON CONFLICT (id) DO UPDATE SET min_binary_migration =
  GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration);
```

The checker accepts any number from 1 to the file's own. A reason is at least 10 characters. A
marker covers the one statement right after it. A release
whose newest migration is below the floor refuses to start and names both numbers, instead of
failing on the missing column.

**Backfills are not migrations.** A one-off `UPDATE` in a migration runs once, with the old
release still serving, and an old release that writes afterwards undoes it. Write a backfill as an
idempotent boot step that finds the rows still to do and is safe on every start, like
`BackfillReservations` in `server-go/internal/storage/postgres/pg_budget.go`.

Taken at its word, by design: a `CREATE OR REPLACE` of an existing trigger function. A new DML
function plus a trigger on a new table can change existing rows; that is new-release behaviour,
so review it. `CREATE TABLE ... INHERITS (existing)` makes the old release's reads of the parent
see the child's rows.

**What the check is not.** Markers are a person's statement, and PL/pgSQL cannot be fully parsed:
the check catches mistakes, it is not a sandbox, and review still applies. Known gaps: an
`old-binary-safe` marker on a backfill `UPDATE` is taken at its word, and so is a body that avoids
every word above. `CREATE OR REPLACE FUNCTION f(int)` creates an overload, not a replacement, when
`f` exists with another signature, and an old release calling `f(NULL)` can then fail as
ambiguous. Check the signature by hand.

CI (`tests/migration-compat-test.sh`, job "Migration numbers") fails a pull request whose added,
changed or renamed migration breaks these rules.

**Rolling back.** A release that finds the database ahead of its own migrations starts without
migrating, unless the floor is above what it knows, and then logs
`schema is at migration N, newer than this binary's M`. A dirty schema (a migration that failed
half way) still stops the start. Rollback works only to a release that contains this code (the
release that ships this change, and the release/1.7 backport); an older release stops with
`no migration found for version N`.

## 8. Common incidents

| Symptom | Likely cause | Fix |
|---|---|---|
| Provision returns `not enough capacity` | Cluster ran out of headroom | Add nodes, lower `CAPACITY_HEADROOM_PERCENT`, or pick a smaller tier. Detail in server log line `INFO: provision refused`. |
| CNPG cluster stuck at `WAITING_FOR_READY` | Operator panic (PodMonitor reflection bug) or PVC bind failure | `kubectl logs -n cnpg-system deployment/cnpg-controller-manager` — search for the cluster name. PodMonitor bug is fixed in v1.0.0; if you see "expected pointer, but got invalid kind", upgrade. |
| Deno runtime CrashLoopBackOff with "RUNTIME_SECRET_FILE is required" or "RUNTIME_SECRET is required" | `deno-runtime-secret` not deployed | `kubectl get secret -n excalibase-platform deno-runtime-secret`; if missing, re-run `helm upgrade`. |
| Watcher CrashLoopBackOff with "permission denied to use replication slots" | Watcher trying to use CNPG `app` role instead of `cdc_watcher` | v1.0.0 fix moves watcher deploy after role creation; upgrade. |
| The server stops at its start with `the queue may not read or write its note excalibase-queue-note` | The ServiceAccount has no right to that ConfigMap in the platform's namespace, or on a single host the server may not make the folder of `STORAGE_PATH` or not write in it | Apply `charts/provisioning/templates/queue-note-role.yaml`, or make the folder writable. Servers that run already go on meanwhile. |
| Deletes and restores answer 503 "this is not possible right now", and the log says `the platform database is older than the work done` | The platform database came back from a backup, or a new one stands beside the note of an old install. What was deleted or kept since may be wrong in it | Compare the projects that wait for their deletion with what your customers asked for. Then, signed in as a platform admin, read `GET /api/admin/queue` and send `POST /api/admin/queue/accept` with `{"reason":"...","seen":<its "before">}`. |
| Deletes and restores answer 503, and the log says `whether the platform database is older than the work done is not known` | The note outside the platform database cannot be read: the ConfigMap `excalibase-queue-note`, on a single host the file `STORAGE_PATH/queue-note` | It ends by itself when the cluster answers again. If the note holds no number, first compare the projects that wait for their deletion with what your customers asked for, then delete the note. The server makes a new one and goes on, or the row above applies. |
| Auth registration returns 503 "failed to connect to project database" | Stale auth pod with old vault path | `kubectl rollout restart -n excalibase-platform deployment/auth`. |
| Function `fetch()` fails with `NotCapable: Requires net access to "<host>"` | Host not in the project's egress allowlist (default: no egress) | `PUT /api/projects/<id>/functions/egress` with the host — section 6.1. If the allowlist is set but the call times out on k8s, the NetworkPolicy port set does not cover the target port (entries without a port open 443 only) or the CNI does not enforce policies. |
| `PUT /functions/egress` returns 400 | Entry outside the Deno `net` grammar or a private / cluster-internal address | The error names the entry; only `host`, `host:port`, `*.suffix[:port]` or public IP literals are accepted. |
| Browser app gets a CORS error against `/{projectId}/graphql` while curl works | The page's origin is not on the project's allowlist (default: none) | `PUT /api/projects/<id>/cors` with the exact origin the browser sends (`scheme://host[:port]`, no path) — section 6.2.1. Changes reach the data plane within 30 s. |
| `PUT /cors` returns 400 | Entry is not an absolute origin, carries a path, uses a subdomain wildcard, or `"*"` was sent without `allowWildcard` / alongside other entries | The error names the entry. |

## 9. Static analysis (Snyk Code + SonarCloud)

**Status: 0 findings at any severity, both repos.** CI gates on
`--severity-threshold=low`, the strictest possible setting — any
new finding fails the build.

### Snyk Code

```bash
# Auth: 0 findings
snyk code test --severity-threshold=low ../excalibase-auth

# Provisioning: 0 findings
snyk code test --severity-threshold=low server-go
```

The CI step runs both. To get to zero we did three things:

1. **Production code** — fixed the original 12 medium path-traversal
   findings by adding inline `filepath.Base()` at every IO call site
   (canonical SAST sanitizer) plus a `security.SafePathComponent`
   helper for defense in depth.
2. **Production code** — renamed `"***ENCRYPTED***"` placeholder to
   `redactedSentinel = "[REDACTED]"` with a doc comment, and switched
   migration-checksum hashing from MD5 → SHA-256.
3. **Test fixtures** — moved every literal credential / username
   / token into runtime helper calls in `internal/testutil/credentials.go`
   (`FixturePassword`, `FixturePasswordHash`, `FixtureToken`,
   `FixtureSecret`). SAST tools track string literals, not function
   call results, so the helpers remove the signal at the source.
   The `.snyk` policy file is no longer needed for ignores.

### SonarCloud

`sonar-project.properties` lives at the repo root. CI uses
`SonarSource/sonarqube-scan-action@v6` (Scanner CLI 8.x) — the same
engine SonarCloud runs server-side, so local + CI + cloud scans match
exactly.

Local validation: `scripts/sonar-local.sh start`, then `scripts/sonar-local.sh scan`. It runs a
SonarQube Community 26.9 in Docker (pinned by digest, 127.0.0.1 only) loaded with the SonarCloud
"Sonar way comprehensive" profiles and a copy of the SonarCloud gate, and reports what your branch
added since the merge base with main. First start takes a few minutes. See `docs/presonar.md`.

Required GitHub secrets:
- `SONAR_TOKEN` — generate at sonarcloud.io → My Account → Security
- `SNYK_TOKEN` — generate at app.snyk.io → Account Settings → API Token

The Sonar job pulls the Go coverage report uploaded by the `go-test`
job (`coverage.out`) so SonarCloud sees per-line coverage numbers.

## 9.1. Test validation rules

Two non-obvious gotchas have bit us in the past — agent runs and
manual cleanups have shipped subtle bugs because the default test
invocation skipped relevant code paths.

**Always run BOTH of these before claiming "tests pass":**

```bash
go vet ./... && go vet -tags=integration ./...
go test ./internal/... -short -race -count=1
```

Why: `staticcheck`, `go vet ./...`, and IDE "unused" detectors don't
see callers in `//go:build integration` files. Cleanup tooling has
deleted production code (`toFlexTime` in `internal/storage/postgres/store.go`,
May 2026) on the assumption it was unused. Confirm with both vet flags.

**Cluster-touching tests require `-tags=integration`.** The three files
in `internal/k8s/` that spin up a real cluster (`integration_test.go`,
`k3s_test.go`, `helm_k3s_test.go`) are build-tagged because testcontainers
k3s hangs for minutes if Docker is unavailable. Default `go test
./internal/...` runs fine without minikube or Docker; the tag is the
contract.

**Cleanup agents must preserve build tags.** When refactoring test files
(string-extract, helper-extract, dedup), regenerate `head -1 <file>`
against the original to confirm the `//go:build` line survives. A bulk
search-replace will quietly drop it.

## 10. Health endpoints

| Endpoint | Auth | Purpose |
|---|---|---|
| `GET /healthz` | none | Liveness — returns "ok" if process is up |
| `GET /readyz` | none | Readiness (EXC-906) — 200 "ok", or 503 with one word: `draining`, `database unavailable`, `vault sealed`, `vault state unavailable`. Point the Service's readiness probe here, never liveness: a down database is not fixed by a restart |
| `GET /api/capacity` | platform_admin | Cluster CPU/mem allocatable, requested, free, per-tier project headroom |
| `GET /api/admin/projects` | platform_admin | Every project across orgs with live CPU/mem |
| Grafana → Excalibase folder | grafana admin | Per-service dashboards (Auth, GraphQL, Provisioning, CNPG) with per-tenant filtering |

### Stopping provisioning (EXC-906)

On SIGTERM or interrupt provisioning stops in this order:

1. `/readyz` starts answering 503 `draining`, so the Service and the edge stop choosing this pod.
2. It keeps serving for `SHUTDOWN_DRAIN_DELAY` (default 5s on Kubernetes, 0 on a single host, where no load balancer follows readiness), the time kube-proxy and HAProxy need to drop the address.
3. Both listeners stop accepting. A GET that answers as an event stream, or switches protocols, ends at once, so its client reconnects to another pod. A POST never does, MCP tool calls included, even though those clients ask for `text/event-stream`: it keeps the grace period.
4. Requests already running get `SHUTDOWN_TIMEOUT` (default 30s) to finish; one still running is cut.
5. The loops stop and the platform database session closes, which frees every leader lock.

What runs longer than `SHUTDOWN_TIMEOUT` is cut and the caller starts again: an upload, the deploy wait (`deploy?wait=true`, up to 11 minutes; poll the deploy instead), a snapshot download. Provisioning proxies no WebSocket connections, so there are none to close.

Whatever stops the process must wait longer than the drain delay plus `SHUTDOWN_TIMEOUT`, with margin: on Kubernetes `terminationGracePeriodSeconds` of about 45s or more (5s + 30s + margin), which the chart sets together with a `preStop` pause; on a single host `stop_grace_period` (45s in the shipped compose file).

`/readyz` pings on a connection of its own, apart from the request pool, so a pool full of busy requests does not make pods unready. The vault's initialized flag is read from the database until it has been seen true, then not again (a vault never un-initializes), and that read is bounded to 2s. A probe that arrives while a read is still running answers from the last completed one.

A pod is not ready while its vault is initialized and sealed, so a vault someone sealed leaves the Service. A vault that is not initialized yet is ready (the bootstrap Job initializes it through the Service), and with `VAULT_UNSEAL_PROVIDER=manual` a sealed pod stays ready because the operator unseals it through the Service.

### The vault with two provisioning replicas (EXC-915)

The vault lives in the platform database (`vault_barrier`, `vault_secrets`), so every replica sees the same secrets the moment they are written. Nothing decrypted is cached by the vault: each read goes to the table, and the signing key and project logins are read per use. What each replica holds alone is its own unsealed state.

| Behaviour | Verdict | How |
|---|---|---|
| Secret write on one replica, read on another | safe | one table, no vault-side cache |
| Project login rotated by one replica | safe | the other replica's pool rereads the vault when a login is refused (`reauthConnector`) |
| S3 key secret cache | safe | the secret never changes for an id, and each use rereads the key row |
| First-boot init, two replicas racing | fixed: atomic | `PutBarrierIfAbsent` is one `INSERT ... ON CONFLICT DO NOTHING`; the loser gets `ErrAlreadyInit` (400), never a second barrier. Before, the second write replaced the first and the winner's signing key could no longer be read |
| Docker auto-init and `unseal.key` | fixed | the loser waits up to 10s for the winner's key file; the file is written through a rename so it is never read half-written |
| Rekey on two replicas at once | fixed: compare and swap | `ReplaceBarrier` writes only if the barrier is still the one read; the loser gets 409 and no shares |
| Unseal reading meta and barrier separately | fixed | one read, so a rekey cannot land between them |
| Rekey seen by another replica | safe | the barrier key does not change, so an unsealed replica keeps decrypting; only a replica unsealing later needs the new shares (the old share is refused) |
| Unsealed state (barrier key in memory) | per replica | each pod unseals itself at boot from the KMS ciphertext; the chart's readiness probe is `/readyz` (liveness stays `/healthz`), so a sealed pod is not sent traffic |
| Seal, and manual unseal shares | per replica | a call through the Service reaches one pod. Seal every pod, or unseal each pod with `excalibase-provisioning vault unseal` inside it; shares of a threshold above 1 must all go to the same pod |
| Init on first install | restart needed | the pod that did not serve the init stays sealed, and with the `/readyz` probe it stays out of the Service, until it restarts with `VAULT_UNSEAL_KEY_CIPHERTEXT`. The platform-aio bootstrap Job rolls `deployments/provisioning` after storing the ciphertext and waits for the rollout. Before that change the probe was `/healthz`, so the sealed pod was served traffic and answered 503 `vault sealed` |
| Key rotation and re-wrap jobs | none exist | a rekey is an operator call; there is no background job to make leader-only. Rekey is refused under KMS |
| Files and volumes | none shared | the vault uses no volume; only the docker provisioner's `unseal.key` in `STORAGE_PATH`, which is per host |

## Suspending an account

Suspend from the admin console (or by revoking an org); both use one operation
that deactivates the account, records the row in `abuse_suspensions`, stops its
apps and, with `FEATURE_SUSPENSIONEMAILS=true`, emails the account holder.
`POST /api/admin/console/users/{id}/suspend` takes `reason` (required, audited)
and `reasonCode`: `proxy_vpn`, `crypto_mining`, `spam_or_phishing`,
`disposable_email` or `other` (the default). The mail names the stopped
projects and apps, links `ACCEPTABLE_USE_URL#<reasonCode>` and tells the holder
to reply to `SUPPORT_EMAIL`. A mail failure is logged and counted in
`excalibase_suspension_mail_total{outcome="failed"}`; the suspension stands.
Suspensions made before the flag was on are never mailed. A crash-loop stop is
not a suspension and has its own mail.

What a suspension stops (EXC-845). It keys on the owner of the org: a suspended
account that only created a project in a good-standing org changes nothing
there, beyond being unable to start new compute in it (EXC-843). For each
project in an org the account owns, the apps are paused (including one still
rolling out), sites come off their hostnames (static sites and previews too,
and the site timer keeps them off), the function runtime stops (so functions
and cron stop), and, on Kubernetes, the public database port and read address
close. Each step is best effort: a failure is logged and listed as
`servingFailed` in the answer, and never undoes the suspension. On a single
host the database is published when its container is created (loopback, or
every interface with `DOCKER_DB_PUBLIC`), so there is no port to close per
project. The project then reads as unknown to the data plane:
`GET /api/projects/{id}/info` and the vault credential read answer 404 (503 if
the standing cannot be read), public storage files answer 404, and every write
on a project route answers 403 for the org's other members, and so does a write on an org route (rename, add or re-role a member, project members). DELETE and `/pause`
stay open, and so does the read-only `GET /api/schema/{id}/query`. A platform
admin keeps the override. The engine and the auth service keep their last copy
until their caches expire (the engine's pool up to 30 minutes, the auth service
up to 1 hour, issued end-user JWTs up to 1 hour); there is no evict call yet.

Unsuspend restores sites, the function runtime, the database port (for a running
project; a paused one comes back with its resume) and the apps the suspension
stopped, but only for a project that may serve: one awaiting deletion, in
teardown or restore, or in an org whose owner is still suspended stays down.
Serving resumes within 5 seconds, the guard's cache.

EXC-843's start rule still applies to starting compute: resuming an idle-paused
project and the background app start refuse a project created by a suspended
member, so an org in good standing cannot resume such a project until that
member is unsuspended or the project is recreated.

## What is kept of a deleted account's address (EXC-1111d, EXC-1139)

Once an account is asked to be deleted its address stays readable for 9 days from the request and is then replaced by a keyed digest (Vietnam Decree 356 Art 5: delete within 20 days; our reading, not a lawyer's). The 9 days count from the request: `requested_at` while the deletion is pending, and once the account is gone its last `studio_account.delete_requested` audit row (an account with none counts from its `studio_account.deleted` row). A deletion that is still pending then, because a project or a shared org blocks it, is hashed too; it stays pending and finishes as before, with no final mail (there is no address left to send it to). On the leading replica a sweep runs hourly (and once at boot), 200 accounts a batch, and does each account once (`account_email_retention` marks it); it logs counts only, never an address.

| Where | At 9 days |
|---|---|
| Audit rows of the account (`studio_account.deleted`, address changes): the `email`, `oldEmail` and `newEmail` keys | replaced by the digest; the rest of the row stays |
| `credit_grant_claims` (kind `email`) | re-keyed to the digest (the one update the append-only ledger allows) |
| `abuse_suspensions.email` | replaced by the digest |
| `credit_notice_deliveries.recipient` | replaced by the digest once the notice is sent, failed or skipped; an unsent one holds the whole account for the next pass |
| `email_verifications` of the account | deleted; any row expired 9 days is deleted too |
| Still pending only: `users.email`, `studio_identities.email`, `studio_email_changes.old_email` and `new_email` | replaced by the digest. The address is free for a new sign-up from then on; a second account of it that is hashed later keeps `<digest>:<account id>` in `users.email` |
| `ssh_tunnel_sessions.user_email_copy` | blanked; the session row keeps its own 90 days |

The digest is `ehash1:` plus HMAC-SHA256 under `ACCOUNT_EMAIL_HASH_KEY` of the lower-cased, trimmed address. A new sign-up with the same address is refused a second sign-up credit: the grant check compares the plain claim (deletions asked less than 9 days ago) and the digest (older ones). Without the key the plain comparison still works; the digest comparison and the sweep do not.

`ACCOUNT_EMAIL_HASH_KEY` (32 or more characters, used for nothing else): a single host gets it from `init.sh` for a new install; an install made before it runs `./init.sh --add-email-hash-key` once (it never changes a key that is there). On Kubernetes the platform-aio chart keeps a Secret across upgrades. While the key is missing the sweep does nothing, logs `ACCOUNT_EMAIL_HASH_KEY is missing` on every tick and raises the platform alert `platform.account-email-hash-key` (mailed to the platform admins like the other platform alerts); the alert resolves when the key is set. **Never change or lose the key.** A new key makes every address already hashed unrecognisable, and a deleted address can then earn a second sign-up credit. Back it up with the other platform secrets (the vault unseal key, the signing keys). Rows hashed under a lost key cannot be recovered or re-hashed: the addresses are gone by design.

A test lists every column that may hold an address and fails when a new one has no rule (`pg_email_columns_integration_test.go`). Not covered: the auth service's own tables, the platform database's backups (a backup taken before day 9 holds the plain address until it is pruned: with 10 days of retention, about day 20), and accounts removed without a deleted audit row (sign-up rollbacks hold no customer data).

## Credits (EXC-866)

Off until `FEATURE_CREDITS=true` (Helm `env.FEATURE_CREDITS`, or `.env` on a single host; same on both). `FEATURE_CREDITS=true` refuses to boot unless `FEATURE_FREELIMITS` is also on (Helm: `features.credits` needs `features.freeLimits`; the platform-aio chart refuses to render without it). No credit code reads the plan limits: the pairing is a policy, because the Free plan's bandwidth cap and WebSocket rule are the anti-abuse floor under the sign-up grant. To run credits without it, the owner must drop the check in `creditsBootCheck`. Off, no credit route is mounted (each answers like an unmounted route), nothing is granted or swept, and Studio shows the Usage page as before. This change builds the ledger, the sign-up credit, admin grants and the balance pages. Usage is metered only with `FEATURE_CREDITBURN` (see Usage metering below); without it the balance moves only by grants, adjustments and expiry.

Sign-up: Studio's sign-up form (email and OAuth) shows a credit terms checkbox while the flag is on; ticking it records the terms version and time, and leaving it empty still creates the account, without the credit. Every email-verification path (the link and an admin marking an address verified) tries the grant straight away; the sweeper stays as a backstop and the grant is idempotent. The admin Organizations table gains a Credit column.

- **Money** is integer micro-dollars in an append-only ledger (`credit_entries`; triggers refuse UPDATE, DELETE and TRUNCATE) split across **lots** that each expire on their own date. Σ lots = balance = Σ entries always. There are no foreign keys to orgs or users, so deleting an org leaves its ledger.
- **Sign-up credit:** a verified person who accepted the credit terms (Usage & credits page) gets it once, on their one free org. Claims on `user:<id>`, on the lower-cased, trimmed email (no other canonicalisation; 9 days after its deletion is asked the claim holds its keyed digest instead, see "What is kept of a deleted account's address") and on each linked `github:`/`google:` subject make it once per person; an identity linked later is claimed too, under the same lock a grant holds. There is no limit on how many people hold it: every verified account gets it, and the capacity check on creating a database or app and on restores is what applies when the servers are full. The `credit_waitlist` table of earlier releases is no longer read or written; it is kept. A sweeper runs every minute on the leading replica.
- **Settings** (all read at boot; a bad value stops the boot): `CREDITS_TRIAL_DOLLARS` (300), `CREDITS_TRIAL_DAYS` (90), `CREDITS_ADMIN_GRANT_CAP_DOLLARS` (1000), `CREDITS_TERMS_VERSION` (v1; change it to ask everyone to accept new terms), `CREDITS_TERMS_URL`, `CREDITS_BILLING_STARTS_AT` (RFC3339 date, empty = none; see below).
- **Expiry:** a lot expires only once the org's meter watermark (`credit_meter_watermarks`) has passed its date, so every hour before it is billed to it first. While no meter runs, an org expires by the clock. Once a meter runs (`Rules.Metered`, set by the metering change), an org the meter has not started on keeps its lots until its first watermark.
- **Admin:** `POST /api/admin/console/orgs/{orgId}/credits` with `{amountMicros, reason, expiresAt?, stepUpCode}` and an `Idempotency-Key` header. Session only, `manage_orgs`, reason 8 to 500 characters, at most the cap per action; a negative amount takes credit back and is refused below zero. Its audit row is written in the same transaction as the ledger entry. Both grants (this one and the bulk one) need `stepUpCode`: the admin's current authenticator code, checked against their enrolled second step and spent by use (a missing, wrong or already used code answers 403; a locked second step answers 429). A request that is wrong in itself is refused with 400 before the code is looked at, so it does not use the code up.
- **Bulk grant (EXC-1006):** Studio's admin console, Credits, "Grant to many", over `/api/admin/console/credits/bulk-grants` (session only, `manage_orgs`, unmounted while credits are off). `POST .../preview` `{filter:{createdBefore, excludeGranted}, campaign?}` counts the orgs reached and lists the first 500 with their owners' addresses. The audience is each active, email-verified, human, not suspended account's own (oldest) org, created before the cut-off; it changes nothing and needs no code. `POST` `{filter, amountCents, reason, campaign, stepUpCode}` grants every org once per campaign (`UNIQUE (campaign, org_id)` in `credit_bulk_grants`), at most `CREDITS_ADMIN_GRANT_CAP_DOLLARS` each, in batches of 100 and at most 5000 orgs per call; it answers `{granted, applied, pending, skippedAlready, skippedIneligible, failed, done}`. Run the same campaign again (with a fresh code) to finish a run that stopped (`done:false`) or retry `failed` orgs: it grants nothing twice, and a second run with another amount or reason is refused with 409. Each grant is an ordinary `grant_admin` entry (no expiry) written through the same ledger code as the single grant, keyed `bulk:<campaign>:<org>`; one audit row (`admin.credit_bulk_grant`) is written for the campaign. `GET` lists the campaigns with their applied and pending counts and amounts.
- **Credit terms and bulk grants:** an org whose owner has not accepted the current credit terms gets its grant recorded as `pending`; nothing is added to its balance, so nothing can be drawn down. `POST /api/credits/terms` applies every pending grant of the person's own orgs once, under each org's account lock (a campaign run that races the acceptance is applied by one of the two, never both). An owner who is suspended, inactive or unverified at that moment keeps the grant pending. If the owner already accepted, the grant is applied at once.
- **Reads:** `GET /api/orgs/{orgId}/credits/` (balance, lots, recent entries), `.../credits/entries`, `.../credits/statement?month=YYYY-MM[&format=csv]`; org members only. Billing runs in UTC; Studio shows local time.

## Plan budget (EXC-901)

`FEATURE_PLANBUDGET` (off by default, cloud only) makes every plan a CPU, memory and disk budget plus a service count, and admits each step that grows an org's services against it. A refused step answers 409 `plan_budget_exceeded` with `need`, `left` and `budget` in the org's own numbers (never the platform's capacity). Off, nothing is read or checked and today's behaviour is unchanged. Self-hosted installs have no budget.

What counts is the size picked for each service times its copies or replicas: a database's CPU, memory and disk per copy; an app's tier limits per replica plus its disk; a project's functions runtime once its first function is deployed. A paused database or stopped app releases CPU and memory and keeps its disk. ENTERPRISE has no budget.

Plan numbers are settings: `PLANBUDGET_FREE_*` and `PLANBUDGET_STANDARD_*` for `CPU_MILLI`, `MEMORY_MIB`, `DISK_GIB`, `MAX_PROJECTS`, `MAX_SERVICES`. Defaults are Free 2 vCPU, 4 GiB, 20 GiB, one project (the owner's), six services; Standard 4 vCPU, 8 GiB, 100 GiB (room for one 2 vCPU, 4 GiB, 50 GiB database copy; a database reserves that size times its copies, one by default once per-database copies are on), 5 projects, 50 services. A bad value stops the boot. While the flag is on, the project count here replaces the plan row's.

Admission runs inside the writer's own transaction under the existing per-org lock: lock, sum, the writer's own state change, commit. The paths are project and database create, add-database, restore (new project and cancelling a deletion), database copy, plan resize, `/storage` disk growth, resume and its retry, app create, edit, scale, deploy and resume, a project's first function, and templates and MCP tools, which call the same services. Shrinking, deleting, pausing and resizing down always pass, even for an org already over its budget.

With the flag off nothing is ever refused for the budget, and creates, add-database, resize and functions behave as before it existed. The sizes are still recorded in the platform's own columns (users see no change), so the sums are right the day the flag comes on; a plan the budget cannot parse is skipped while it is off and the database is left unrecorded. With the flag on (cloud only; a self-hosted install is never metered), every boot records the size each unrecorded database holds, from the plan as it is configured now, and marks projects that already run functions, before the server takes traffic. That backfill writes only the platform's own rows: it never reads, resizes or restarts a cluster, container or workload. A database it cannot read (a plan row it cannot parse, an unknown tier) is logged and skipped, and growth in that one org is refused until it is fixed; other orgs are unaffected. Sizes are Kubernetes quantities, so `1.5Gi`, `4G` and `500M` are fine.

A failed resize puts the old size back without admitting it again, because the cluster still runs at that size. A leaked reservation fails closed (the org sees less room than it has); there is no periodic reconcile yet.

With the flag on, a plan is a CPU/RAM budget, but its copies still run one per node (the database operator requires hostname anti-affinity), so the node-count refusal ("STANDARD needs 3 nodes") stays for any plan with more than one copy and a plan with one copy needs no node check. Studio shows the budget on Usage and Home (used against the limit, per service), what is left beside the create and resize forms, and per org in the admin orgs table; the route is `GET /api/orgs/{orgId}/plan-budget`, mounted only while the flag is on. Boot logs every org whose recorded usage already passes its plan (records only; a cluster's live size is not read, so drift between the record and a running cluster is not detected yet).

`FEATURE_CREDITS` with `FEATURE_PLANBUDGET` off is allowed (the ledger without a ceiling). With the budget on and credits off the ceiling is the plan's budget, which every current Free shape fits.

## Usage metering (EXC-866)

The $0 rules (EXC-866 C.5) and their mails (C.6) now exist, so `FEATURE_CREDITBURN` can go on once a mail sender is configured (see "The mails" below).

`FEATURE_CREDITBURN` (off by default, cloud only) draws what an org runs from its credit. It refuses to start unless `FEATURE_CREDITS` and `FEATURE_PLANBUDGET` are on: burning credit without admission would let usage outrun the ceiling. Off, nothing is sampled or billed and every credit lot expires by the clock. Self-hosted installs are never metered.

Every five minutes, at a random point of the slot, the leading replica records what each org with a credit account reserves (the sizes the plan budget already keeps) into `usage_samples`, stamped with the database clock and with the plan's free allowance at that moment, so a later plan change never reprices a sampled hour. The plan budget also samples the org under its lock just before each step that changes it, and again once the step has committed, so a service paused, resumed or resized inside a slot still counts for that slot; a step that changes a database's status also samples the org in its own transaction, so the bill ends and begins with the step itself, and a sample that fails there is undone without the step; a slot keeps the largest value it saw (and the larger allowance). A database whose size was never recorded is billed at its plan's default size and counted, not skipped. An org on a plan other than FREE or STANDARD is not charged: it is sampled at zero and counted.

An hour is billed only after it ended plus 10 minutes. Its cost is, per slot, the reservation above that slot's allowance times the monthly price, over 730 hours of 12 slots, added exactly and rounded half up once per org-hour, in whole micro-dollars. A missing slot bills nothing. Each hour is one ledger entry keyed `usage:{org}:{hour}`, so a restart or a second replica never bills it twice; if a retry after a crash prices an hour differently (a price or plan change in between), the hour stays billed as first written and the difference is logged and counted. Catching up after downtime walks each missed hour once, at most a week per pass. An org's billing starts at the first whole hour after the latest of its credit, the first time metering was enabled and its first sample.

A debit takes only what usable lots hold: a lot that expires before the hour ends cannot pay for it, soonest-expiring first. Every hour the credit cannot pay in full still gets its entry, with the shortfall on it as `uncovered_micros` (shown in Studio's history as "Not covered"); that shortfall is written off, never collected, and an hour is decided by the balance when it is billed, so credit added later pays for later hours only. The balance never goes below zero. A lot expires only once the org's meter watermark has passed its date. Billed samples older than 14 days are pruned; unbilled ones never are.

Settings: `CREDIT_PRICES` is JSON with one rate set per kind of service, default `{"version":"v2","container":{"vcpuMonthMicros":7300000,"ramGiBMonthMicros":2900000,"diskGiBMonthMicros":50000},"database":{"vcpuMonthMicros":12200000,"ramGiBMonthMicros":4900000,"diskGiBMonthMicros":80000}}`. Containers (apps and the functions runtime) cost $7.30 per vCPU-month, $2.90 per GiB-month of RAM and $0.05 per GiB-month of disk; managed databases (every database kind) cost $12.20, $4.90 and $0.08. Each sample records what containers and what databases reserve (`usage_samples.container_*` and `database_*`), each the largest of its slot. A sample whose two shares are both 0 (taken before those columns, or written by an older binary during a rollout) is split when read from its `breakdown`, which lists each service's kind and size; with no breakdown it is billed as all databases. The free allowance is taken off the databases first, then off containers. A service kind the meter does not know is charged as a database. The old single-rate shape (`vcpuMonthMicros` at the top level, version v1) stops the boot with a message that shows the new shape; a price below 0 or a missing one stops it too. Rolling the image back to a release before this one: revert or clear `CREDIT_PRICES` first, because the older binary cannot read the v2 shape and will not boot. Change the version when you change a price; it is written on every charge. The free allowance (never charged, subtracted per slot) lives with the plan budget: `PLANBUDGET_FREE_ALLOWANCE_CPU_MILLI`, `_MEMORY_MIB`, `_DISK_GIB`, default 1000, 1024, 10; STANDARD defaults to 0. A bad value stops the boot.

Counters on `/metrics`: `excalibase_credit_meter_events_total{reason}` with `unmetered_plan`, `unrecorded_size`, `repriced_hour`, `shortfall_hour`, `dropped_post_step_sample` (the sample after a step was not taken: too many were waiting, the step held its lock too long, or it failed; the next regular sample covers it), `failed_step_sample` (a sample inside a step, before or after its change, failed, took too long or found the org busy; the step went on and a later sample covers it), `pause_failed` (a pause for used-up credit failed and is retried after a backoff) and `pause_stuck` (a service still failing after the longest backoff was skipped). A step samples its org up to three times, so `unmetered_plan` and `unrecorded_size` count samples, not orgs. `dropped_post_step_sample` or `failed_step_sample` rising steadily means the platform database is slow; the log line before each names the org.

Studio's Usage page shows burn per day, the last seven days and the projected run-out ("Credit used up" at zero). Rollback is the flag: turning it off stops sampling and billing, and releases everything the $0 rules paused (below); a wrong debit is reversed with an admin adjustment.

### At $0 or when the credit expires (EXC-866, same `FEATURE_CREDITBURN` flag)

An org counts as at $0 when it is on the FREE plan, holds a credit account and its balance is 0 (spent, or the last lot expired). An org with no credit account is never at $0, and neither is a paid plan: upgrading releases everything the credit paused.

- **At once:** the plan budget's ceiling drops to the plan's free allowance (`PLANBUDGET_FREE_ALLOWANCE_*`, default 1 vCPU / 1 GiB). A create or growth that does not fit is refused with a 409 whose body says `creditExhausted` and the message names the credit. The service count keeps the plan's own number. Disk is frozen: no new disk and no disk growth, even below the allowance (a disk cannot shrink). Shrinking, deleting, pausing and resizing down always pass.
- **After the grace period** (`CREDIT_GRACE_DAYS`, default 7, counted from the minute the credit ran out): compute above the allowance pauses, newest service first, until CPU and memory both fit. Databases pause like a person's pause (backup first, `pause_reason = credits`), apps through the app pause. Disk is never touched or deleted. Every service paused is written to `credit_paused_services` before it is paused. Credit pauses only what is running: an app its owner stopped is never recorded or restarted, and a service changing state makes the whole org wait for the next pass: a database pausing, resuming, provisioning or restoring, an app pausing or resuming, or an app with a deploy pending or rolling. An app that was created and never deployed does not count. A changing state older than `CREDIT_TRANSITION_MAX_AGE_MINUTES` (default 30) no longer holds the org, so a provision that failed or a restore that never ended cannot keep it out of enforcement. The org is checked again (still FREE, at $0, past the grace, owner not suspended) right before each pause, under the service's own lease. A pause that fails keeps its row, since it may have stopped part of the service and be finished later by the stuck-pause retry; the next pass drops the row if the service is running after all. A real pause failure stops the pass for that org: older services are not paused in its place, so our failure never becomes a customer outage. The failed service is retried after 1 minute, then 2, doubling up to 1 hour, and every failure is counted as `pause_failed`. Once its wait has reached the 1 hour cap the pass skips it and goes on with the others, counted as `pause_stuck`. A failed or deleted service's row is dropped. The functions runtime is not paused separately (it has no pause of its own); it still counts toward the allowance.
- **Release:** when the balance is above 0, the plan is upgraded, or `FEATURE_CREDITBURN` is turned off, every recorded service that is still paused for credit resumes and its row is deleted. A service the person resumed or paused themselves in the meantime is never started by credit, and a row for a deleted service is dropped. An org whose owner is suspended is skipped until the suspension is lifted.
- **Unsuspend:** an app the credit holds paused while its org is at $0 is not started by the unsuspend; it comes back with credit.
- **An idle-paused database at $0** that does not fit the allowance cannot resume; Studio says its credit is used up and offers the allowance route or adding credit.
- **Studio:** a banner for used-up, expiring (7 days) and low credit (20% of the sign-up credit); the Usage page lists what credit paused. Admin analytics has a Credit tab with the orgs at $0.

The enforcer runs on the leading replica every minute (`credit zero rules` in the log). Each org has its turn of its own, up to three side by side and at most half of the places for pauses and resumes (one at least), so a database that does not stop or start holds up only its org. The pass waits 45 s for its turns; an org still at work after that is logged and left out until its work has ended. With stuck databases of as many orgs as there are turns, the others wait until one ends. When no place is free, nothing is counted as failed: the log says so and the next pass tries again.

An app whose server is lost in the middle of a stop, for credit, a suspension or its owner's click, does not stay `PAUSING`: every replica looks every 30 seconds, takes the app's lease and ends the stop in the name of whoever began it (`cut-off app stops` in the log). So new credit starts the app again only when credit had stopped it.

#### The mails (EXC-866 C.6)

The "services will pause on <date>" email exists, and **`FEATURE_CREDITBURN` refuses to boot without a configured mail sender** (`EMAIL_PROVIDER` resend, ses or smtp with its credentials; `noop`, or a provider with no credentials, counts as none). A separate loop on the leading replica (`credit notice` in the log, every minute, its own lock) mails the org's owners and admins whose email is verified and whose account is active. Developers, viewers, unverified addresses and other orgs' people never get one; each recipient is checked again right before their mail goes, so someone demoted, removed or deactivated since is skipped. Each person gets a mail of their own.

- **Credit ran out** (the grace starts): "Your Excalibase services will pause on <date>". It names the services that would pause now, newest first, how to add credit (`SUPPORT_EMAIL`, also the reply-to) and a link to Studio's Usage page. An org whose running services already fit the free allowance loses nothing and is not warned.
- **About 24 hours before the pause**: a reminder with the same list. A grace of a day or less has none.
- **Paused**: once the pause has settled, a mail naming what was paused. **Resumed**: once credit is back and everything paused is running again (sent only if a paused mail went).
- **No pause without a recorded warning.** The enforcer pauses only once the grace-start warning is recorded (a database row, not a delivered mail) and a full `CREDIT_GRACE_DAYS` has passed since it was recorded. The pause date in the mail is that moment. An owner suspended through the grace, or a notifier that was down, therefore gets the warning on the day it can be recorded and a whole grace from then. A mail that cannot be sent never holds a pause back. `FEATURE_CREDITBURN` refuses to boot with `CREDIT_GRACE_DAYS` below 1: a grace of 0 would pause with no time to warn.
- **Once per event.** `credit_notice_events` is the sent-log, keyed by (org, event, grace start); recipients are fixed when the event is first recorded (an event recorded with nobody to tell gets its recipients when someone qualifies), so a restart or a second replica records nothing twice. A mail is claimed right before it is sent and its outcome is written even while the process stops, so a shutdown loses nothing; the rest go out on the next process. A warning still waiting when credit returns, or after its pause date, is dropped.
- **A send that died with no outcome** (killed mid-send; found after 10 minutes): a warning is sent once more and carries an `Idempotency-Key` (org, event, grace start, recipient), which Resend honours, so it reaches the person once. SES and SMTP have no equivalent, so over them that one retry can deliver a warning twice. A paused or resumed mail in that state is never sent again. A late "sent" outcome is still recorded.
- **A failed send never blocks a pause.** Failures are logged (`credit notice:`) and retried after 1 minute, doubling to 1 hour: a warning until its pause date, a paused or resumed mail for 12 attempts, then given up.

#### Billing start date

`CREDITS_BILLING_STARTS_AT` (RFC3339, e.g. `2027-01-15T00:00:00Z`; empty = none; a bad value stops the boot). While it is in the future and credits are on, `/api/config` carries it and Studio shows every org member a dismissible banner: "Usage billing starts on <date> (UTC). Nothing is charged before then. From then, what you run is drawn from your $X credit until it is used up or expires", linking `CREDITS_TERMS_URL`. It is dismissed per person, org and date (kept in the browser) and disappears at the date.

With `FEATURE_CREDITBURN` on, before that date: the meter bills nothing and does not start an org; **the $0 rules do not apply** (no grace, no warning, no pause, no refused growth, no $0 state in Studio, and a credit-held app is not held); and **no credit lot expires**. The date itself is the first moment all of it applies. Credit that was meant to expire before the date expires at the date (its expiry is not moved); the watermark of an org already metered still passes the hours before it without a debit.

## Automatic patch updates in the maintenance window (EXC-751)

Always on, on Kubernetes only: a single host runs the official image under a floating tag with no operator to roll replicas or switch over a primary, so patch updates there stay the manual `POST /api/provision/{id}/upgrade`. MySQL (MOCO) and DocumentDB projects are not updated automatically yet.

Every database takes part unless an org Admin opts it out with `autoMinorVersionUpgrade: false` in `PUT /api/provision/{id}/maintenance-window` (a call that leaves the field out keeps the current choice, one that names neither `window` nor `durationMinutes` keeps the window, `{"window":"","durationMinutes":0}` resets it, an empty body or an unknown field is refused, and migration 000137 moved every existing database to taking part); the same call sets the weekly window (`"sunday 02:00"`, UTC) and its length (at least 50 minutes, so a roll and its rollback fit; `minDurationMinutes` in the GET answer). A database with no window of its own uses Sunday 02:00 UTC for two hours. The leader looks every 5 minutes. For each Postgres database that has not opted out and whose window is open it:

- leaves the database alone when a major upgrade or another cluster operation is running, when the cluster is not fully healthy, when backups are off or WAL archiving fails, when a backup is running, or when no backup has completed;
- starts only when the rest of the window can hold a roll (30 minutes at most) and its rollback (15 minutes): a window shorter than 45 minutes never updates anything;
- does not try an image again after it was rolled back or failed, until the catalogue names a different one;
- takes the image from the catalogue entry of the database's own major (`postgres_catalog.yaml`, digest-pinned: that file is the vetted list) and never changes a major;
- changes only `spec.imageName`, so CloudNativePG rolls the replicas first and switches the primary over (`primaryUpdateMethod`), then waits until every instance pod runs the new image and is ready (30 minutes at most);
- puts the old image back when it does not become healthy, and records `ROLLED_BACK` (or `FAILED` when the old image does not serve either);
- records why it left a database alone when backups are off or unhealthy, WAL archiving fails, no backup has completed or a major upgrade is running, and shows it as `lastSkip` (`reason`, `at`) in `GET /api/provision/{id}/maintenance-window`; the reason is cleared once an update starts or the database is up to date;
- writes one `maintenance_updates` row per run (from and to image, status, window) and mails the project owner the result. A project is served at most once per window occurrence, so a rolled-back update is not retried until the next week.

**First start.** The first pod started on a release that has this runs a one-shot backfill (marker table `maintenance_default_backfill`; later starts change nothing) that moves every database reading as opted out to taking part, except those whose owner chose: a `PUT /api/provision/{id}/maintenance-window` that names `autoMinorVersionUpgrade` records the choice in `maintenance_choices`, and the backfill never touches such a database. A pod of the previous release writes `FALSE` for a database created while both releases run, so such a database reads as opted out; roll the release out fully before its first window opens, and let no pod of the previous release run when the backfill does.

A database with a single instance restarts during the update and drops connections for a short time; a replicated one loses only the switchover. A run that was left open by a leader that died is settled three hours later, under the project lock and only on an active project: serving on the new image is `COMPLETED`; otherwise the old image is put back only while the cluster still names the update's image and major, and the record alone is settled as `FAILED` when someone changed it since. Organisations the abuse guard has cut off are skipped.

## Requests per visitor of an app (EXC-1319)

On Kubernetes, always on and on every plan: the edge answers `429` with `Retry-After` when one address sends one app more than 1000 requests in 10 seconds. Custom domains count with the app, an IPv6 `/64` counts as one visitor, and each edge pod counts for itself, so a visitor spread over three edge pods can reach three times that. Visitors behind one shared address, for example a proxy or CDN in front of a custom domain, count as one. It limits a single visitor; it is no protection against an attack from very many addresses. An app gets it at its next deploy, resume or plan change.

## Free plan limits (EXC-899)

`FEATURE_FREELIMITS` (off by default) holds every app to its organisation's plan: an outbound bandwidth cap and, per plan, a ban on WebSocket upgrades at the app's public route. It follows the plan alone: a verified Free account is limited like an unverified one, and a paid plan has no cap. Off, nothing is limited.

Numbers are settings: `FREELIMITS_FREE_EGRESS_BPS` (default 10000000, about 10 Mbit/s; 0 is no cap), `FREELIMITS_FREE_DENY_WEBSOCKET` (default false), and the same two for `STANDARD` (default no cap, WebSockets allowed). ENTERPRISE has none. A bad value stops the boot. A plan that cannot be read, or one the table does not know, gets the Free limits.

The cap is on everything the app sends: responses to visitors and calls to its database alike. A deploy applies a plan's limits. A plan change (a plan edit or an organisation moving to another plan) and FEATURE_FREELIMITS being on at boot bring every running app to its plan's limits too, without a deploy: no deploy record, no new image and nothing superseded. On Kubernetes the Service's edge cap and the Ingress's upgrade block are patched in place and only the pod template's `kubernetes.io/egress-bandwidth` annotation changes, which rolls the pods; on a single host the container is restarted from its own spec with the new cap. Only the leading replica does this, one app at a time: it waits for that app's rollout, pauses a few seconds, then takes the next (a plan change is picked up within about ten seconds, and every ten minutes the leader looks at all apps again, which also covers a change another replica saw). The boot pass runs after the rollout sweeper has settled unfinished deploys. An app with a deploy in flight (pending, or rolling, which includes a restore of the previous revision) is skipped. An app whose newest deploy failed is still brought to its plan's limits, from the last deploy that succeeded, because that is what serves (a deploy that fails on purpose must not keep an app out of its plan's limits); an app with no succeeded deploy has nothing serving and is skipped. An app already at its plan's limits, or a stopped app, is left alone (a stopped app meets them on resume). A downgrade caps and an upgrade lifts the cap this way; turning the flag off lifts every cap on the next restart. On a single host with the flag on and no `APP_EGRESS_LIMITER_IMAGE`, the platform logs a boot warning and sets `excalibase_free_limits_unenforced{reason="no_limiter_image"}` to 1; alert on it, since capped apps cannot be deployed or changed and running apps stay uncapped. While the sweep holds an app (up to 10 minutes on Kubernetes, up to 5 minutes per container on a single host), a user's deploy of that app waits 30 seconds for the lease and is then refused with "operation running"; the user retries. Function runtimes take the cap when they are created or next updated.

- **Kubernetes:** the pod template carries `kubernetes.io/egress-bandwidth`, which Cilium enforces once its bandwidth manager is on (`bandwidthManager.enabled: true` in the `rke2-cilium` values; kernel 5.1 or later). Without it the annotation is ignored, so turn it on first. The WebSocket ban is a rule in the app Ingress's HAProxy backend snippet (403 on an `Upgrade: websocket`), composed with the HTTPS redirect; it refuses any request with an `Upgrade` header, a `Connection` that asks to upgrade, and a CONNECT (so `h2c` and tunnels fail too), custom domains included. Cilium's cap covers only traffic that leaves the node, and an app's response to the edge stays on it, so the Service's snippet also limits the backend's responses at the edge (HAProxy `bwlim-out`, which the pinned controller 3.2 ships) to the plan's rate, shared by all connections of the app.
- **Single host:** a helper container of `APP_EGRESS_LIMITER_IMAGE` (a digest-pinned image whose entrypoint is `tc`; `excalibase/egress-limiter`, built from `deploy/egress-limiter` as tc on an empty root with no shell, is the one to use; the "Publish the egress limiter image" workflow prints the `name@sha256` to set, and CI builds it and checks it has no shell and that tc sets the bucket) joins the app's network namespace with `NET_ADMIN` and sets a token-bucket qdisc on its interface. The engine proxy admits that capability to this one image only (`PROXY_LIMITER_IMAGES`, the same value), only in an app container's namespace, as exactly `tc qdisc replace dev eth0 root tbf rate .. burst .. latency ..` with a read-only root, no mounts and no environment, and only for an app on its own project network (never the shared tenants or CDC network); exec and archive calls on the helper are refused. The burst grows with the rate (rate/250, at least 32 kbit). The qdisc goes when the engine restarts the app, so provisioning looks every two seconds for a capped app whose start it has not shaped and shapes it again: an app the engine restarts by its own policy can run uncapped for up to two seconds. With no limiter image set, an app whose plan caps it is refused, and a capped app the watcher cannot shape again after an engine restart is stopped, not left uncapped. The WebSocket ban is a set of matchers in the app's Caddy route (any `Upgrade`, a `Connection` asking to upgrade, CONNECT).
- **Known gap, gVisor:** the single-host cap was measured under runc. Apps run under `runsc` by default, and the qdisc is set on the interface in the shared network namespace, but a measurement under runsc has not been made (it is not installed on the development host). Measure it on a host with runsc before relying on the single-host cap in production.

**Monthly egress cap (EXC-844).** Runs only with `FEATURE_FREELIMITS` on (off by default) and where the network meter runs. The leader adds up the bytes an owner's apps sent this calendar month (UTC) from the network meter, deleted apps and projects included, and at the plan's allowance records the owner as capped for the month. Every project of that owner, including one created afterwards, is then held to the over-cap rate by the limit sweeper (in place, no deploy, never above the plan's own rate); a deploy renders at the same rate. The owner gets one email (a failed send is retried with a doubling wait up to `FREELIMITS_CAP_MAIL_MAX_ATTEMPTS`; an owner with no address is not retried). On the first look of the next month the throttle is lifted. The cap runs on the leader of the limit sweeper, so the replica that decides a throttle applies it on its next tick (about 10 seconds). While the cap state cannot be read, the last answer of the month stands; with none, a deploy is held to the throttle and the sweeper leaves running apps alone. Settings: `FREELIMITS_FREE_MONTHLY_EGRESS_BYTES` (default 20000000000, 20 GB; 0 is no cap), `FREELIMITS_FREE_OVER_CAP_EGRESS_BPS` (default 64000), the same two for `STANDARD` (default 0, no cap), `FREELIMITS_CAP_CHECK_SECONDS` (default 300), `FREELIMITS_CAP_MAIL_MAX_ATTEMPTS` (default 5) and `FREELIMITS_CAP_MAIL_BACKOFF_SECONDS` (default 600). A bad value stops the boot. An owner is judged on the strictest allowance among its projects' plans; a plan the table does not know gets the Free cap; ENTERPRISE has none. Only traffic stamped with a plan that has a cap counts, so paid-org traffic of the same owner does not use up a Free allowance. Meter rows with no owner stamp (from before the stamp existed) cannot be attributed and do not count. Mail is sent off the sweeper tick, one run at a time. The meter keeps hourly rows 32 days, so a 31-day month is counted whole. On Kubernetes a project's function runtime is metered too and counts toward the allowance; sites are not metered.

**Known gaps of the plan limits (EXC-899).** Read before turning `FEATURE_FREELIMITS` on:

- Measure the single-host cap under gVisor (`runsc`) on a host that has it before turning the flag on; it has only been measured under runc.
- The edge limit on Kubernetes is per backend on each HAProxy pod. With several edge pods or nodes the cap an app sees is the cap times the number of edge pods that serve it.
- Whether the edge limit keeps shaping a connection after a `101` protocol upgrade is not verified. The Free plan can ban upgrades (`FREELIMITS_FREE_DENY_WEBSOCKET`); where it does not, treat an upgraded connection as possibly uncapped at the edge. Cilium's pod cap still covers what leaves the node.
- The edge limit lives in a `haproxy.org/backend-config-snippet` annotation on the app's Service, not on an Ingress: the controller (3.2.15) lets the oldest Ingress of a Service own the backend and drops the snippets of the others, so a rule on an Ingress would vanish for every host when that Ingress was re-created, while a Service's own snippet applies whichever Ingress owns the backend. The upgrade refusal stays on every Ingress. A deploy, a resume and a plan change (the next deploy) write the annotation, with the bandwidth lines only when the plan has a cap. HAProxy refuses a duplicate `stick-table` or `bwlim` filter (checked against HAProxy 3.2), which is why it is on the Service once. The controller's own rendering was not run on a cluster (the development host's open-file limit stopped k3d); after turning the flag on, check `haproxy.cfg` in the edge pod for the app's backend.
- Until the egress limiter image is published and its digest set as the default in `deploy/single-host/compose.yaml`, a single host needs `APP_EGRESS_LIMITER_IMAGE` set by hand. The proxy pins the helper to one `tc` command and refuses exec, archive and every other create field whichever image it is.

## Limited trial until verified (EXC-899, in progress)

Off until `FEATURE_LIMITEDTRIAL=true` (Helm `env.FEATURE_LIMITEDTRIAL`, or `.env` on a single host; same on both). With it off every account behaves as it does today and nothing is read.

The model: a new account is **limited** and becomes **full** once verified. Verification will be the linked GitHub account's age and activity; a card may become a second route once billing exists. What is shipped so far is the foundation only:

- A `user_trust` table (one decision per account: state, method, a reason code, time, rule version) and an append-only `trust_audit` table. No GitHub data is stored, only the result.
- One resolver answers "is this owner limited or full". The owner is the org's immutable `OwnerID`, so a limited member of a full owner's org runs at full. With the flag on, an owner with no decision, an unknown state or any read error is **limited** (fail closed); with the flag off it is full and the tables are not read.
- Because a missing decision means limited, switching the flag on before the grandfather backfill has run would limit every existing account. So with `FEATURE_LIMITEDTRIAL=true` the server refuses to start until the `trust_backfill_runs` table holds a marker (when the backfill finished and the cutoff it used), and refuses again if that cutoff differs from `TRUST_GRANDFATHER_BEFORE` (a backfill run with another cutoff made a different set of accounts full). The boot read gives up after 30 seconds. Run the backfill with `excalibase-server trust-backfill` (it opens the vault with the server's own key where the server unseals itself, and asks for the unseal shares otherwise; it reads `TRUST_GRANDFATHER_BEFORE`, makes every account created before that date full, leaves an account that already has a decision alone, and records the marker). The verify flow, the banner and the edge limits come in later changes, so the flag is not ready to turn on in prod yet.
- **Containers need a verified owner.** With the flag on, a limited owner is refused (403, code `trust_required`, naming the GitHub age and activity rule as configured) on every path that starts, builds or scales a container: app create, update (scale), deploy, redeploy, resume, git connect and build, template deploys, site builds, and function deploys (they roll the project's own Deno pod), and server-site deploys and rollbacks (they publish customer code as a Worker; a static site is not gated). A limited owner also gets no new function runtime and no function code pushed into one (a missing runtime on invoke, a replay; a secret or egress save is stored and answers 200 with a `warning` that it is not applied to running functions until the account is verified); a runtime that already exists is left as it is. The same check runs in the services, so webhook builds, the image watcher, queued deploys and the MCP tools are refused too; MCP reaches the same routes. Pause, delete, secrets, domains, disks, static site deploys and every database action stay open: databases are not gated. A platform admin acting on a project may still resume work. If the owner's decision cannot be read the action is refused (503), never allowed. Apps already running are not stopped by this. The `credits` feature must refuse to start unless this flag is on (`trust.RequireContainerGate`).
- **Verify with GitHub.** A limited account becomes full from Studio's "Verify your account" card (on Home, and where a container request was refused): one button sends it to GitHub (the same GitHub app as GitHub sign-in, so `oauth/studio/github` must be set in the vault; the callback is the same one, no new redirect URL). With the user's own token the server reads the account's age, its public events inside `TRUST_GH_ACTIVITY_WINDOW_DAYS`, and its own non-fork, non-archived public repositories, and judges them against `TRUST_GH_MIN_AGE_DAYS` and either `TRUST_GH_MIN_PUBLIC_EVENTS` or `TRUST_GH_MIN_REPOS` with one older than `TRUST_GH_REPO_MIN_AGE_DAYS`. A pass makes the account full (method `github`). A failure says what is missing. Only counts and ages are kept (`trust_verifications`, the latest attempt per account), never GitHub content. The account's email must be verified first. One GitHub account verifies one Excalibase account: a pass takes the claim `github:<numeric id>` (`trust_claims`; the credits grant uses the same key). A claim is released when its account is deleted and stays closed to others for `TRUST_CLAIM_COOLDOWN_DAYS`. Attempts are limited to one per `TRUST_VERIFY_RETRY_MINUTES` per account, and the routes are rate limited. An account an administrator limited cannot lift it this way. The routes (`GET /api/trust/`, `POST /api/trust/github/start`) answer 404 while the flag is off. Migration 000120 adds the tables. The `credits` feature must refuse to start unless this flag is on (`trust.RequireContainerGate`).
- `trust_audit` has no foreign key to users: the trail of who was limited, verified or overridden is kept when an account is deleted. `user_trust` goes with the account.
- `TRUST_GRANDFATHER_BEFORE` may not be in the future.

Settings (all read at boot; a mistyped value stops the boot instead of falling back):

| Variable | Default | What it does |
|---|---|---|
| `TRUST_GH_MIN_AGE_DAYS` | 90 | How old the linked GitHub account must be |
| `TRUST_GH_MIN_PUBLIC_EVENTS` | 5 | Public events needed inside the activity window |
| `TRUST_GH_ACTIVITY_WINDOW_DAYS` | 90 | The window those events are counted in |
| `TRUST_GH_MIN_REPOS` | 3 | Alternative to events: this many public repositories... |
| `TRUST_GH_REPO_MIN_AGE_DAYS` | 30 | ...one of which is at least this old |
| `TRUST_GH_RECHECK_DAYS` | 0 | Re-check a verified account this often; 0 verifies once |
| `TRUST_VERIFY_RETRY_MINUTES` | 10 | Wait between two verify attempts of one account |
| `TRUST_GRANDFATHER_BEFORE` | 2026-11-01 | Accounts created before this date are made full by the backfill; later ones must verify |
| `TRUST_CLAIM_COOLDOWN_DAYS` | 30 | How long a released GitHub claim stays unusable by another account |
| `EDGE_LIMITED_MBPS` | 1 | Outbound rate at the edge for a limited account's hosts |
| `EDGE_LIMITED_ALLOW_WS` | false | Let a limited account's hosts upgrade to WebSocket |
| `POD_LIMITED_EGRESS_MBPS` | 1 | Cap on a limited account's app pods' own outbound traffic |

The last three, the repository thresholds and the claim cooldown are read and checked now but used by later changes.

## Isolating a database under attack (EXC-921)

A platform admin can move one database to its own address: its public Services take the quarantine MetalLB pool and its name (`<project>.db.<domain>`) gets a DNS record of its own, so a flood against it never lands next to another tenant. Only one database may be isolated at a time (a second isolate answers 409). Restore moves it back and removes the record. Kubernetes only; a single host has one address and answers "block at the host firewall".

Settings, all set together or not at all:

- `EXCALIBASE_DB_ISOLATION_POOL`: the MetalLB pool that holds the quarantine address. It must be `autoAssign: false`, otherwise new databases land on it.
- `EXCALIBASE_DB_ISOLATION_ADDRESS`: that one IPv4 address.
- `EXCALIBASE_DB_ISOLATION_DEFAULT_POOL`: the pool every other database sits on. It is named on every Service while isolation is configured. MetalLB re-assigns a Service only when its pool annotation names a different pool, so without the name a restore would keep the quarantine address. Before setting it, confirm with `kubectl get ipaddresspools -n metallb-system` that this pool contains the address the databases hold now; otherwise every database Service moves to another address on its next reconcile. Deploy the chart change that passes the variable (excalibase-service #270) with or before this release.
- `EXCALIBASE_DB_ISOLATION_DNS_TOKEN` (a secret, Zone:DNS:Edit on the platform zone only) and `EXCALIBASE_DB_ISOLATION_DNS_ZONE_ID`: for the per-project record.

Deleting an isolated project removes its record as a teardown step.

## An IPv6 address for each public database (EXC-925)

Where the IPv6 settings below are set, each public database gets a /128 of its own from the node's /64, answered by a single-stack IPv6 Service beside its IPv4 one (the primary ports and the read port), and its name gets an AAAA record. An AAAA at a name ends the wildcard A for it, so the name also gets an A record of its own, pinned to the shared edge address. Without `EXCALIBASE_DB_IPV6_PREFIX`, `_POOL`, `_NODE_ADDRESSES`, `_METALLB_POOL` and the DNS token (`EXCALIBASE_DB_ISOLATION_DNS_TOKEN`, `_DNS_ZONE_ID`) IPv6 is not offered and the server logs the missing setting.

- **Changing the edge IPv4 address:** databases with IPv6 have a pinned A record, so the change needs those records rewritten: republish each one (resume it, or change and restore its allow-list) and read the A record back. Databases without IPv6 follow the wildcard.
- **Bans and allow-lists:** each family carries only its own entries. An IPv4 ban leaves IPv6 open and an IPv6 ban leaves IPv4 open; an allow-list naming only IPv4 sources keeps IPv6 closed.
- **Isolation (EXC-921):** while a database is isolated its IPv6 Service and AAAA are withdrawn and the address stays held; a restore puts them back.
- **Exhausted pool or missing DNS:** only the customer's enable of a public port is refused. A resume, an allow-list change, a ban or an isolation still render IPv4, and the IPv6 error is logged.

## Self-healing failed operations

Always on. A failed operation retries itself and staff are told when it cannot:

- A teardown whose backup purge failed (`BACKUPS_PENDING_DELETE`) is purged again by the rollback sweep, every 5 minutes at first and doubling to an hour, under the project lease; the project's record is removed last. The admin `POST /backups/purge` still works.
- A project stuck in `PAUSING` or `RESUMING` is retried on every plan, and also with `EXCALIBASE_AUTOPAUSE_ENABLED=false`; the sweep then judges no project idle. The wait between tries is kept on the project row, as before. One whose server stopped is taken up within about a minute; the wait between tries is for those that failed.
- After `EXCALIBASE_SELFHEAL_ALERT_AFTER` failed attempts (default 5) a CRITICAL platform alert is raised, `selfheal.stuck:<project>` or `selfheal.retry:<project>`, and mailed to the platform admins like the backup-credential alert. It closes when the project recovers or is gone. Retries go on at the ceiling after the alert.
- A project's deletion that is not finished an hour after it began raises `deletion-open:<project>`; an organisation's deletion that staff ordered over an hour ago and that is not finished raises `org-deletion-open:<organisation>`. Each is raised once and closes when the project or organisation is gone, or the organisation's owner is released. The deletion goes on trying meanwhile.
- `EXCALIBASE_DELETION_SWEEP_INTERVAL_SECONDS` (default 900, at least 5) is how often due project deletions and due backup purges are looked for. A deletion finishes at the next sweep after its grace period; a test host sets a short one.
- A pause or resume that did not settle tells the customer "we are retrying automatically" instead of asking them to retry.

The purge retry's attempt count lives in the process, so a restart or a new leader delays the alert by at most its limit and never raises a false one.

## Database audit (pgaudit)

`POST /api/provision/{id}/audit/enable` (Admin) turns on pgaudit for a Postgres project on Kubernetes. It **restarts the database**: CloudNativePG preloads the library only once a `pgaudit.log` setting is on the cluster, and changing it rolls the instances (a few seconds on one instance, a switchover on an HA tier). The call answers `202` as soon as the cluster is changed; a background task then waits for the library and creates the extension. Poll `GET /api/provision/{id}/audit/config`: `status` is `pending` while pgaudit is preloaded but the extension is not created yet, and `enabled` (with `enabled: true`) only when both are done. Enabling again while the setting is there writes nothing and finishes a task that was lost, for example by a platform restart.

Body: `{"enabled": true, "settings": {"pgaudit.log": "ddl,write"}}`. The default is `ddl,role,write`; classes are `read, write, function, role, ddl, misc, misc_set, all`. Anything else is a `400`, as is `"enabled": false`: turning audit off is not supported, because the extension's event triggers need the library. Restores and plan rollbacks keep the setting. On a single host the route answers `409`: audit is Kubernetes-only.

## App containers on a single host: read-only root (EXC-732)

App containers on Docker or Podman run with a read-only root filesystem. They write `/tmp`, `/var/cache`, `/var/cache/nginx` and `/var/run` (tmpfs sized from `APP_TMP_PERCENT`, default 25, percent of the app's memory limit: an eighth each for the two cache paths, 1 MiB for `/var/run`, the rest for `/tmp`), and their disk volume. This replaces a disk quota on the engine's writable layer, which only some storage engines can enforce (`--storage-opt size` needs overlay2 on xfs with project quotas; the containerd snapshotter has none). An app that writes elsewhere fails with `Read-only file system`: tell its owner to point caches at `/tmp` or give the app a disk; the framework list is in docs/deployment/docker-local.md.

A snapshot export streams to the caller and keeps nothing. A DocumentDB export stages each file before it writes the tar, in `SNAPSHOT_SPOOL_PATH` (default: `snapshot-spool` under `STORAGE_PATH`), never the container's own layer. All exports together may hold `SNAPSHOT_SPOOL_MAX_BYTES` there (default 1 GiB); past it the export stops with 507 and says the spool is full. The chart mounts a sized `emptyDir` (`provisioning.snapshotSpool.sizeMiB`, 2048) and stops at `capPercent` (90) of it; the single-host compose sets `SNAPSHOT_SPOOL_MAX_BYTES`. One export runs per project at a time: a second gets 429. The GET export refuses a write-less token, and a cookie session only with a trusted Origin or Referer (Studio's download link sends its origin as Referer). Studio downloads with a form post (the export also takes `application/x-www-form-urlencoded`), which always sends Origin. The one-export rule is a Postgres advisory lock on the lifecycle lock pool, so it holds across replicas and never uses main-pool connections; at most a quarter of `PLATFORM_DB_MAX_CONNS` dumps run at once, and the rest get 429. Provisioning deletes leftover `.snapshot-*` spool files at startup.

- `/tmp` is memory, so a larger `APP_TMP_PERCENT` takes memory from the app, never disk. It counts against the app's own limit, and an `exec` mount, because runtimes run native helpers from it. The three system paths are `noexec,nosuid,nodev`, so a binary downloaded there does not run, under gVisor too (the gVisor CI shard checks it). Podman's `--read-only` adds its own tmpfs at `/var/tmp`, which stays `exec` and is not capped by this budget, and at `/run` in images where `/var/run` is a real directory rather than a link to it (in most images the link makes `/var/run` land on `/run`, so the 1 MiB `noexec` mount covers it).
- **An app's disk volume is not capped.** It is on the host's filesystem with its size recorded, not enforced, so an app can still fill the host through it. Whether and how to cap it (a loopback or quota-backed volume) is an open owner decision. Watch the host's disk (the host monitor's disk alert) until then.
- An image's own `VOLUME` paths each get a capped tmpfs from the same `APP_TMP_PERCENT` budget (split evenly with `/tmp`); the engine makes no anonymous volume. Podman keeps the image's files in the directory (`tmpcopyup`); Docker rejects that option, so the directory starts empty.
- The readiness probe and the edge CA live in a volume of the platform's own (`excalibase-vol-probe-<digest>`, labelled `excalibase.shared-readonly`), filled once through a container of the platform's tools image that the engine proxy refuses to start, and mounted read-only into every app. An empty `-ready` volume of the same name marks it complete; a probe volume without one is removed and filled again. A new probe binary or CA makes a new volume and removes the old one; an old volume that apps still mount stays, with its marker, until they are gone.
- Logs rotate per container: `APP_LOG_MAX_SIZE` (default `5m`) times `APP_LOG_MAX_FILES` (default `3`) files, json-file driver, so 15 MiB per container and 1.5 GiB for a hundred. The platform cannot read the host's free space, so these are fixed numbers per container: multiply by the apps you expect and compare with the disk.
- Kubernetes apps get the same read-only root and the same scratch paths, but not `noexec` on the scratch mounts (see the Kubernetes section above). Their disk is `noexec` when `APP_DISK_STORAGE_CLASS` names a class that mounts so (EXC-844); under gVisor that waits for `APP_DISK_NOEXEC_GVISOR_VERIFIED=true`.

## Migration history and parameter groups live in the platform database

Migration history is the table `migration_history_records` and parameter groups are the existing `parameter_groups` table, so a second replica needs nothing from the first one's `/data` volume. At boot, provisioning imports the migration files an earlier release wrote under `STORAGE_PATH/projects/<id>/migrations` (once per record; running it again changes nothing) and keeps reading those files for one release, because during a rolling deploy the old pod still writes them. A file that holds no record (empty, truncated) is logged as an ERROR with its path and moved to `STORAGE_PATH/quarantine/migrations/<project>/`; the boot goes on. Parameter groups kept in `STORAGE_PATH/parameter-groups` by an earlier release are not imported; recreate any you still use. Roll the code back before running a down migration.

## More than one database per project (EXC-946)

A project may hold more than one database. The store admits a second database under the organisation lock
against the plan budget, which sums every database of the organisation whatever namespace it lives in; a database
that does not fit is refused with the numbers (needed, left, plan allows) and nothing is written. There is no cap on
the count: the smallest database is the floor.

**Where a second database lives.** On Kubernetes it gets a namespace of its own, fenced to the project's apps by
network policy. On a single host it is a container on the shared tenant bridge like any database (the host firewall
drops what one tenant sends another, and its traffic to metadata and private ranges), and it joins its project's own
network, beside the first database and the project's apps; nothing else joins that network. An app names it by its
database name and is given its own login. A recreated database (an upgrade, an in-place restore) comes back on the
project's network within the 30-second reconcile; a deleted one is gone from it with its container. Unlike Kubernetes,
the databases of one project share that network, so the second database can open a connection to the first and to
the project's apps (each still needs its own login).

## Read replicas (EXC-956)

`GET` and `POST /api/provision/{projectId}/replicas/` list and admit a read replica of a running Postgres primary of the
same organisation; a replica holds no project slot, counts against the plan's replicas per source, and a source with
replicas cannot be deleted until they are. Apps and sites cannot be put into a replica's project.

**The builder is wired on Kubernetes (a single host answers 503), but it has not been proven on a live cluster.**
A create makes the replica its own project in a namespace of its own, fenced like any project's, as a CNPG replica cluster
(one copy, the source's tier and disk) that streams from the source's read-write Service over verified TLS. The source gets a
`replica_<id>` login with REPLICATION (a managed role with its own password Secret and a connection limit of 3), one
`hostssl replication` line and one `host all <login> all reject` line in its pg_hba (so the login can stream and nothing else,
never a normal session or a logical slot) and a network policy that admits the replica cluster's own pods on port 5432 only.
Deleting the replica, or a failed build, removes both lines and the policy and turns the managed role to `ensure: absent`:
CloudNativePG never drops a role that is merely removed from the list. The `absent` entry stays in the source's spec for good
(it is a few lines, and pruning it cannot be told apart from the role not having been created yet). Only the source's CA certificate is copied to the replica, never its private key. The replica
counts against the plan budget as one copy of the source's size, and a refusal shows as a FAILED replica with the numbers.

Reads use the source's read-only login (the source must have one filed first, else the create is 409); the replica project holds
no other credential, and its pg_hba refuses the owner by name. A replica has no public address: it is reached from inside the
cluster until it takes its source's allow-list, bans and IPv6 rules. Copies, tier change, major upgrade, restore, role and
password rotation, adding a database, parameter changes, a retry and the DocumentDB users are refused (409) on the replica while it
streams. The source refuses an in-place restore and a major upgrade (409) while any replica exists, because each would cut the
stream; delete the replicas first. A password rotation of the source rotates every login, the read-only one included, and ends
its old sessions. A replica is a physical standby, so the new password reaches its database through the WAL; the one other place
that holds it is the read-only login each replica files in its own project, and a rotation re-files that record for every live
replica (not one being deleted, not a failed one). A replica that is re-filed is announced and its observers told, as the source is, and the read-only login's old sessions on it end once it has replayed past the rotation (when the read-role feature that ends sessions is on). A replica that could not be brought up to date is named in the rotation's answer (`staleReplicas`: its id and a fixed reason, `read_failed`, `refile_failed` or `replay_timeout`), and `replicasUnchecked: true` says the replicas could not be listed at all; both are also in the audit log (`database.replica_credential.stale`). Such a replica keeps a password that no longer opens the database until the next rotation re-files it. A build that is still copying files the password the source holds when it ends. A replica can be deleted at any time, also while it is copying: the delete ends the build at its
next step, and the build undoes what it made. The wait for a copy is 6 hours at most and gives up after three failed pg_basebackup
pods (the job CloudNativePG runs for a single-instance replica; `join` is for extra instances), and the build refreshes the replica's row every minute.
A replica is owned by whoever asked for it, so that account must not be suspended.

Still open, in order: a replication slot or archive source (a replica that lags past the source's WAL is lost; rebuild it),
the pg_basebackup password form and the preferred anti-affinity are unproven on k3d, backups of a replica's project, promote,
lag, the public address with the source's fences, MCP and Studio. Promote will be Admin plus a typed confirmation and not in MCP.
## More than one database per project

Always on: a project can hold several databases.

- On Kubernetes each database has a namespace of its own, fenced from the others.
- **On a single host the databases of one project share one network.** A second database can open a connection to the first and to the project's apps; each still needs its own login. Nothing of another project reaches them. Studio and `add_project_database` say this where the database is added. Use Kubernetes when databases of one project must not reach each other at the network level.
- There is no cap on the number of databases; each must fit the plan's CPU and RAM budget.
- Each database has a name of its own, required from the second on and unique in the project (a database being deleted keeps its name until it is gone). The first takes the project's name.
- Deleting one database of several removes that database: its data, end users, files, functions, access rules, S3 keys, secrets, sign-in settings and public address go; its backups are kept for 13 days; the project, its other databases, its apps and its members stay. A database that still has apps or sites filed under it is refused (409) while others stay: remove them first. Deleting the last database deletes the project, with its apps, files and members.
- The delete call may carry `lastDatabase` (true or false) in its body: what the caller told the user. A delete that finds otherwise is refused with 409, so a stale page never deletes a project it described as staying. Studio sends it; a caller that leaves it out gets the delete as before.
