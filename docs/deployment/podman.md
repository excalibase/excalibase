# Single host: rootless Podman

The same bundle as [docker-local.md](./docker-local.md)
([`deploy/single-host/`](../../deploy/single-host/)), run by an unprivileged
user with rootless Podman (ADR 0026). Read docker-local.md first for what runs,
what is published and what works; this page covers what differs.

Verified from fresh state on Ubuntu 24.04 (Podman 4.9.3, AppArmor) and Fedora 44
(Podman 5.8.1, SELinux enforcing): install, sign-in, a Postgres project at its
tier's limits, GraphQL and REST with a secret key, a backup.

Nothing runs as root at run time: the engine is the user's own Podman, and the
engine proxy reaches the user's `podman.sock` (as the container's root, which in
a rootless container is that unprivileged user).

Rootful Podman is not supported: `init.sh` refuses when run as root, when the
socket belongs to another user, or when the engine does not say it is rootless,
and the engine proxy asks the engine again on every start, so an install made
earlier stops there too. Its bridges are on the host and it has no
`DOCKER-USER` chain, so nothing would keep a tenant database off the host.

## Prerequisites

- Podman 4.9 or newer and `podman compose` backed by **Docker Compose v2**
  (`docker-compose`), which is what `podman compose` runs first when it is
  installed: Fedora/RHEL `dnf install podman docker-compose`, Debian/Ubuntu
  `apt install podman docker-compose-v2`. Check with `podman compose version`
  (it names the provider). The app registry needs Compose 2.20 or newer. Use the distribution's Podman, not a static build:
  healthchecks run through systemd user timers, and without them `up -d` waits
  forever with no error. `./init.sh` starts a small test container and refuses
  a Podman that does not run its healthcheck.

  `podman-compose` (1.6) is **not supported**: it turns every `depends_on`
  into a hard Podman dependency, so a service behind a finished one-shot
  (`preflight`, `bootstrap`) never starts, and it treats
  `service_completed_successfully` as "stopped", ignoring the exit code, so a
  failed secret check would not hold Postgres back.
- The user's Podman API socket, and lingering so the stack outlives your login:

  ```bash
  systemctl --user enable --now podman.socket
  sudo loginctl enable-linger "$USER"
  ```

- The `cpu` and `memory` cgroup controllers delegated to the user, so project
  databases run with their tier's limits. Fedora and Ubuntu 24.04 delegate
  them by default; Ubuntu 22.04 delegates only memory. `init.sh` checks and
  prints the fix, which is, as root:

  ```bash
  mkdir -p /etc/systemd/system/user@.service.d
  printf '[Service]\nDelegate=cpu cpuset io memory pids\n' > /etc/systemd/system/user@.service.d/delegate.conf
  systemctl daemon-reload   # then log in again
  ```

- Ports 80 and 443 for a public domain (Let's Encrypt): rootless processes
  cannot open ports below `net.ipv4.ip_unprivileged_port_start` (1024 by
  default). As root, once:

  ```bash
  echo 'net.ipv4.ip_unprivileged_port_start=80' > /etc/sysctl.d/90-excalibase.conf && sysctl --system
  ```

  For `localhost` `init.sh` moves the edge to 8080/8443 instead.

## Install

```bash
git clone https://github.com/excalibase/excalibase.git
cd excalibase/deploy/single-host
./init.sh --engine podman --domain example.com --admin-email <your-email>
podman compose version             # must name Docker Compose v2
podman compose up -d
podman compose logs bootstrap      # the first admin's generated password
```

`--engine podman` points the proxy at `$XDG_RUNTIME_DIR/podman/podman.sock`. On
an SELinux host (`getenforce` = Enforcing) it also writes
`ENGINE_PROXY_SELINUX_LABEL=disable`: a confined container may not connect to
the engine socket, so the proxy alone runs unconfined by SELinux (it still has
no capabilities and a read-only root). The bundle's file mounts carry `:z` so
the other containers can read them under SELinux.

## Differences from Docker

| | Docker | rootless Podman |
|---|---|---|
| Engine socket | `/var/run/docker.sock` (root) | the user's `podman.sock` |
| Proxy runs as | uid 1000, the socket's group | container root = the unprivileged user |
| Edge ports | 80/443 | 80/443 with the sysctl above, else 8080/8443 for `localhost` |
| Client addresses seen by the edge | the real client | the address of Podman's port forwarder: `STUDIO_ALLOW_CIDRS` and per-client rate limits cannot tell clients apart — restrict Studio with the host firewall instead |
| Tenant CPU limits | always | needs the `cpu` controller delegated |
| Host monitoring (`--host-metrics`) | container CPU, memory, network | the same; CPU is read without the `cpu` controller delegated, and health only where Podman runs its healthcheck timers |
| Stored log search (`--host-logs`) | the engine's log followed through the proxy | the same compat API (`follow`, `timestamps`); not yet run in a full rootless boot |
| Image healthchecks | kept | dropped for OCI-format images (Podman); the bundle declares every health gate it relies on in `compose.yaml` |

## Apps (containers)

The same as on Docker (see [Apps in docker-local.md](docker-local.md#apps-containers)),
with one difference that matters: **rootless Podman cannot run apps under
gVisor with their plan's limits.** `runsc` started by rootless Podman cannot
create cgroups (`systemd error: Interactive authentication required`, or
`cgroup.subtree_control: permission denied` with cgroupfs); it runs only with
`--ignore-cgroups`, and then an app has no memory or CPU limit at all. So on
rootless Podman install apps without the sandbox, knowingly:

```bash
./init.sh --engine podman --domain example.com --admin-email <your-email> --apps --app-sandbox none
podman compose up -d
```

Apps then run with every capability dropped but `NET_BIND_SERVICE`, `CHOWN`,
`DAC_OVERRIDE`, `FOWNER`, `SETUID` and `SETGID` (what images such as Valkey or
RabbitMQ need to step down from root),
`no-new-privileges`, the plan's memory, CPU and 1024 processes, under crun:
they share the host's kernel. Run only code you trust, or use Docker with
gVisor (or Kubernetes) for code you do not. Do not configure `runsc` with
`--ignore-cgroups` for apps: provisioning cannot tell, and the limits would be gone.

- **One user range per app (`APP_USERNS`, EXC-682).** Without a sandbox, every app
  would otherwise run as the same host user range, so an app that escapes its
  container could read and write the volumes of every other app. `APP_USERNS`
  chooses how that is handled:

  | Value | What happens | What it protects |
  |---|---|---|
  | `shared` | All apps use one user range, as before. | Nothing between apps: an escape owns every app's files. |
  | `per-app` | Each app gets its own fixed range of 65536 ids from your user's `/etc/subuid` and `/etc/subgid`. The range is written to the app's record on first deploy and never changes, so redeploys, restarts and platform upgrades keep owning the same files. | An app that escapes cannot change or delete another app's files: they belong to ids it does not have. Whether it can read them is up to the file modes (an ordinary file is world-readable), and on the host the volumes sit under your user's `0700` storage directory, which an id outside it cannot enter. |
  | `auto` (default) | `per-app` when the pool has room for at least one range, else `shared` with one warning at startup naming the fix. | As above where it can be. |

  `per-app` refuses to start (it does not quietly fall back) when the pool is
  too small. Once it is on, a new app past the pool is refused as well, in `auto` too:
  an app quietly run in the shared range could reach every ranged app's files.
  **Any app still on `shared` (every app that existed before you turned this on) can reach
  the files of the per-app apps:** the shared range is the platform user's own. It protects the apps' **files**, not the host kernel: apps still
  share it, so gVisor (Docker or Kubernetes) is the stronger separation for
  code you do not trust. It changes nothing for Docker or for apps under a
  sandbox, which are separated already.

  Making room is a one-time step as root, because only root edits those files.
  The pool must hold 65536 ids for the shared range plus 65536 per app, so the
  most apps a host can run is its pool divided by 65536, minus one:

  ```bash
  sudo ./init.sh --grow-subids <your user> --max-apps 100   # default 100: 6,619,136 ids
  podman system migrate        # as that user; restarts that user's containers
  podman compose up -d         # restart the platform
  ```

  `--grow-subids` only adds a line to each file: it never shrinks, rewrites or
  removes an entry, and running it again changes nothing. Past the pool, a
  new app fails to deploy (the error says how many ranges the pool holds).
  Each range maps the image's layers again (Podman copies them once per range),
  so a per-app app's first start is slower and holds a copy of its image on disk.

  An app that already runs keeps its files owned by the shared user, so it
  **stays shared**: turning `per-app` on never changes an existing app (it
  would have to chown its volume into the new range, and a redeploy that
  half-did that would lock the app out of its own data). New apps get ranges.
  To move an existing app, delete and recreate it. A range is kept while any
  container or volume of its app exists, and is reused only after both are gone.

- With `APP_EGRESS=internet` each project network is created with netavark's
  `isolate` option, so a project's bridge cannot reach another's; without
  egress the networks are internal and have no route anywhere.
- The host's own services (EXC-676): netavark refuses Docker's isolated
  gateway, so project networks keep a bridge address, but rootless Podman keeps
  that address inside its rootless network namespace: without egress an app
  reaches no host service.
- Tenant databases of different projects (EXC-683): on Docker the host firewall drops a connection
  from one project's database to another's on the shared `excalibase-tenants` network. Rootless
  Podman has no such firewall (its bridge lives in your own network namespace, out of reach of the
  bundle's rules) and netavark's `isolate` only separates different networks, not containers of one,
  so here those databases can still open TCP connections to each other. Each still demands its own
  password. Use Docker where tenants must not see each other's network ports.
- `APP_EGRESS=internet` is refused here unless `APP_EGRESS_UNGUARDED=accept` is
  also set (EXC-687). An app's traffic leaves through pasta as your own user's
  connections, which the bundle's firewall cannot see (it is off here), so:
  - reached: the internet, your LAN, cloud metadata, and host services on
    `host.containers.internal` (169.254.1.2) that listen on the host's own
    addresses. `APP_EGRESS_EXTRA_DENY_CIDRS` does not apply to running apps;
  - not reached: other projects' bridges (netavark's `isolate`), and host services
    on 127.0.0.1 alone.

  Use Docker for egress with untrusted code, or keep egress off.
- Rootful Podman gives the bridge an address on
  the host, and its resolver listens there, so drop everything but DNS (in
  this order: each `-I` goes on top), and persist the rules:

  ```bash
  iptables -I INPUT -i podman+ -m conntrack ! --ctstate ESTABLISHED,RELATED -j DROP
  iptables -I INPUT -i podman+ -p udp --dport 53 -j ACCEPT
  iptables -I INPUT -i podman+ -p tcp --dport 53 -j ACCEPT
  ```

  Provisioning logs `WARN: app networks: ...` in both cases.
- App hostnames carry the edge's port when it is above 1024
  (`https://<app>-<project>.apps.localhost:8443`).
- The image's root directory may be read-only to an app without capabilities
  (Podman keeps the image's `/` mode): write to `/tmp` or the app's disk.
- Logs: Podman's `journald` or `k8s-file` driver; set `log_size_max` in
  `containers.conf` to bound `k8s-file`.

Running Docker and Podman stacks side by side on one host needs different
`AIO_EDGE_SUBNET` / `AIO_DATAPLANE_SUBNET` values: both claim the same subnets.

## Git builds of sites

As on Docker (see [Git builds of sites](docker-local.md#git-builds-of-sites)).
Rootless Podman cannot give gVisor its limits, so builds there need
`APP_SANDBOX_RUNTIME=none` (trusted code only). Podman gives the build network
an address on the host: add the host firewall rule from the Docker notes for
`podman+` bridges.

## Git builds of apps

Built and pushed as on Docker (see [Git builds of apps](docker-local.md#git-builds-of-apps)),
Buildpacks only (`APP_SANDBOX_RUNTIME=none`, trusted code only). The deploy a
build asks for is refused by name: `running an image the platform built from
git needs Docker on this host`. The image stays in the registry.

## Registry of built images

As on Docker (see [Registry of built images](docker-local.md#registry-of-built-images)),
with the disk made for the platform's user:

```bash
# As root, once. USER is the user the platform runs as.
sudo ./app-registry-disk.sh --podman-user USER --size 20G
# As that user.
./init.sh --domain example.com --admin-email <your-email> --engine podman --app-registry
```

- **Who the registry is on the host.** zot runs as uid 65533 in its container,
  a uid no other service or image of the install runs as, so a zot escape finds
  no other process of that host id (provisioning, whose environment holds the
  secrets and the registry's token key, is uid 1000). Rootless Podman maps it to
  one of the user's subordinate ids (with the usual `USER:100000:65536` range,
  uid 165532). `--podman-user` reads that id from `/etc/subuid` and `/etc/subgid`
  and gives it the disk; it refuses an id below 65536, the platform user's own,
  or an account's. On the host the registry is neither root nor the platform's
  user. `init.sh` refuses a disk that id does not own. A disk made for another
  uid (a registry disk made before the registry had a uid of its own belongs to
  uid 1000): as root, `chown -R` it to the id `init.sh` names, then run
  `app-registry-disk.sh --podman-user USER` again.
  The platform's user can still write the disk, through `podman unshare`
  (which enters the user namespace where the registry's id is its own to
  use): the disk is shielded from the platform user's ordinary processes and
  from containers, not from that user's own deliberate action.
- **Boot order.** The mount is ordered before the user's own services
  (`user@<uid>.service`), where the Podman socket and the restart of its
  containers run, not before Docker. As on Docker they wait for the mount but
  start without it, and then only the registry stays down. Lingering must be
  on (`loginctl enable-linger USER`), as for the rest of the install.
- **SELinux.** Podman labels the disk for the container when zot starts (`:z`),
  which it can do only to files of the user's own ids, so `--podman-user`
  leaves nothing of root's on the disk. Do not copy files onto it as root.
  Relabelling a loop mount this way is untested here (no SELinux host with the
  disk). If it fails, mount the disk with a fixed label instead: add
  `context=system_u:object_r:container_file_t:s0` to the options of its mount
  (the unit's `Options=` or the fstab line) (`restorecon` is not needed:
  a mount with `context=` has its label from the mount and is not relabelled).

## DocumentDB projects

The same as on Docker (see [DocumentDB projects in docker-local.md](docker-local.md#documentdb-projects)):

```bash
./init.sh --engine podman --domain example.com --admin-email <your-email> --documentdb
podman compose up -d
# the CA from Studio's Connect card saved as ca.crt
podman run --rm -it --network host -v "$PWD/ca.crt:/ca.crt:ro,z" \
  docker.io/library/mongo@sha256:d0d926f94df099bff534b7ee5b5986458131a22489dfff8664509af0c1e2ca9c \
  mongosh --host 127.0.0.1 --port <mongo port> --tls --tlsCAFile /ca.crt \
  --authenticationMechanism SCRAM-SHA-256 -u postgres --password='<password>'
```

- Podman refuses to remove a database container while its gateway exists
  (the gateway depends on its network namespace). Provisioning removes the
  gateway first; by hand, remove `excalibase-<project>-documentdb` before
  `excalibase-<project>-postgres`:
  `podman rm -f $(podman ps -aq --filter label=excalibase.managed=true --filter name=-documentdb)`.
- The Mongo port is forwarded by Podman's rootless port forwarder on the host's
  `127.0.0.1`; `--network host` above is the user's own network namespace,
  which reaches it.
