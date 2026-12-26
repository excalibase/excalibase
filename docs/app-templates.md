# Templates: a set of apps, disks and variables in one deploy (EXC-526)

A template declares one or more Containers apps: their images, ports, disks, start arguments and variables. Deploying it into a project creates all of them, each with its first deploy recorded, or none of them; the deploys run after the answer.

Studio: a project's **Containers → Templates**. API: `GET /api/projects/{projectId}/app-templates/` (any member) lists every template with what it costs this project; `GET .../app-templates/{templateId}` adds the template's source; `POST .../app-templates/{templateId}/deploy` (Developer and up) deploys it.

Only the built-in templates exist for now. They ship inside the server binary (read-only), and a built-in that does not parse stops the server at start. Customer-uploaded templates are not offered.

## Built-in templates

| id | What it creates | Needs |
|----|-----------------|-------|
| `redis` | `redis`: a Redis-compatible cache, Valkey 9.0 (BSD-3-Clause), as an internal service on `redis:6379`, 1Gi disk at `/data` (append-only file), password generated on deploy | private network |
| `web-redis` | `redis` as above, plus `web`: a public web app (placeholder image nginx-unprivileged 1.27 on 8080) with `REDIS_HOST`, `REDIS_PORT`, `REDIS_PASSWORD`, `REDIS_URL` | private network |
| `web-postgres` | `web`: a public web app with `DATABASE_URL` pointing at the project's database | the project's database, ready |
| `storefront-demo` | `redis` as above, plus `storefront`: the demo store (`excalibase/storefront-demo` on 8080, health check `/healthz`) with `REDIS_URL`. Its setup script (excalibase-sdk-js `examples/storefront`, also `node setup/setup.mjs` in the image) then creates the tables, permissions, tracked function, realtime, demo accounts and publishable key through the platform's APIs, sets the store's `EXCALIBASE_*` variables and redeploys it | private network; a Postgres database for the setup |

## Service catalog (flag `templatecatalog`, EXC-669)

With the flag on, the Templates page lists self-managed services after the starters. Off, they answer as unknown templates (404).

| id | What it creates | Needs |
|----|-----------------|-------|
| `valkey` | `valkey`: Valkey 9.0 (BSD-3-Clause, Redis-compatible) on `valkey:6379`, 1Gi disk, password generated; `VALKEY_URL` shown once | private network |
| `rabbitmq` | `rabbitmq`: RabbitMQ 4.2 (MPL-2.0) on `rabbitmq:5672`, 1Gi disk, password generated; `RABBITMQ_URL` shown once | private network; 1Gi memory per app (STANDARD and up) |
| `cloudflare-tunnel` | `cloudflared`: your own Cloudflare Tunnel connector (Apache-2.0), dials out only; the tunnel token is typed in on deploy. Also needs the flag `tunneltemplate`. Guide: [cloudflare-tunnel.md](cloudflare-tunnel.md) | a vault; no private network |

You run these services: Excalibase does not back them up, upgrade them or watch them. A disk is kept across deploys, pause and resume, and is deleted with its app. It has no backup and lives on one server: if that server is lost, its files are gone, so keep a copy of important files in your database or file storage. To upgrade, change the app's image and redeploy. For a MongoDB-compatible database use a DocumentDB project; real MongoDB is an image you deploy and manage yourself.

Images are pinned by digest. The `web` image is a placeholder: change the app's image to your own after the deploy. The storefront image is published by the `Publish the storefront demo image` workflow from a commit on excalibase-sdk-js main; a new build means a new digest here.

## Format (`excalibase.template/v1`)

```yaml
format: excalibase.template/v1   # the only version read
id: web-redis                    # 2-50 lowercase letters, digits, hyphens
name: Web app + Redis starter    # 1-80 characters
summary: One line.               # 1-200 characters
category: starter                # starter, database, cache, queue, search, monitoring, analytics or network
license: BSD-3-Clause            # optional, up to 80 characters; built-ins must set both
description: Longer text.        # optional, up to 4000 characters
feature: tunneltemplate          # optional: shown only while this flag is on too
inputs:                          # optional, at most 5: values the deployer types in on deploy
  - name: TUNNEL_TOKEN           # upper-case letters, digits, underscores
    label: Tunnel token          # 1-80 characters
    description: Where to find it.   # optional, up to 400 characters
apps:                            # 1-20 apps
  - name: redis                  # the app name, also its host name in the project
    image: redis@sha256:...      # an explicit tag or digest; a bare name is refused
    internal: true               # an internal service: no HTTP port, no URL
    internalPorts: [6379]        # TCP, 1024-65535, at most 8
    replicas: 1                  # required, 0-3 (and within the plan)
    minMemory: 1Gi               # optional: refused on a plan whose per-app memory is less
    egress: cloudflare-tunnel    # optional: only Cloudflare's tunnel edge and the project's databases
    args: ["--requirepass", "$(REDIS_PASSWORD)"]   # replace the image's CMD
    disk: {mountPath: /data, size: 1Gi}             # one disk, within the plan's cap
    env:
      - name: REDIS_PASSWORD
        value: "${{ secret(32) }}"
  - name: web
    image: nginxinc/nginx-unprivileged@sha256:...
    port: 8080                   # a public web app's HTTP port
    healthCheckPath: /           # optional
    replicas: 1
    env:
      - name: REDIS_URL
        value: "redis://:${{ apps.redis.env.REDIS_PASSWORD }}@${{ apps.redis.host }}:${{ apps.redis.port }}/0"
```

Unknown fields are refused, so a template cannot ask for anything the format has no word for (host paths, privileges, other namespaces). Every app is checked by the same rules as an app created through the API (names, images, ports, disk mount paths, arguments, variable names and sizes).

### Values

A variable's value is text with `${{ ... }}` expressions:

| Expression | Resolves to |
|------------|-------------|
| `${{ secret(n) }}` | n random characters (16-128, letters and digits, from `crypto/rand`), drawn once per occurrence on deploy |
| `${{ db.VAR }}` | the project's database: `DATABASE_URL`, `PGHOST`, `PGPORT`, `PGDATABASE`, `PGUSER` or `PGPASSWORD`. Must be the whole value; stored as a reference and resolved at each deploy, like a reference made in Studio |
| `${{ input.NAME }}` | the value the deployer typed in for that declared input (1-4096 printable characters, no spaces); every declared input must be used. Stored as a secret, never shown again, never `showOnce` |
| `${{ apps.<name>.host }}` | the app's host name inside the project (its name) |
| `${{ apps.<name>.port }}` | an internal service's first internal port, or 80 (the Service's HTTP port) for a public web app |
| `${{ apps.<name>.env.VAR }}` | the value another app's variable resolves to; that variable may not itself read another app's variable or the database |

A variable with `showOnce: true` whose value is generated is returned once in the deploy's answer (`credentials`, sent with `Cache-Control: no-store`); Studio shows it with a warning that it cannot be shown again. It is how an app of your own gets a generated password.

A value holding anything generated (`secret(n)`, or another app's generated value) is stored as a **secret** of the app: in the vault under the app's own prefix, never in the app record, the template, a response, the log or the Deployment spec (the pod gets it from the app's Secret). Everything else is a plain value. `args` may name a variable as `$(VAR)`; Kubernetes fills it in from the container's environment, so a password passed on the command line is not written into the spec either. On a single host (Docker or Podman) the runtime expands it by the same rules (`$$` is a literal `$`; an unknown name stays as written).

## Deploy: the apps all or nothing, then their first deploys

Before anything is created, the deploy checks, and refuses with **409** listing every reason:

- the plan's app count: apps held + apps in the template ≤ the plan's `maxApps` (FREE 2, STANDARD 5, ENTERPRISE 20);
- no app name the project already holds;
- each disk within the plan's app-disk cap;
- the project's database is ready, if a value references it;
- a vault exists, if the template generates secrets or takes inputs;
- the private network rule (below);
- CPU and memory: all the template's apps together fit the cluster at the plan's size (the same admission a single deploy uses, counting other apps' rollouts in flight), on a node that runs the app sandbox;
- the platform storage budget holds the template's disks together.

A missing, empty, oversized or unknown input is refused with **400**, naming the input and never its value.

Then, in order: turn on the private network (if needed), store each app's generated secrets and create the app, then record each app's first deploy as pending. If any of these fails, what the deploy made is removed in reverse (apps with their deploys and secrets, then the private network it turned on) and the answer names the step that failed: 409 when the project's state refused it (a name or app slot taken meanwhile), 500 when the platform failed (vault, store, cluster). The rollback waits up to about 30 seconds for another operation holding an app or the project. If the removal itself cannot finish, the answer is 500 naming what is left.

Once every app has its pending deploy the answer is **202** with the apps (each with its `deployId` and `deployStatus: "pending"`), the `credentials` shown once and `acceptedAt`. The deploys then run after the answer, one app after another: preparing a new disk, applying the workload, the rollout. A new disk alone can take longer than a request should wait (EXC-669). A deploy that fails is that app's failed deploy, with its reason; nothing is removed, so the apps stay to read, fix and deploy again. If the control plane restarts before a deploy ran, the rollout sweeper ends that pending deploy as failed. Studio follows each app's first deploy under the template until it runs or fails, for up to 15 minutes, then points at the app. One template deploy runs at a time per project, until its first deploys have run; it does not lock the project against a pause or deletion started meanwhile.

## Private network

A template needs the project's private network (EXC-524) when it has an internal service or one app reaches another by `host` or `port`. If the network is off, the deploy turns it on, and that needs:

- an org admin or owner (the same rule as `PUT .../app-network`; a developer gets **403**), and
- an explicit `{"confirmPrivateNetwork": true}` in the body (without it: 409 with `"code": "confirm_private_network"`). Studio asks for this confirmation.

A template whose apps only share a generated value leaves the network alone.

On a single host a project's apps always share its network, so there is nothing to turn on or confirm. Each app answers to its bare name there too (`redis`, `valkey`), as a Service name does on Kubernetes.

## Where an app may write

An app's root filesystem is read-only: it may write `/tmp` (a size-capped, in-memory directory), any `VOLUME` its image declares (also capped and in memory, so empty after a restart) and its own disk, and nothing else (EXC-732). Give an app a disk for anything that must last. The templates above are built for that: the Valkey and RabbitMQ apps keep their data on their disk, and the nginx `web` placeholder uses `/tmp`. An image of your own that writes elsewhere (Next.js `.next/cache`, Python `__pycache__`, stock nginx's `/var/cache/nginx`) must be pointed at `/tmp` or given a disk; see "Apps (containers)" in [docker-local.md](deployment/docker-local.md#apps-containers).

