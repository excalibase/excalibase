# Single host: Docker

The platform on one machine with Docker, from the bundle in
[`deploy/single-host/`](../../deploy/single-host/). Rootless Podman runs the
same bundle; see [podman.md](./podman.md).

Use this when you want Excalibase on one VPS or server you control, without
Kubernetes. Kubernetes (the `platform-aio` chart, matrix 1) stays the primary
install: per-project namespaces, NetworkPolicies, gVisor and HA are Kubernetes
features. A single-node Kubernetes (k3s, RKE2, k0s) is the way to get those on
one machine.

## What runs

| Service | Published | Networks | Role |
|---|---|---|---|
| `edge` (Caddy) | **80, 443** | edge, dataplane | HTTPS for `studio.<domain>`, `api.<domain>` and `files.<domain>` |
| `studio` | no | edge | Studio SPA; proxies `/api` to provisioning |
| `provisioning` | no | platform, engine, tenants, edge | control plane |
| `engine-proxy` | no | engine | holds the Docker socket; forwards only what provisioning needs |
| `auth`, `graphql` | no | platform, dataplane, tenants | data plane: every project at `/{projectId}/graphql`, `/{projectId}/api/v1`, `/auth/{org}/{projectId}` |
| `postgres`, `nats` | no | platform | the platform's own state, change events |
| `objectstore` (RustFS) | no | platform, dataplane | project backups and customer files (EXC-578) |
| `bootstrap`, `preflight`, `objectstore-setup`, `platform-db-role` | no | platform / none | one-shot: first admin + service tokens; secret check; buckets and keys; the platform database's role |

Only the edge is published. `platform`, `engine` and `dataplane` are internal
networks with no route in or out. Tenant databases join `excalibase-tenants`
and publish their port on `127.0.0.1` only.

### The platform database's role

Provisioning connects to `postgres` as `platform`, a role that owns the database and is no
superuser (EXC-910). The one-shot `platform-db-role` makes it on every start: it keeps a random
password on the `excalibase-platform-db-creds` volume, which only provisioning mounts (read-only),
and the bootstrap superuser `excalibase` stays with `postgres` and that one-shot. An install made
before this needs nothing from you: the first start after the upgrade hands the objects the
superuser built to `platform`. Admin work still goes through the superuser:
`docker exec excalibase-postgres psql -U excalibase -d excalibase_platform`.

### The engine socket

Holding the Docker socket is root on the host, so provisioning does not get it.
`engine-proxy` holds it and answers provisioning's calls only:

- container create, start, stop, inspect, delete, file copy and `exec`, and
  only on containers labelled `excalibase.managed=true` — the platform's own
  containers cannot be stopped, exec'd into or removed through it;
- a create is refused if it asks for privileged mode, added capabilities,
  host paths (binds, bind mounts, volume driver options), devices, host
  namespaces (pid, ipc, uts, user, cgroup, network), unconfined security
  profiles, sysctls, another container's volumes, a network other than
  `excalibase-tenants`, a port on any address but `127.0.0.1`, or any
  HostConfig field the proxy does not know;
- a request body is refused if any object in it names a key twice, even in
  another case (`"Type"` and `"type"`): the engine would read a different one
  than the proxy checked (label or port keys that differ only in case are
  refused too). The engine gets the proxy's own encoding of the
  body it checked, never the caller's bytes;
- image pulls are allowed; listing containers, networks, volumes, builds,
  swarm and everything else is refused.

A compromised provisioning can therefore start tenant-shaped containers but
cannot reach the host through the engine.

## Prerequisites

- Linux host with Docker Engine 24+ and the Compose plugin (`docker compose version`; 2.20 or newer with the app registry).
- A DNS name pointing at the host with three records: `studio.<domain>`,
  `api.<domain>` and `files.<domain>` (a wildcard `*.<domain>` works). Ports 80 and 443 reachable
  from the internet for Let's Encrypt. For a trial on your own machine use
  `localhost`: browsers resolve `*.localhost` to the machine, and the edge uses
  its own CA (your browser will warn until you trust it).
- Nothing for backups to start with: the bundled object store holds them.
  For disaster recovery an S3-compatible bucket off this machine (Cloudflare
  R2, Backblaze B2, AWS S3) is better; see [Object storage](#object-storage).
- 4 CPU / 8 GiB RAM is comfortable for the platform plus a few projects.

## Install

```bash
git clone https://github.com/excalibase/excalibase.git
cd excalibase/deploy/single-host
./init.sh --domain example.com --admin-email <your-email>
```

`init.sh` writes `.env` (mode 600): random 64-hex secrets
(`POSTGRES_PASSWORD`, `SETUP_TOKEN`, and the object store's
`OBJECTSTORE_ROOT_SECRET`, `OBJECTSTORE_BACKUPS_SECRET`,
`OBJECTSTORE_FILES_SECRET`), where browsers open file links
(`FILES_PUBLIC_URL`), the domain, how
certificates are obtained (`EXCALIBASE_TLS`: your address for Let's Encrypt, or
`internal` for `localhost`), who may open Studio (`STUDIO_ALLOW_CIDRS`, default
everyone — narrow it with `--studio-allow "203.0.113.0/24"`; the edge sees an app calling a
public hostname on this host as `10.203.250.1`, and one sharing its network by the project's own
subnet, so a range covering either, such as `10.0.0.0/8`, lets apps reach Studio's sign-in), and the engine
socket and its group. It refuses to overwrite an existing `.env`: the database
was created with those secrets.

On a public domain `<your-email>` must be a mailbox of yours: certificates are
registered to it, and `init.sh` refuses example and reserved addresses
(`you@example.com`, `*.test`) because certificate authorities do. If Studio has
no certificate after `up -d`, the edge's log says why:
`docker logs excalibase-edge` (`podman logs excalibase-edge`).

`--manual-unseal` makes the vault start sealed after every restart and keeps
its key off the host; see [Manual vault unseal](#manual-vault-unseal).

Optional: email for invitations and password resets — `EMAIL_PROVIDER=smtp`
with `SMTP_HOST`, `SMTP_PORT`, `SMTP_TLS` (`starttls`, `tls` or `none`),
`SMTP_USERNAME` and `SMTP_PASSWORD` (see [self-host.md](./self-host.md#email-through-your-own-smtp-relay));
`EMAIL_PROVIDER=ses` with `SES_ACCESS_KEY_ID`, `SES_SECRET_ACCESS_KEY` and
`SES_REGION`; or `EMAIL_PROVIDER=resend` with `RESEND_API_KEY`. Set
`EMAIL_FROM_ADDRESS` (and optionally `EMAIL_FROM_NAME`) to an address your
provider may send as. Without it email is off: invitations and resets cannot be
sent, and nobody but the first admin can sign up with an email address and
password: every such sign-up, with an invitation or without, is answered `503`.

Start it:

```bash
docker compose up -d
docker compose logs bootstrap      # the first admin's generated password, printed once
```

Open `https://studio.<domain>` and sign in as `admin` with that password. The
first sign-in asks you to set up two-step sign-in (an authenticator app) before
anything else; see [Two-step sign-in](../studio-two-step-sign-in.md).

The bootstrap service does not use your password. It signs its calls with a
token of its own (the `svc-bootstrap` service account, which may only manage
the platform services' tokens). `platform-db-role` makes it, only `provisioning`
and `bootstrap` mount its volume, and it is never in `.env`. Upgrading needs
nothing from you: `docker compose up -d` with the new bundle makes it. If the
bootstrap log says provisioning does not accept it, run
`docker compose up -d --force-recreate provisioning bootstrap`. To replace it:

```bash
docker compose rm -sf provisioning bootstrap platform-db-role
docker volume rm excalibase-platform-bootstrap-token
docker compose up -d
```

The old one stops working. Going back to 1.10.0 with two-step sign-in set up
and `ADMIN_PASSWORD` in `.env` stops its bootstrap: remove `ADMIN_PASSWORD`
first.

Create a project; its API is `https://api.<domain>/<projectId>/graphql` and
`https://api.<domain>/<projectId>/api/v1/<table>`. Each project's database is a
container named `excalibase-<projectId>-postgres` with the tier's memory and
CPU; its port is published on `127.0.0.1` only (reach it from elsewhere with an
SSH tunnel).

### Settings

| `.env` | Default | Meaning |
|---|---|---|
| `EDGE_BIND_ADDRESS` | `0.0.0.0` | Host address the edge listens on |
| `EDGE_HTTP_PORT` / `EDGE_HTTPS_PORT` | `80` / `443` | Host ports of the edge |
| `REGISTRATION_MODE` | `invite` | `open` lets anyone who reaches Studio sign up (needs email, as every sign-up does) |
| `ADMIN_PASSWORD` | generated | First admin's password (12+ characters), used only to create that admin |
| `TAG` | the release this bundle came with (`1.10.0`) | Image tag of the platform services; set it to move to another release |
| `AIO_EDGE_SUBNET` / `AIO_DATAPLANE_SUBNET` | `10.203.250.0/28` / `10.203.250.16/28` | Change if they clash with your network |

### MySQL projects: asynchronous I/O slots

Every MySQL server takes a share of the host's `fs.aio-max-nr` when it starts. The kernel's default of 65536
fills at a few dozen servers, and the next one does not start (`io_setup() failed with EAGAIN` in its log), however
much memory is free. As root on the host (skip it if `sysctl fs.aio-max-nr` already shows more):

```bash
echo "fs.aio-max-nr = 1048576" > /etc/sysctl.d/90-excalibase-aio.conf
sysctl -p /etc/sysctl.d/90-excalibase-aio.conf
```

Nothing needs a restart. Podman hosts need the same.

## Object storage

The `objectstore` service ([RustFS](https://github.com/rustfs/rustfs),
Apache-2.0, pinned by digest) holds two buckets, each with its own key:
`excalibase-backups` (project backups) and `excalibase-storage` (customer
files, Studio Storage). `objectstore-setup` creates the buckets, one user per
bucket whose policy covers that bucket alone, and the file bucket's CORS; its
log ends with `OBJECT STORE READY`. The root key is used by that one-shot only.

- It is never published to customers. File links are on `api.<domain>` and
  provisioning reads the store itself; the edge still serves `excalibase-storage`
  at `https://files.<domain>` for links made before this change. Tenant
  containers cannot reach the store.
- Its data is in the `excalibase-platform-objectstore` volume, on the same
  disk as the databases. A lost disk loses the backups too: copy the volume
  off the host, or send backups to an outside bucket.
- Keep the image at 1.0.2 or newer: RustFS 1.0.1 and older let a key limited
  to one prefix act outside it and serve WebDAV/FTP/SFTP outside bucket
  policies. An existing volume upgrades in place; copy it first if you want a
  way back.

To use an outside bucket instead, set all of these in `.env` and run
`docker compose up -d` again:

```bash
BACKUP_DEFAULT_ACCESS_KEY_ID=...
BACKUP_DEFAULT_SECRET_ACCESS_KEY=...
BACKUP_DEFAULT_ENDPOINT=https://<account>.r2.cloudflarestorage.com
BACKUP_DEFAULT_BUCKET=excalibase-backups
BACKUP_DEFAULT_REGION=auto
# Customer files likewise: STORAGE_ACCESS_KEY_ID, STORAGE_SECRET_ACCESS_KEY,
# STORAGE_ENDPOINT (an address browsers reach), STORAGE_BUCKET, STORAGE_REGION,
# and STORAGE_INTERNAL_ENDPOINT= (empty: provisioning uses STORAGE_ENDPOINT too).
```

| `.env` | Default | Meaning |
|---|---|---|
| `FILES_PUBLIC_URL` | `https://files.<domain>` (init.sh) | The bundled store's address for provisioning's own calls; no link a customer gets names it |
| `API_PUBLIC_ORIGIN` | `https://api.<domain>` (init.sh, with the edge port when moved) | The origin of every file link; Studio's page policy allows uploads to it |
| `FILES_CORS_ORIGINS` | `*` | Origins allowed to use file links from a browser |

## Manual vault unseal

By default provisioning keeps the vault's unseal key in its volume and unseals
itself. With `./init.sh ... --manual-unseal` (or `VAULT_UNSEAL_PROVIDER=manual`
in `.env` before the first start) the key is never stored on the host:

1. After `docker compose up -d` the bootstrap log says the vault is
   uninitialized. Open `https://studio.<domain>`: the setup screen asks you to
   sign in as `admin` (the password is in that log), then initializes the vault.
   Save the key it shows once (a password manager, or shares split among people)
   before you confirm. Studio then asks you to set up two-step sign-in, whose
   secret is kept in the vault.

   With the 1.10.0 images the setup screen cannot do this; initialize from any
   machine that reaches Studio instead:

   ```bash
   TOKEN=$(curl -s https://studio.<domain>/api/auth/login -H 'X-Return-Session-Token: true' \
     -H 'Content-Type: application/json' -d '{"username":"admin","password":"<password>"}' | jq -r .token)
   curl -s -X POST https://studio.<domain>/api/vault/init -H "Authorization: Bearer $TOKEN" \
     -H 'Content-Type: application/json' -d '{"shares":1,"threshold":1}'
   ```

2. After every restart of provisioning (upgrade, reboot) the vault is sealed:
   Studio shows the unseal screen, `auth` waits and logs `the vault is sealed`,
   and project APIs answer errors until an admin unseals it, in Studio or with
   `docker exec -it excalibase-provisioning excalibase-provisioning vault unseal`
   (it asks for an admin token and the key without echo; `vault status` shows
   the state).

Authenticator codes cannot be checked while the vault is sealed: sign in with
one of your two-step recovery codes to unseal it in Studio. Setting up two-step
sign-in gives 10, each works once, and every unseal after a restart that needs a
new sign-in uses one. Keep them at hand, and make new ones on your account's security page
(**Regenerate recovery codes**) before they run out.

### A token that only unlocks

Make this **before you need it**: a sealed vault cannot check an authenticator
code, and without a recovery code an admin with two-step sign-in cannot sign in
to unseal. A token holding `vault:unseal` does the unseal call and nothing else.
Only a platform admin can make one. With `$STUDIO` and a session token `$TOKEN`
from a fresh sign-in (the commands below show both):

```bash
ID=$(curl -s -X POST $STUDIO/api/admin/service-accounts -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name":"unlock-vault"}' | jq -r .id)
curl -s -X POST $STUDIO/api/auth/tokens -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d "{\"name\":\"unlock-vault\",\"expiresIn\":\"never\",\"userId\":\"$ID\",\"permissions\":[\"vault:unseal\"]}" | jq -r .token
```

It is shown once. Keep it in a password manager, off the server and apart from
the unseal key. After a restart, run
`docker exec -it excalibase-provisioning excalibase-provisioning vault unseal`
and give it this token and then the key. Once the vault is open you can sign in
with your authenticator again, and make new recovery codes on your account's
security page.

To take the token back, delete its service account by **name** (an id answers 404
and the token stays valid), then check that the token is gone, `401` here:

```bash
curl -s -X DELETE $STUDIO/api/admin/service-accounts/unlock-vault -H "Authorization: Bearer $TOKEN"
curl -s -o /dev/null -w '%{http_code}\n' $STUDIO/api/auth/me -H "Authorization: Bearer <the unlock token>"
```

Unseals made with it are in the audit log under the service account's name.

**Lost the key before you saved it** (the page was closed or reloaded)? While
the vault is still open, that is before provisioning restarts, an admin who has
finished setting up two-step sign-in can make a new one; the old one stops
working. It takes a session token from a fresh sign-in (access tokens made in
Studio are not accepted):

```bash
STUDIO=https://studio.<domain>
MFA=$(curl -s $STUDIO/api/auth/login -H 'X-Return-Session-Token: true' -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"<password>"}' | jq -r .mfaToken)
TOKEN=$(curl -s $STUDIO/api/auth/login/mfa -H 'X-Return-Session-Token: true' -H 'Content-Type: application/json' \
  -d "{\"mfaToken\":\"$MFA\",\"code\":\"<code from your authenticator app>\"}" | jq -r .token)
curl -s -X POST $STUDIO/api/vault/rekey -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"shares":1,"threshold":1}'
```

Do not restart anything before you hold the new key. Once the vault is sealed
there is no way to get one.

Lose every copy of the key and the vault, with the projects' credentials in
it, cannot be recovered. Unseal attempts are limited to 10 a minute per address
and recorded in the audit log, without the key.

## Apps (containers)

Containers (app hosting) run on the same host when the install asks for them
(ADR 0039). Studio and the API are the ones a Kubernetes install has: deploy an
image, open it at its hostname over HTTPS, read logs, redeploy and roll back,
pause, resume, delete, a disk, custom domains.

```bash
# gVisor (recommended): apps run under runsc, a user-space kernel.
# Debian/Ubuntu, from gVisor's apt repository (others: https://gvisor.dev/docs/user_guide/install/)
curl -fsSL https://gvisor.dev/archive.key | sudo gpg --dearmor -o /usr/share/keyrings/gvisor-archive-keyring.gpg
echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/gvisor-archive-keyring.gpg] https://storage.googleapis.com/gvisor/releases release main" \
  | sudo tee /etc/apt/sources.list.d/gvisor.list
sudo apt-get update && sudo apt-get install -y runsc
# --network=host: apps find their database by name through Docker's resolver,
# which gVisor's own network stack cannot reach. Provisioning checks it at startup.
sudo runsc install -- --network=host && sudo systemctl restart docker
docker info | grep runsc              # must list it

./init.sh --domain example.com --admin-email <your-email> --apps
# point *.apps.example.com at this host (a wildcard DNS record), then
docker compose up -d
```

`--app-domain run.example.org` serves apps elsewhere than `apps.<domain>`.
Without gVisor provisioning refuses to start with apps on and says so;
`--app-sandbox none` (`APP_SANDBOX_RUNTIME=none`) runs apps without it, with
every capability dropped but `NET_BIND_SERVICE` and the five an image needs to
step down from root to its own user (`CHOWN`, `DAC_OVERRIDE`, `FOWNER`, `SETUID`,
`SETGID`): their code then shares the
host's kernel directly. Choose it only for code you trust.

Each app is a container named `excalibase-app-...`, labelled
`excalibase.managed=true`, at the plan's memory and CPU, no swap, at most 1024
processes, `no-new-privileges`, no published port and no host path. The edge
serves `https://<app>-<project>.<app domain>` with a certificate of its own for
each host (Let's Encrypt for a public domain, its own CA for `localhost`). Studio shows a host or custom domain as
issued once the edge serves a certificate for it that a browser would accept;
with the edge's own CA (`EXCALIBASE_TLS=internal`), as soon as it is routed.

| | Kubernetes | Single host |
|---|---|---|
| Sandbox | gVisor RuntimeClass | gVisor `runsc` with `--network=host` (gVisor's syscall sandbox; sockets use the host kernel's network stack inside the app's namespace), or the opt-out |
| Between projects | NetworkPolicy | one internal network per project (`excalibase-net-<project>`): only its apps, its database and the edge are on it |
| Between a project's apps | closed until the project turns its private network on | always open: they share the project's network, and the private-network switch is not offered |
| Internet from an app | allowed, private ranges denied | none; `APP_EGRESS=internet` in `.env` gives every project's network a route out, private ranges denied by the host firewall (rootless Podman: not denied, see below) |
| The host's own services | not reachable | not reachable on Docker 28 or later without egress (see Host isolation) |
| Disk | a volume of the size asked | a named volume (`excalibase-vol-...`) on the host's disk; the size is recorded, not enforced by the filesystem |
| Root filesystem | writable | read-only; `/tmp` is a memory-backed tmpfs capped at `APP_TMP_PERCENT` of the memory limit; the app's disk is the other place it writes (see below) |
| Readiness | kubelet probe | the platform's probe, read from a read-only volume of the platform's, on the app's health check path |
| Rollout | rolling update; with a disk, recreate | the same: new containers beside the old, the route moves when they are ready |
| Certificates | cert-manager | the edge, one per hostname |
| Copies | up to the plan's | one host: a plan with more copies is refused |

**What an app may write (EXC-732).** An app's root filesystem is read-only, so
what it writes cannot fill the host's disk through the engine's writable layer,
on any storage engine (overlay2, the containerd snapshotter, btrfs, ZFS) and
under gVisor alike; no `--storage-opt` quota is needed. **The app's own disk
is not capped by this**: its size is recorded, not enforced, so an app can
still fill the host through it until that is capped (an open decision). An app
may write only:

- `/tmp`, a tmpfs of `APP_TMP_PERCENT` percent (default 25) of the app's memory
  limit. It is memory, not disk: the kernel refuses writes past its size
  (`No space left on device`), it is charged to the app's own memory limit and
  gone at every restart. It is mounted `exec`, because runtimes unpack and run
  native helpers from it (sqlite-jdbc, Netty).
- the app's **disk**, at the path it was given (`/data` in the templates). Its
  size is recorded, not enforced by the filesystem (see the Disk row above).

Writes anywhere else fail with `Read-only file system`. Common cases:

| Framework | Set it to write under `/tmp` |
|---|---|
| Next.js | `.next/cache` is written at run time: build it into the image, or point the cache at `/tmp` (`cacheHandler`, or `NEXT_CACHE_DIR` in your server) |
| Python | `PYTHONDONTWRITEBYTECODE=1`, or `PYTHONPYCACHEPREFIX=/tmp/pycache` |
| Node | `npm_config_cache=/tmp/.npm`, `HOME=/tmp` for tools that write dotfiles |
| nginx | the `nginx-unprivileged` image already uses `/tmp` for its pid and temp files; stock `nginx` writes `/var/cache/nginx` and `/run` and will fail |
| Java | `-Djava.io.tmpdir=/tmp` (the default), no writes to the working directory |
| Uploads, SQLite, caches that must last | the app's disk, not `/tmp` |

An image's own `VOLUME` paths (Valkey's and RabbitMQ's declare them) are not left
to the engine, which would make each an anonymous, writable, uncapped volume on
the host's disk. Each gets a tmpfs of its own, `exec`, sized from the same
`APP_TMP_PERCENT` budget: the budget is split evenly between `/tmp` and the
image's volumes. A path the app's own disk is mounted at keeps the disk. On
Podman the image's files in that directory are copied up into the tmpfs
(`tmpcopyup`); Docker rejects the option, so there the tmpfs starts empty and
hides any file the image put in the directory. Data in an image volume is gone
at every restart: give the app a disk at that path to keep it.

**Logs (EXC-732).** Each app container's log is rotated: `APP_LOG_MAX_SIZE`
(default `5m`) per file, `APP_LOG_MAX_FILES` (default `3`) files, json-file
driver. One container holds at most size times files, 15 MiB by default, so a
hundred app containers hold at most 1.5 GiB of log between them. Size it
against your host: containers times size times files, a fixed number per
container because the host's free space is not known to the platform.

```bash
docker ps --filter label=excalibase.component=app    # running apps
docker network ls --filter label=excalibase.managed=true
docker volume ls --filter label=excalibase.managed=true
docker compose exec edge ls /etc/caddy/apps            # one route file per app
```

**Host isolation (EXC-676).** A bridge network normally has an address on the
host, and a container can connect through it to anything listening on all of
the host's addresses (sshd, a local database), internal network or not. On
Docker 28 or later provisioning makes project networks with no address on the
host (`com.docker.network.bridge.gateway_mode_ipv4=isolated`, and `_ipv6` for
a daemon that enables IPv6 by default); containers on a network still reach
each other and the edge reaches its apps by name. It checks this at start and
logs `WARN: app networks: ...` where it cannot hold:

- Docker before 28: upgrade, or drop new connections from container bridges to
  the host:

  ```bash
  iptables  -I INPUT -i br-+ -m conntrack ! --ctstate ESTABLISHED,RELATED -j DROP
  ip6tables -I INPUT -i br-+ -m conntrack ! --ctstate ESTABLISHED,RELATED -j DROP
  ```

  This covers every Docker network on the host, the bundle's own included
  (nothing in the bundle connects to the host; anything else of yours using
  `host-gateway` would stop working). Persist the rules (`iptables-persistent`,
  or your firewalld/nftables setup): they are gone after a reboot.
- `APP_EGRESS=internet`: an isolated gateway cannot route out, so egress
  networks keep their address on the host. The host firewall guards them, see below.

**Egress and the host firewall (EXC-687).** With `APP_EGRESS=internet`, or on Docker
before 28, project bridges are named `exnet<hash>`. The firewall holds one rule on the
wildcard `exnet+`, in place before any such bridge exists, so a new bridge is guarded from
its first packet with no reconcile. From those bridges:

| Destination | With the firewall |
|---|---|
| The internet | allowed |
| Its own project's apps and database | allowed |
| The host, on any of its addresses | dropped, except DNS |
| Cloud metadata, private, CGNAT, link-local, loopback, multicast and reserved ranges, Azure's 168.63.129.16 | dropped, except DNS to the host's resolvers |
| What the edge publishes on 80 and 443 | allowed, as from anywhere: an app can call a public hostname on this host |
| Any other published port on this host | dropped |
| Other projects | dropped by the firewall itself, so a flushed ruleset (nftables restarted) does not open them |
| `APP_EGRESS_EXTRA_DENY_CIDRS` (IPv4 only, as provisioning reads it; preflight refuses an IPv6 entry) | dropped, on Docker 29 and later the edge's published ports too if the list covers the host's address |

The firewall never loads `br_netfilter` itself: it writes the same-project pass only while Docker or the admin has already loaded it, and re-reads that on every pass.

**Tenant databases of different projects (EXC-683).** Every project's database container sits on
one Docker network, `excalibase-tenants`, so without a rule one project's database could open a
TCP connection to another's. The firewall drops it: on that bridge only the platform's own
containers (provisioning, auth, graphql, named by the engine proxy's `PROXY_TENANT_MEMBERS`) and
each project's CDC watcher open connections to a database, and a database opens none to them (their
replies pass). The engine proxy names the members in a `members` file beside the bridges file, every
few seconds, from what the engine says each container is; the firewall swaps its tenant chain in one
step when the list changes, so a project's watcher is let through to its database within about 10
seconds of starting. Nothing a tenant can name or label puts it on the list, and an empty or
unreadable file lets nobody through. A watcher may reach every project's database, though it holds
only its own project's login.

Frames between two containers of one bridge reach iptables only while `br_netfilter` is loaded
and `net.bridge.bridge-nf-call-iptables` is 1 (`bridge-nf-call-ip6tables` too wherever the host
filters IPv6). Without it the rule would hold nothing, so the firewall reports unhealthy, and
tenants do not start, until it is. **Check this before upgrading to this release**, and after a
reboot: `init.sh` warns, and on a host that lacks it:

```bash
sudo modprobe br_netfilter
echo br_netfilter | sudo tee /etc/modules-load.d/br_netfilter.conf
printf 'net.bridge.bridge-nf-call-iptables=1\nnet.bridge.bridge-nf-call-ip6tables=1\n' | sudo tee /etc/sysctl.d/90-excalibase-bridge.conf
sudo sysctl --system
```

The firewall never loads the module itself. With it on, frames between containers of any other
bridge on the host (libvirt, LXD) also pass through iptables, as Docker's own rules expect.

**Databases made before this release hold `NET_RAW`.** New tenant containers are created without
it, so one cannot forge another's source address on the tenants bridge, which the firewall's passes
match by. Containers made earlier keep it until they are recreated, and the platform never restarts a
customer's database on its own. It says which ones, at every start (a `WARNING:` line in the
provisioning log) and in the admin API (`GET /api/admin/tenant-containers/net-raw`), and you recreate
them when it suits you:

```bash
sh tenants.sh status               # lists them; exit 3 while any holds NET_RAW
sh tenants.sh recreate <container> # one: same data, volume, host port and networks
sh tenants.sh recreate --all       # each in turn, stopping at the first failure
```

The admin API takes `POST /api/admin/tenant-containers/net-raw/recreate` with `{"name": "<container>"}`,
a platform admin's signed-in session only. A running database restarts for a few seconds (a
DocumentDB gateway with it); a stopped one stays stopped. The old container is set aside, the new one
takes its data over and must answer before the old one is removed; if anything fails, the old one is
put back and started again, and the error says so. One recreate runs at a time.

An edge function runtime's routed network (EXC-965) is `exnetz<hash>`, under the same wildcard,
and the firewall's `exnetz+` rule holds it further: to the internet only on the TCP ports its allowlist
names, which the engine proxy writes to `functions` beside the bridges file; one with no line reaches no port.
See [single-host-functions.md](../single-host-functions.md).

The project's database and DocumentDB gateway join the same bridge, and their default route
moves to it, so all of this covers them too. With `APP_EGRESS=none` on Docker 28 or later
nothing changes: those networks have no route and no address on the host, so they need no rule.

With `HOST_FIREWALL=off` none of this is in place: `APP_EGRESS=internet` then reaches
metadata, the LAN and the host, provisioning logs `WARN: app networks: ...`, and the bridges
to guard yourself are `exnet+`.

**A firewall reload.** A reload that removes the rules (`iptables -F`, a tool managing the
firewall) leaves apps unguarded until the next check puts them back, within 30 seconds. A
connection opened in that window stops at the first packet it sends once they are back, even
one already established. Restarting `nftables.service` on Debian or Ubuntu flushes every table,
Docker's chains too (`flush ruleset` in the stock config): the guard stays up, hooks its chains on
`INPUT` and `FORWARD` without them, and stays unhealthy, so nothing held starts, until you
`systemctl restart docker`. Published ports do not answer until then. Containers already running keep
running. If the bridges file cannot be read during a reload, the guard puts back the rules it last read.

**After a reboot.** A reboot clears the host firewall's rules, and Docker starts any
container with a restart policy as soon as it is up, without reading compose's
dependencies. So project databases and watchers run with no restart policy: the engine
proxy starts them once `excalibase-host-firewall` is healthy (about 30 seconds after
boot) and refuses to before that, however long the firewall stays down. It restarts a
crashed one within about 5 seconds, and leaves one stopped by the platform (a pause)
stopped, across a reboot too. Tenants of an older release are moved over on the first
start. To keep one down by hand, pause its project: `docker stop` looks like a crash and
it comes back. A major upgrade or an in-place restore checks the firewall before it changes
anything, and refuses while it is down. If it goes down later:

- A major upgrade stays open and recovery finishes it once the database can start, on any failure of
  the new server to take over. The old database is kept until then, and the project stays upgrading. It
  says why, and names the backup taken before the upgrade. To leave instead of waiting, restore that backup
  into a new project, then delete this one: the delete keeps its 7 days, and cancelling it goes back to the
  open upgrade. The old database goes with the project.
- An in-place restore (Postgres and MySQL) waits up to 10 minutes to start the restored database. If that
  fails it removes the unstarted copy, waits up to 30 more minutes for the firewall, and puts the database
  back from the backup it took just before. If the firewall outlasts that, the project stays stopped and
  says which backup to restore once it is healthy; nothing retries on its own.

If the record of stopped tenants (`stopped`, on the `excalibase-platform-bridges` volume) cannot be read, no
tenant starts on its own and a crashed one stays down; the platform's own starts and stops still work. To
recover, `docker exec excalibase-engine-proxy rm /var/lib/excalibase-bridges/stopped`, then
`docker restart excalibase-engine-proxy`. Every exited tenant then starts, paused projects' too. Pause alone
changes nothing on a project that reads as paused: Resume it, then Pause it. A project scheduled for deletion
refuses both, so cancel the deletion first (then delete it again if you meant to). Downgrading to a release before this one leaves them without a restart
policy, so start them after each reboot; going back up after that starts every exited tenant, including
any paused during the downgrade, so pause those again. With `APP_EGRESS=internet` or on Docker before 28, apps are
held the same way, since their bridges are guarded only once the firewall is back: no
restart policy, started by the proxy within about 5 seconds, a crash loop retrying every 5
seconds rather than on Docker's backoff. Studio's restart count for them covers the time since the proxy last
started, and a reboot counts as a restart. With `APP_EGRESS=none` on Docker 28 or later apps
keep Docker's restart policy: nothing they can reach depends on the firewall.

Upgrading from a release before this one: on start, and on every network
reconcile, provisioning remakes each older project network (and any made with
`APP_EGRESS` other than it is now) (an engine cannot
change a network's options): it takes the apps, the database and the edge off,
removes the network, makes it again and puts them back. Apps are not restarted
and no data is touched; open connections to an app are dropped once, and an
app that bound to its old container address (not `0.0.0.0`) needs a redeploy.

Deleting a project removes its apps' containers, disks, routes and network.
Apps' logs are the engine's (`docker logs`); rotate them with the daemon's
`log-opts` (`max-size`, `max-file`).

| `.env` | Default | Meaning |
|---|---|---|
| `APP_HOSTING_ENABLED` | `false` (`true` with `--apps`) | Containers on this host |
| `APP_DOMAIN` | `apps.<domain>` | Parent of every app hostname |
| `APP_SANDBOX_RUNTIME` | `runsc` | `none` runs apps without gVisor |
| `APP_USERNS` | `auto` | Rootless Podman without a sandbox only: `per-app` gives each app its own user range, `shared` one for all; Docker and gVisor are unchanged, and `per-app` there refuses to start ([podman.md](podman.md#apps-containers)) |
| `APP_TMP_PERCENT` | `25` | The size of every app's `/tmp`, as a percentage of its memory limit (1 to 100) |
| `APP_EGRESS` | `none` | `internet` lets apps call out |
| `APP_DOMAIN_RESOLVER` | the host's | `host:port` of the DNS server custom domains' CNAMEs are checked against |

## Git builds of sites

Sites (a project's built frontend) need a Cloudflare account on every install
(ADR 0043); without one there are no Sites and no builds. With Cloudflare
configured, a site can deploy on every push to a GitHub repository, built on
this host (EXC-671). Off by default; in `.env`:

```bash
SITES_GIT_BUILDS_ENABLED=true
FEATURE_SINGLEHOSTBUILDS=true
BUILD_EGRESS_EXTRA_DENY_CIDRS=...  # required: this host's public addresses, IPv4 CIDRs
SITES_GITHUB_APP_ID=...            # your GitHub App, as on Kubernetes
SITES_GITHUB_APP_SLUG=...
SITES_GITHUB_CLIENT_ID=...
SITES_GITHUB_CLIENT_SECRET=...
SITES_GITHUB_WEBHOOK_SECRET=...
# the App's private key: its PEM text in SITES_GITHUB_APP_PRIVATE_KEY, or a file
# mounted into provisioning and named in SITES_GITHUB_APP_PRIVATE_KEY_FILE
SITES_GITHUB_APP_PRIVATE_KEY_FILE=/run/excalibase-github/app.pem
```

The GitHub App needs repository permission **Contents: read** and the **Push**
event for builds. Branch and pull request previews (EXC-660) also need
**Pull requests: read** (to check a pull request is still open at the pushed
commit), **Commit statuses: write** (to post the preview's result on the
commit) and the **Pull request** event. An App set up before previews must
add these, and each installation must accept the new permissions on GitHub
before previews work there. Previews of apps (`FEATURE_APPPREVIEWS`, [docs/app-previews.md](../app-previews.md)) need the same grants.

Each build is a short chain of containers (`excalibase-build-<id>-*`): clone,
then install and build, then pack the output, which provisioning deploys the
way an upload is deployed. Every step runs under `APP_SANDBOX_RUNTIME` (gVisor,
installed as in Apps; `none` runs builds without it, for trusted code only),
with every capability dropped, a read-only root, uid 1000, the plan's CPU and
memory (no swap) and at most 4096 processes. The git token reaches only the
clone step; the site's variables and build-visible secrets only the build step.

| | Kubernetes | Single host |
|---|---|---|
| Network | NetworkPolicy: ports 80/443 to public addresses | the build's own internal network, no route anywhere; a proxy beside it (`excalibase-build-<id>-egress`, from provisioning's image) lets HTTP(S) through to public IPv4 addresses on ports 80/443 and refuses private, metadata and other ranges. Tools that ignore `HTTPS_PROXY` get no network |
| Disk | evicted past the plan's disk | measured every 10 s by a watcher container beside the steps (no network, the volume read-only; a folder made unreadable fails the build), stopped past the plan's disk, or when the host has under 2 GiB free |
| Time, memory | Job deadline, OOM | the same limits, named the same way in Studio; the engine kills each step at the time limit even if provisioning is down |
| Logs | the kubelet's rotation | each container's log capped at 2 × 10 MB |
| Cache | none yet | none yet |

**Host firewall.** Build networks get the same isolated gateway as project
networks (see Host isolation) wherever the engine takes it. Docker before 28
refuses it: provisioning then makes build networks without it and logs
`WARN: ... build networks an address on the host`, and a build could connect
to anything listening on all of the host's addresses. Upgrade Docker, or add
the firewall rule under Host isolation; on Podman, the same for `podman+`.

| `.env` | Default | Meaning |
|---|---|---|
| `SITES_BUILD_SLOTS` | `1` | Site and app builds at once on this host; an app build takes the last free slot only while no site build is waiting |
| `BUILD_EGRESS_EXTRA_DENY_CIDRS` | unset | required with `SITES_GIT_BUILDS_ENABLED`: IPv4 ranges refused to builds, on top of the private ones, such as the host's own public addresses. Separate from `APP_EGRESS_EXTRA_DENY_CIDRS`, which never applies to builds |
| `SITES_BUILD_EGRESS_ALLOW` | empty | `host:port` entries builds may reach although private (a git server or registry on your LAN) |
| `SITES_BUILD_NODE_IMAGE` | Docker Hub's, pinned | a mirror of the Node images builds run in |

## Git builds of apps

An app can be built from a GitHub repository on this host, as a site is, and
its image pushed to the [registry of built images](#registry-of-built-images)
(EXC-677). Off by default. It needs Apps (`--apps`), the registry
(`--app-registry`), [git builds of sites](#git-builds-of-sites) switched on
on this host, and in `.env`:

```bash
FEATURE_APPGITBUILDS=true
```

With the flag on and no registry, provisioning logs `WARN: appgitbuilds is on
but this single host has no registry of built images` and builds sites as
before.

**Running the built image.** The deploy a build asks for runs it. The engine
never pulls from the registry, which only provisioning reaches: provisioning
reads the image from it by digest, checks every blob against its digest, and
loads it into the engine through the engine proxy as an archive that names
nothing. Docker's own image store (overlay2, vfs and the other graph
drivers) reads only a `manifest.json`, so there the archive also carries one,
after the blobs, with no `RepoTags`; on the containerd store it carries none.
The proxy refuses a load whose archive carries a name (an `index.json`
annotation, `RepoTags` in `manifest.json`, a `repositories` file), whose
`manifest.json` lists other blobs than the verified manifest, that lacks a
layer its manifest lists, that is larger than `PROXY_IMAGE_LOAD_MAX_BYTES`
(5 GiB and headers, the largest plan's image), or that loads another image
than the archive's digests name (the config's digest on Docker's own image
store, the manifest's on its containerd store). At most two loads run at
once, and one that takes longer than `PROXY_IMAGE_LOAD_TIMEOUT` (default
`30m`) is cut off. An image the engine already holds by that id is not
loaded again. The app's containers then run that image by its id
(`sha256:...`); the proxy
refuses a pull or a create that names the registry, by tag or by digest. The
containers keep every restriction other apps have: the sandbox runtime, no
privileges, the project's network and the plan's limits. A loaded image has
no name, so `docker image ls` shows it as `<none>`; images of earlier deploys
stay in the engine until you remove them (`docker image prune` removes the
unused ones).

On Podman the build runs and its image is kept, but the deploy is refused by
name: `running an image the platform built from git needs Docker on this
host`. Podman's answer to a load and its image ids are not the ones the
proxy checks, so it is not loaded unchecked.

A build runs in the site builds' sandbox: its own internal network, the build
egress proxy, `APP_SANDBOX_RUNTIME`, a read-only root, the plan's CPU, memory,
disk and time, one container per step (`excalibase-build-<id>-*`), sharing
`SITES_BUILD_SLOTS`. The finished image leaves the sandbox as an archive that
provisioning reads as hostile, checks against the plan's image size, and
pushes itself; the build never holds a registry credential.

| Builder | Runs on a single host |
|---|---|
| Dockerfile (BuildKit, rootless) | only on Docker with `APP_SANDBOX_RUNTIME=runsc` (that name, gVisor's): BuildKit needs privilege escalation, two capabilities and no Docker seccomp profile (it refuses BuildKit's user namespace), which only gVisor makes safe; the engine proxy admits that only on an app build's BuildKit step that names `runsc`, and only when the engine's `runsc` runtime is the `runsc` binary (it reads `/info`; a `daemon.json` mapping that name to runc is refused; the proxy reads it once, so restart the engine proxy after changing the runtime). Refused by name elsewhere (rootless Podman, `none`) |
| Buildpacks (Paketo) | everywhere builds run; tested only in unit tests so far: no CI boot runs a Buildpacks app build yet, and rootless Podman (`APP_SANDBOX_RUNTIME=none`, trusted code only) is untested |

| `.env` | Default | Meaning |
|---|---|---|
| `APP_BUILD_BUILDKIT_IMAGE`, `APP_BUILD_BUILDER_IMAGE`, `APP_BUILD_RUN_IMAGE`, `APP_BUILD_CRANE_IMAGE` | pinned by digest | mirrors of the images a build runs |

A clone is over `https`; `http` only when `SITES_GITHUB_WEB_URL` itself is
`http` (a git host on your own network).

## Registry of built images

The platform's own registry holds the images it builds from git, as on
Kubernetes: [zot](https://zotregistry.dev), pinned by digest, in
`compose.app-registry.yaml`. It is off unless the install asks for it.
[Git builds of apps](#git-builds-of-apps) push to it; provisioning alone reads
from it, and loads what it read into the engine (the engine never pulls from it). x86_64 only so far: `init.sh --app-registry` refuses on
another architecture (the pinned image is amd64). On rootless Podman the disk
is made for the platform's user: see
[Registry of built images](podman.md#registry-of-built-images).

```bash
# As root, once: a 20 GB disk of its own, so built images cannot fill this host's disk.
sudo ./app-registry-disk.sh --size 20G
./init.sh --domain example.com --admin-email <your-email> --app-registry
docker compose up -d
# Pushes a small image with the install's own key, reads it back and removes it.
docker exec excalibase-provisioning /bin/excalibase-provisioning app-registry check
```

On an install that already has an `.env`, run `app-registry-disk.sh`, then add
`APP_REGISTRY_ROOT=/var/lib/excalibase-app-registry` and
`compose.app-registry.yaml` to `COMPOSE_FILE` (`COMPOSE_FILE=compose.yaml:compose.app-registry.yaml`,
after `compose.app-disks.yaml` if that is there), and `docker compose up -d`.

- **Who reaches it.** Only provisioning, on an internal network the two share
  (`excalibase-registry`). No port is published, the engine proxy admits no
  tenant container to that network, and the host firewall guards its bridge
  and gives the tenants' bridge no pass to its subnet
  (`HOST_FIREWALL_CLOSED_NETWORKS`), so the fence does not rest on Docker's
  own isolation between bridges.
- **Who may push or pull.** Nobody without a token: zot takes only tokens
  signed with a key the `app-registry-key` one-shot makes on first start and
  keeps in the volume `excalibase-platform-app-registry-key`, which
  provisioning alone mounts. zot holds the public half only. Removing that
  volume makes a new key and retires every project's pull credential.
- **Who it runs as.** uid 65533, a uid of its own: no other service or image
  of the install uses it (provisioning is uid 1000), so a zot escape finds no
  other process of that host id to read the environment or files of.
  `app-registry-disk.sh` gives the disk to that uid. A disk made before this
  (uid 1000): as root, `chown -R 65533:65533 <root>` and run `init.sh` again.
- **Where images live.** On the mount `app-registry-disk.sh` makes: a file
  (`<root>.img`, sparse) holding an ext4 filesystem of the size given, mounted
  `nosuid,nodev,noexec`. The registry cannot grow past it. The directory
  above it must be root's and writable by nobody else. Docker waits for the
  mount at boot but starts without it: if the disk does not mount (a damaged
  file, say), the `app-registry-disk` one-shot fails and says why, and
  everything else runs. zot's wait for it is optional (Compose 2.20 or newer),
  so zot may still start; the bare mount point is root's, so it cannot write
  there. On an SELinux host the disk is mounted into the containers with `:z`.
- **Taking it out.** `sudo ./app-registry-disk.sh --remove` unmounts the disk
  and removes the mount unit and Docker's ordering after it (or the fstab
  line). `<root>.img` and its images stay; delete the file to free the space.
  Run the script again to mount the same file back. To grow it: stop the
  registry, `--remove`, `truncate -s <size> <root>.img`, `e2fsck -f <root>.img`,
  `resize2fs <root>.img`, then run the script again.
- **Back up** the key volume with the rest of the platform's volumes. The
  images can be rebuilt from git; the disk need not be copied.

| `.env` | Default | Meaning |
|---|---|---|
| `APP_REGISTRY_ROOT` | unset (`/var/lib/excalibase-app-registry` with `--app-registry`) | The mount the registry stores on |
| `APP_REGISTRY_MEMORY` | `512m` | zot's memory limit |

## DocumentDB projects

A project can carry DocumentDB, the MongoDB-compatible API over its Postgres
database, when the install asks for it (EXC-576). It is the Kubernetes shape
without the operator: the database container runs the catalogue's DocumentDB
image, and the gateway that speaks the MongoDB wire protocol runs as a second
container in the database's network namespace, as the sidecar does in a pod.

```bash
./init.sh --domain example.com --admin-email <your-email> --documentdb
docker compose up -d
```

It needs release 1.5.0 or later (the bundle's default); 1.4.0 does not run
DocumentDB on a single host.

`--documentdb` writes `DOCUMENTDB_ENABLED=true` to `.env`; delete that line
(not set it to `false`) and run `docker compose up -d` to turn it off. It lets
the engine proxy admit exactly one more thing: the catalogue's gateway image,
pinned by digest, joining the network namespace of a container provisioning
manages, with no port and no network of its own.

In Studio, create a project and tick DocumentDB. Its Connect card shows
`127.0.0.1:<port>` strings for Postgres and Mongo, and the gateway's
certificate authority; the ports are published on the host's loopback only.
From the host:

```bash
# the CA from Studio's Connect card saved as ca.crt; user and password from the same card
mongosh --host 127.0.0.1 --port <mongo port> --tls --tlsCAFile ca.crt \
  --authenticationMechanism SCRAM-SHA-256 -u postgres --password='<password>'
# or without installing mongosh:
docker run --rm -it --network host -v "$PWD/ca.crt:/ca.crt:ro" \
  docker.io/library/mongo@sha256:d0d926f94df099bff534b7ee5b5986458131a22489dfff8664509af0c1e2ca9c \
  mongosh --host 127.0.0.1 --port <mongo port> --tls --tlsCAFile /ca.crt \
  --authenticationMechanism SCRAM-SHA-256 -u postgres --password='<password>'
```

From another machine, forward the port over SSH and use the same command there
(the certificate names `127.0.0.1`):

```bash
ssh -N -L <mongo port>:127.0.0.1:<mongo port> you@your-server
```

Studio's document browser, Mongo users (Database, Mongo users), pause, resume,
backups and restore work as on Kubernetes; a restored project gets a gateway of
its own.

| | Kubernetes | Single host |
|---|---|---|
| Containers | one pod: database and gateway sidecar | `excalibase-<project>-postgres` and `excalibase-<project>-documentdb`, the gateway in the database's network namespace |
| Mongo port | a public port when the project opens one | `127.0.0.1:<port>` on the host, always; SSH tunnel from elsewhere |
| Gateway certificate | the cluster's CA | a CA made for the project when the gateway is created, valid 10 years, not rotated; Studio serves it |
| Postgres TLS | yes | no: the database is on loopback and the project network only |
| Memory and CPU | the tier's, for the pod | the tier's, split: the gateway a quarter, the database the rest |
| Database restarted by the engine | the pod restarts as one | provisioning restarts the gateway within 30 seconds (it holds the old namespace until then) |

```bash
docker ps --filter name=-documentdb                 # gateways
docker inspect excalibase-<project>-documentdb --format '{{.HostConfig.NetworkMode}}'
docker port excalibase-<project>-postgres           # 5432 and 10260 on 127.0.0.1
```

| `.env` | Default | Meaning |
|---|---|---|
| `DOCUMENTDB_ENABLED` | unset (`true` with `--documentdb`) | DocumentDB projects on this host |

## Host monitoring

Studio's Host page (Platform, Host) shows the machine and every container on it,
the platform's and the projects', when the install asks for it (EXC-670):

```bash
./init.sh --domain example.com --admin-email <your-email> --host-metrics
docker compose up -d
```

Once a minute provisioning records the host's CPU, memory and swap, the disk
holding the engine's storage, disk reads and writes, network traffic, load and
temperatures (where the machine has sensors), and each container's CPU, memory
against its limit, and network. Host figures are kept 30 days; container
figures every minute for 7 days, then one every 10 minutes up to 30 days. A
project's Metrics page shows its database's CPU, memory, connections and size,
and its own containers; members of a project see only that project's. The
project's Logs page searches what the engine kept of its database container's
output (the last 5000 lines at most; nothing is stored beyond the engine's own log).

No agent is installed. The host figures come from what an unprivileged
container already sees of `/proc` and `/sys`. For the network counters,
`--host-metrics` gives provisioning a copy of the host's `/proc/net/dev`, which
the `host-firewall` service (the one in the host's network) writes to a volume
every second; newer kernels refuse to mount that file. Container
figures come through the engine proxy, which answers a one-sample stats call
for a container provisioning manages, and for the platform's own containers by
their exact names a stats call and their state only, never their settings,
logs or a shell.

Alerts: in Studio's Host page, Alert settings. Host CPU, memory, disk (default
90 %), temperature (85 °C), 5-minute load and network, averaged over a window
(5 minutes); and a platform container, or the database of an active project,
that stops, goes missing or reports unhealthy for the down time (2 minutes).
Alerts show on the Alerts page and go to the email recipients you list (through
the install's email settings) and to one webhook: a public `https://` URL on
port 443, sent JSON with a `text` field that Slack, Mattermost and Google Chat
read; the URL is kept in the vault and shown by its host only.

| `.env` | Default | Meaning |
|---|---|---|
| `APP_EGRESS_EXTRA_DENY_CIDRS` | unset | the host's own public ranges, comma-separated, refused to the alert webhook, the log forwarder and running apps (by the host firewall, so not with `HOST_FIREWALL=off` or on rootless Podman) |
| `HOST_METRICS_NET_DEV_SOURCE` | unset (set by `--host-metrics`) | set: provisioning reads the copy of the host's network counters |

## Stored log search

A project's Logs page searches the bundled Loki when the install asks for it
(EXC-672), so its database's lines are kept for the retention period and still
found after the container is restored, upgraded or removed:

```bash
./init.sh --domain example.com --admin-email <your-email> --host-logs
docker compose up -d
```

`--host-logs` writes `HOST_LOGS_LOKI_URL=http://loki:3100` and `COMPOSE_PROFILES=hostlogs`,
which starts the `loki` service (the same Loki and configuration Kubernetes
uses, `loki/loki.yaml`). There is no collector: provisioning follows each
project database container's output through the engine proxy it already uses
and stores it under that project's labels; apps, watchers and the platform's
own containers are not stored.
Loki sits alone with provisioning on the internal `excalibase-logs` network.
The Logs page reads the stored lines with the Kubernetes query code and falls
back to the engine's own log until the first lines arrive.

On an existing install: `git pull`, add the two lines above to `.env`, and
`docker compose up -d`; the engine's log of each running project container is
read back no further than the retention. To stop: remove the two lines and
`docker compose --profile hostlogs rm -sf loki`; `docker volume rm
excalibase-platform-logs` deletes the stored lines.

Disk: each project stores at most its plan's daily budget of log text a UTC
day (free 64 MiB, standard 256, enterprise 1024); past it one notice line is
stored and the rest of the day is skipped. The day's count is kept in the
platform database, so a restart does not grant a second budget. While less
than `HOST_LOGS_MIN_FREE_PERCENT` (10%) or 2 GiB of the host disk is free,
shipping pauses for every project and resumes at 15% and 3 GiB; the lines wait
in the engine's own log meanwhile. Lines are cut at 16 KiB. Text compresses about 5-10 times, so 10 busy projects
kept 7 days take about 0.5-1 GiB. Loki is limited to 512 MiB of memory and half
a CPU (`LOKI_MEMORY`, `LOKI_CPUS`); idle it uses about 40 MiB.

### Logs in object storage

By default Loki keeps its chunks on the host disk (the `excalibase-platform-logs`
volume): logs are lost with it and capped by it (EXC-905). To keep them in S3-compatible
storage (Cloudflare R2, S3, B2), use `--host-logs-s3` in place of `--host-logs`
(`--host-logs` with it is refused):

```bash
./init.sh --domain example.com --admin-email <your-email> --host-logs-s3
# fill the blank LOG_S3_* lines it wrote in .env, then
docker compose up -d
```

`--host-logs-s3` writes `HOST_LOGS_LOKI_URL=http://loki:3100`, `COMPOSE_PROFILES=hostlogs-s3` (the
`loki-s3` service, container `excalibase-loki`, `loki/loki-s3.yaml`) and the values below,
with `LOG_S3_FROM` set to tomorrow (UTC). The preflight service refuses to start the stack
while one is empty, `LOG_S3_FROM` is not a real date, or the key is the install's own (a
tenant's backup or file key, the bundled store's, the database's); `loki-s3` waits for it.
Create a bucket used by nothing else, with a key limited to it, and lifecycle rules scoped to
the prefixes Loki writes: prefix `fake/` (chunks) and `index/index_` (index tables) expire after
the longest retention plus 7 days, and incomplete multipart uploads abort after 1 day. Leave
`index/delete_requests/` out.

`LOG_S3_FROM` is the first day the bucket is used, UTC: keep the day init.sh wrote or a later
one. The filesystem period stays first, so lines before it are read from the volume until
retention ages them out; do not set it in the past (older lines of that day and later on the
volume would be hidden), and never move it once the stack has run with it.

The `loki-s3` service also joins `excalibase-logs-out` to reach the bucket; nothing else
joins it. The host firewall (Docker; not with `HOST_FIREWALL=off` or rootless Podman) lets that
network forward to DNS and to the endpoint's port on a public address only, so the cloud
metadata address, private and LAN ranges are dropped: the endpoint must be a public address
(a store on your LAN is refused: the preflight service checks the endpoint's address as well).

**Switching an existing `--host-logs` install.** Both services are the container `excalibase-loki`
on the same data volume, so remove the old one before the new starts; `docker compose up -d` with the
old one still there fails with a name conflict rather than run two Lokis on one volume:

```bash
docker compose --profile hostlogs rm -sf loki      # stops and removes excalibase-loki; the volume stays
# .env: replace hostlogs by hostlogs-s3 in COMPOSE_PROFILES, add the LOG_S3_* values
# (LOG_S3_FROM: tomorrow, from: date -u -d tomorrow +%F)
docker compose up -d
```

Lines stored so far stay readable from the volume until retention removes them.

**What a lost disk costs.** Chunks reach the bucket when they are 1 hour old at most
(`max_chunk_age: 1h`) and the index is uploaded every 15 minutes, so a lost disk loses up to
about 1 hour of the newest lines plus the lines of the last 15 minutes of index, and every line
from before `LOG_S3_FROM` (they lived on the disk). Everything from after is read from the bucket by
a fresh Loki. A restart with the disk intact loses nothing (the WAL replays).

**Rolling back.** Do not remove the s3 period: the lines in the bucket would stop being readable.
To write to the volume again, set `LOG_S3_FALLBACK_FROM` in `.env` to a later day (tomorrow) and
`docker compose up -d`: lines before it are read from the bucket, later ones from the volume. To leave
object storage for good, do that, wait until retention has passed, then
`docker compose --profile hostlogs-s3 rm -sf loki-s3`, put `hostlogs` back in `COMPOSE_PROFILES`
and `docker compose up -d`. Keep the bucket and its key until then.

Verify: a new line is found by the project's Logs page, and after about 15 minutes (at once after
`docker compose restart loki-s3`) the bucket holds `fake/` (chunks) and `index/`.

| `.env` | Meaning |
|---|---|
| `LOG_S3_ENDPOINT` | `https://<account>.r2.cloudflarestorage.com`, or `http://host:port`; a public address |
| `LOG_S3_BUCKET`, `LOG_S3_REGION` | the bucket, and its region (`auto` for R2) |
| `LOG_S3_FROM` | the first day the bucket is used, `YYYY-MM-DD` (init.sh writes tomorrow) |
| `LOG_S3_ACCESS_KEY_ID`, `LOG_S3_SECRET_ACCESS_KEY` | a key of its own for that bucket |
| `LOG_S3_FALLBACK_FROM` | unset; a day after `LOG_S3_FROM` to write to the volume again (rollback) |

| `.env` | Default | Meaning |
|---|---|---|
| `HOST_LOGS_LOKI_URL` | unset (`http://loki:3100` with `--host-logs`) | store and search project logs in the bundled Loki; unset, nothing is shipped. An install made before EXC-902 that sets `FEATURE_HOSTLOGS=true` must add this line, since the old switch is ignored |
| `COMPOSE_PROFILES` | unset (`hostlogs` with `--host-logs`) | starts the `loki` service |
| `HOST_LOGS_DAILY_MB` | `64` | stored log text per UTC day for a plan not named below |
| `HOST_LOGS_DAILY_MB_FREE`, `_STANDARD`, `_ENTERPRISE` | `64`, `256`, `1024` | each plan's daily budget |
| `HOST_LOGS_MIN_FREE_PERCENT` | `10` | shipping pauses below this share of the disk free (1-50) |
| `FEATURE_LOGDELETION` | unset | delete a project's stored lines from Loki when the project is deleted (Loki removes them within a day) |
| `LOG_RETENTION` | `168h` | how long lines are kept (whole hours, at least 24h) |
| `LOG_RETENTION_FREE`, `_STANDARD`, `_ENTERPRISE` | `24h`, `168h`, `168h` | how long each plan's lines are kept, instead of `LOG_RETENTION` |

## End-user auth hooks

```bash
./init.sh --domain example.com --admin-email <your-email> --auth-hooks
```

Turns on `FEATURE_AUTHHOOKS`: a project Admin points sign-up and sign-in at
their own HTTPS endpoint, called signed by the auth service. Hook calls never
reach private ranges, but this host's public address is public, so it must be
listed too. `init.sh` writes what the install's names resolve to plus the
global addresses on the host's interfaces (`ip`; without it, a warning), and
warns when a name resolves somewhere else (a CDN, proxy or NAT); the stack
does not start with hooks on and the list empty, as the Helm chart refuses to
install without `auth.hooks.extraDenyCIDRs`.

| `.env` | Default | Meaning |
|---|---|---|
| `FEATURE_AUTHHOOKS` | unset (`true` with `--auth-hooks`) | end-user auth hooks |
| `AUTH_HOOKS_DENY_CIDRS` | unset (the names' and interfaces' addresses with `--auth-hooks`) | the host's own public ranges, comma-separated CIDRs, refused to hook calls; behind NAT, add the public address |

## Request charts and slow queries

A project's Requests and Slow queries pages (Monitoring) work on a single host
as on Kubernetes (EXC-673), always on. Two more pages have a setting in `.env`:

```bash
FEATURE_QUERYACTIVITY=true    # Running queries: who waits, who blocks, plans, cancel (PostgreSQL only)
FEATURE_BACKFILL=true         # Batched backfills: run an UPDATE over a big table in key-range batches
```

then `docker compose up -d`. Requests: graphql and auth count each project's
calls on a second port bound only to an internal network, `excalibase-metrics`,
that only provisioning, graphql and auth join; tenant containers cannot reach
it. Provisioning reads the counts once a minute and keeps a row per project and
minute with traffic for 7 days. Host monitoring is not needed.

Slow queries: a Postgres project created with the setting on keeps
`pg_stat_statements` (up to 5000 statements, utility statements such as
`ALTER ROLE ... PASSWORD` never kept). A project created before turns it on
from its Slow queries page (Admin), which restarts its database once (a few
seconds). Statistics are read as the superuser in the database server's own
`postgres` database, never the project's, and show only the project's own
roles' statements. MySQL projects read their statement digests with no
restart. DocumentDB projects have no slow-queries page on a single host.

Running queries (Monitoring) shows what a Postgres project's database is doing
now, on Kubernetes and a single host alike (EXC-739). It lists the project's own
sessions (200 at most with the total: running statements first, then idle in transaction, then idle, longest first in each; a blocker of a listed session is always kept), and who blocks whom when
sessions wait on a lock. A statement's text is shown only when query statistics
hold it (turn them on as above) and only in its normalized form, without values;
otherwise the page says the text is not available. Sessions are read as the
superuser through the database's own console, never over a client connection, so
the page still answers when the project's roles have used every ordinary
connection slot (tested with `max_connections` filled by a normal role). A plan is
`EXPLAIN` only, never `ANALYZE`, run as the SQL editor's role in a read-only
transaction that is rolled back, so nothing it plans is executed; a statement
with `$1` parameters needs PostgreSQL 16. Cancelling needs Developer and stops
a running statement (an idle session has none, and the answer is 409) with `pg_cancel_backend`, only if that session is still the one
listed, and is recorded in the audit log; a session that already left answers
409. MySQL projects are not covered: the page answers that it is PostgreSQL only.

Database audit (pgaudit) is Kubernetes-only: `POST .../audit/enable` answers 409 on a
single host. On Kubernetes it restarts the database to preload the library (OPERATOR.md,
"Database audit").

| `.env` | Default | Meaning |
|---|---|---|
| `FEATURE_BACKFILL` | unset (off) | batched backfills of a table's rows, with progress, stop and resume, in Studio, the API and MCP |
| `FEATURE_QUERYACTIVITY` | unset (off) | the Running queries page, plans and cancel for Postgres projects |

## MCP function invoke

`FEATURE_FUNCTIONINVOKE=true` in `.env` offers the MCP tool `invoke_function`,
which runs one edge function and returns its answer. It is off by default. It
is not a safeguard: code deployed to a project's functions can already read that
project's function secrets and database URL and return them through its error
text or logs, so anyone who may deploy a function (Developer and above) can read
them. The setting only decides whether an AI tool gets this one way of running
the code.

| `.env` | Default | Meaning |
|---|---|---|
| `FEATURE_FUNCTIONINVOKE` | unset (off) | the MCP `invoke_function` tool |

## Refusals you may see

- `run ./init.sh first` — a required value is missing from `.env`.
- `app hosting: the engine has no "runsc" runtime` — apps are on and gVisor is
  not installed: install it, or set `APP_SANDBOX_RUNTIME=none` knowingly.
- `a container under runtime "runsc" cannot resolve container names` — gVisor
  runs with its own network stack: reinstall it with `sudo runsc install -- --network=host`
  and restart Docker. Its sockets then use the host kernel's network stack,
  still inside the app's own network namespace.
- `preflight: ... is a known default` / `must be at least 32 hex characters` /
  `must all differ` — the stack does not start on a weak or reused secret.
  `docker compose logs preflight` names it.
- `preflight: FEATURE_AUTHHOOKS needs AUTH_HOOKS_DENY_CIDRS` — auth hooks are on
  and nothing keeps them off this host: list its public addresses.

## What works on a single host today

| | |
|---|---|
| Studio, sign-in, invitations (with email), organisations | yes |
| Postgres projects (create, pause, resume, delete, backups to the bundled store or your bucket) | yes, at the tier's memory and CPU |
| Storage (customer files, signed links at `files.<domain>`) | yes |
| GraphQL / REST / end-user auth for every project, through `api.<domain>` | yes |
| SDK keys (publishable, secret) | yes |
| Containers (app hosting) | yes, with `--apps` (see Apps) |
| DocumentDB projects | yes, with `--documentdb` (see DocumentDB projects) |
| Registry of built images | yes, with `--app-registry` (see Registry of built images) |
| Git builds of apps | built, pushed to that registry and run, behind `FEATURE_APPGITBUILDS` (see Git builds of apps); on Podman built but not run |
| Host and container monitoring, alerts | yes (the host's network counters need `--host-metrics`; see Host monitoring) |
| Stored log search with retention | yes, with `--host-logs` (see Stored log search) |
| Request charts, slow queries | yes, always on (see Request charts and slow queries); not for DocumentDB slow queries |
| Sites: upload deploys, and git builds with `FEATURE_SINGLEHOSTBUILDS` | where Cloudflare is configured (see Git builds of sites) |
| Realtime (Postgres projects) | yes: a watcher per project publishes changes over NATS; not for DocumentDB or MySQL projects |
| Edge functions | no: the bundle ships no Deno runtime, and Studio, the API and MCP answer "functions are not available on this install" |
| High availability (3/5 copies) | no — one machine has one disk and one kernel (ADR 0038); a tier with more than one copy is refused. Use Kubernetes across nodes |

## Checking a change

`deploy/single-host/tests/boot-smoke.sh docker` boots the bundle from fresh
state and walks the first hour (weak secret refused, install, sign-in, project,
GraphQL/REST with a secret key, backup, a file uploaded and downloaded through
`files.<domain>`). `APPS=1` installs with `--apps` and walks Containers: a
busybox image by digest deployed, opened at its host, its logs read, a second
revision and a rollback, data kept on its disk, another project unable to reach
the app or its database, pause, resume and delete (under gVisor where the
engine has `runsc`, else with `--app-sandbox none`, which the run prints).
`APP_REGISTRY=1` installs with `--app-registry` (it makes the registry's disk
with sudo) and walks the registry: provisioning pushes an image and reads it
back, a push without a token is refused, a tenant database cannot reach it,
and a restart keeps the signing key. With `APPS=1` and `SITE_BUILDS=1` as well
it builds an app from the stand-in repository and finds its image in the
registry, in the app's own repository.
`DOCUMENTDB=1` installs with `--documentdb` and walks DocumentDB: a project
created through Studio's API, mongosh on the host inserting and finding over
verified TLS, Studio's document browser, a read-only Mongo user, pause, resume,
a backup restored into a new project that serves Mongo again, and a delete.
`HOST_METRICS=1` installs with `--host-metrics` and walks host monitoring: host
and container samples, the database's figures, a stopped database raising its
project's alert and the restart resolving it. `HOST_LOGS=1` installs with
`--host-logs` and walks stored log search: a line a project's database writes is
stored in Loki under that project's labels, found by its search and never by a
second project's, and still found after Loki and provisioning restart and the
database container is removed (it runs last). `REQUEST_METRICS=1` walks them: a project's calls in its
own charts and not another's, a slow statement in its own slow queries only,
and a tenant container unable to open the counters' ports. `MANUAL_UNSEAL=1` installs with `--manual-unseal` and also
initializes, restarts and unseals the vault with the CLI. It destroys the bundle's containers and
volumes: never run it on an install you keep. CI runs it on every change to the
bundle or the engine path; for Podman, `COMPOSE="podman compose" DOCKER=podman
.../boot-smoke.sh podman`.

## Operations

```bash
docker compose ps                    # health
docker compose logs -f provisioning
docker compose down                  # stop; volumes and tenant containers stay
docker compose down -v               # also delete the platform's volumes
docker ps -a --filter label=excalibase.managed=true   # tenant containers
```

`down -v` does not remove tenant containers, apps' disks or project networks
(provisioning creates them, not Compose). Remove them with

```bash
docker rm -f $(docker ps -aq --filter label=excalibase.managed=true --filter name=-documentdb)
docker rm -f -v $(docker ps -aq --filter label=excalibase.managed=true)
docker volume rm $(docker volume ls -q --filter label=excalibase.managed=true)
docker network rm $(docker network ls -q --filter label=excalibase.managed=true)
```
Keep `.env` with the volumes: a fresh `.env` cannot open an existing database.

### Upgrading: Alpine apps and their database

On a host with app egress off (`APP_EGRESS=none`, the default), an app built on
Alpine could not resolve its database's name (`could not translate host name`).
A database now answers to that name too, but only from the next time the
platform creates, starts or recreates it. An upgrade from 1.10.0 or later does
not move a running database, because that cuts it off from its apps while it
happens.

So after the upgrade, a database that was already running still cannot be found
by an Alpine app until you pause and resume its project (a short, planned
interruption). The platform's log says at start how many databases are in this
state: `app networks: N database(s) do not have the name Alpine apps need`.
New projects need nothing. Apps on Debian or other glibc images, hosts with
`APP_EGRESS=internet` and Podman hosts are not affected.

A database the engine itself restarts, for example after a reboot of the host,
does not get the name that way. Pause and resume it.


### Never prune this server

Do not run any of these on a host that runs the platform (the same goes for their `podman` forms):

```bash
docker system prune        # with or without -a or --volumes
docker container prune
docker volume prune        # with or without -a
```

**Why.** A paused or suspended project is a stopped container, and so is any project for a short while
after a reboot. Pruning removes stopped containers.

What happens to the data then depends on when the database was made:

- A database made, restored or upgraded by this version or a later one keeps its data in a volume named
  `excalibase-vol-<project id>-postgres-data` (or `-data-b`). Removing the container leaves the volume, and
  resuming a paused or suspended project sets the database up again over it. Changes not yet copied to
  the backup store went with the container, so a new backup is taken then, and a restore to a time
  between the last copy and that backup is not possible. A project that still shows as active is not
  resumed, but restoring it in place sets the database up again first, copies it and then restores. When
  it cannot start from the volume, the restore is refused and says so: restore into a new project instead;
  the volume keeps the data.
  `docker volume prune --all`, `podman volume prune`, and an old Docker's `volume prune` can still
  delete it.
- An older Postgres or DocumentDB database keeps its data in a volume Docker gave no name. Once its
  container is gone nothing refers to that volume, and `--volumes` or `docker volume prune` deletes it
  with the data. It moves to a named volume the next time it is restored in place or upgraded to a new
  major version.
- MySQL data is in a named volume and these commands leave it: resuming a MySQL project whose container
  is gone sets the container up again over the volume.
- A project whose container and data volume are both gone cannot be resumed; the platform says so and
  keeps it paused. Restore it from its backups into a new project.

**To free disk instead:**

```bash
docker system df           # what takes the space
docker builder prune       # the build cache; holds nothing of a project
docker image ls            # then remove old platform releases by name: docker image rm <image>:<old tag>
```

In Studio, delete the projects and backups you no longer need. If the disk is still too full, make it
bigger.

`docker compose down -v` is for removing the whole install: it deletes the platform's own records and,
with the bundled object store, the backups.

**If it happened.** Do not run anything else that removes volumes. The data may still be on disk as an
unused volume (`docker volume ls --filter dangling=true`); otherwise restore the project from its backups.
