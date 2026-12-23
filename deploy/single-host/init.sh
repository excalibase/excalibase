#!/bin/sh
# Writes the .env a single-host install starts from: random secrets, the
# domain the edge serves, and the engine socket the proxy reaches. Refuses to
# overwrite an existing .env, whose secrets the database was created with.
#
#   ./init.sh --domain example.com --admin-email <your-email> [--engine docker|podman] [--manual-unseal]
#             [--apps] [--app-domain apps.example.com] [--app-sandbox runsc|none] [--documentdb] [--host-metrics]
#             [--host-logs | --host-logs-s3] [--log-drains]
#             [--auth-hooks] [--s3] [--no-host-firewall] [--app-userns auto|per-app|shared]
#             [--app-registry] [--app-registry-root /var/lib/excalibase-app-registry]
#   ./init.sh --grow-subids <platform user> [--max-apps 100]      (as root, once; see below)
#   ./init.sh --add-email-hash-key [--env-file .env]              (an install made before ACCOUNT_EMAIL_HASH_KEY; once)
#
# Studio:     https://studio.<domain>
# Data plane: https://api.<domain>   (/{projectId}/graphql, /{projectId}/api/v1, /auth)
# Files:      https://files.<domain> (signed links into the bundled object store)
# --manual-unseal: the vault starts sealed and the admin unseals it after every
# restart (Studio /setup or `excalibase-provisioning vault unseal`); the key is
# never stored on the host.
# --apps: Containers (app hosting) on this host, each app at <app>-<project>.<app domain>
# (default apps.<domain>; point *.<app domain> at this host). Apps run under
# gVisor (runsc must be installed); --app-sandbox none runs them without a sandbox.
# --documentdb: projects may carry DocumentDB, reached by Mongo clients on the host's
# 127.0.0.1 (or over an SSH tunnel) through a gateway container beside the database.
# --host-metrics: Studio's Host page: the host's and every container's CPU, memory, disk,
# network and temperatures, kept 30 days, with alerts by email and webhook. Mounts the
# host's /proc/1/net/dev read-only into provisioning for the network figures; where the
# engine cannot make that mount, it warns and Studio shows the containers' network.
# --host-logs: stored project log search: the bundled Loki (compose profile hostlogs)
# keeps each project container's output for LOG_RETENTION (168h), searchable in Studio
# after the container is gone; at most HOST_LOGS_DAILY_MB (64) per project per day.
# --host-logs-s3: the same, with chunks and index in S3-compatible storage (compose profile
# hostlogs-s3) so logs survive losing this disk and are not capped by it. Instead of --host-logs.
# It writes blank LOG_S3_ENDPOINT, _BUCKET, _REGION, _FROM (the day the s3 period starts: a day
# ahead, filled in), _ACCESS_KEY_ID and _SECRET_ACCESS_KEY for you to fill, with a bucket and key of their
# own; the stack refuses to start until they are (OPERATOR.md, Loki object storage).
# --auth-hooks: end-user auth hooks, signed calls to each project's own endpoint. The addresses
# the install's names resolve to are refused to them; behind a CDN or proxy, edit AUTH_HOOKS_DENY_CIDRS.
# --s3: the S3 endpoint at https://s3.<domain> (compose profile s3): any S3 client reaches a
# project's buckets with an access key made in Studio. Point s3.<domain> at this host. Path style only.
# --log-drains: project Admins forward their database logs to Datadog or an HTTPS endpoint
# (compose profile logdrains). Reads what --host-logs stores, so it turns that on too. The
# forwarder refuses private ranges and the host's own addresses; behind NAT, add the public
# address to LOG_FORWARDER_EXTRA_DENY_CIDRS.
# --no-host-firewall: on Docker, the host-firewall service, which provisioning and the edge wait for,
# drops new connections from the platform's bridges to this host, and forwarded traffic
# from the tenants' bridge to 169.254.0.0/16 (cloud metadata) and private ranges, so a
# tenant database reaches neither a host service nor the LAN. Leave it off to manage that
# yourself, for each bridge (docker network inspect: br-<first 12 of the id>):
# iptables -I INPUT -i <bridge> -m conntrack ! --ctstate ESTABLISHED,RELATED -j DROP,
# and in DOCKER-USER for the tenants' bridge, the same toward those ranges.
# --app-disk-root DIR: on Docker, where apps' disks are kept, a mount made by ./app-disk-root.sh (default
# /var/lib/excalibase-app-disks); --apps refuses to write .env without it. Podman needs none.
# --app-registry: the registry of the images the platform builds from git (compose.app-registry.yaml): zot,
# reached by provisioning alone and never published. x86_64 only so far. Its images live on a disk of a fixed
# size, a mount made by ./app-registry-disk.sh (default /var/lib/excalibase-app-registry, --app-registry-root);
# this refuses to write .env without it. Nothing builds until SITES_GIT_BUILDS_ENABLED is on.
# --app-userns: how apps on rootless Podman, run with --app-sandbox none, are kept from each
# other's files. per-app: each app gets its own range of the platform user's subuid/subgid pool,
# so an app that escapes its container owns nothing of another's volume. shared: one range for
# all (an escape owns every app's files). auto (default): per-app when the pool has room, else
# shared with one warning at startup. gVisor (--app-sandbox runsc) separates apps more strongly;
# this does not apply to it, nor to Docker.
# --grow-subids USER [--max-apps N]: run this as root, once, on a host with rootless Podman. It
# adds to /etc/subuid and /etc/subgid for USER (the platform's unprivileged user) so the pool
# holds 65536 ids for the shared range and 65536 per app, N apps (default 100). It only ever adds
# a line (under /etc/subuid.lock, so two runs cannot hand out the same ids): an entry is never shrunk, rewritten
# or removed, and a rerun adds nothing it already has.
# Then, as USER, run `podman system migrate` (it restarts that user's containers) and restart
# the platform. It writes no .env.
# A public domain gets Let's Encrypt certificates for the admin address;
# localhost gets certificates from the edge's own CA. On a public domain the address must be
# a real mailbox: example and reserved addresses are refused.
set -eu

usage() {
  sed -n 's/^#   //p' "$0" >&2
  exit 2
}

env_file=.env
domain=
admin_email=
engine=docker
# Compose waits for healthy services, and only Podman built with systemd, in a
# user session, runs their checks; elsewhere `up -d` waits forever with no error.
# Asked of a real container: nothing Podman reports says so. A probe that cannot
# run learned nothing, and refuses nothing.
check_podman_healthchecks() {
  probe_seconds=${INIT_HEALTH_PROBE_SECONDS:-30}
  probe_name=excalibase-health-probe-$$
  podman_api="podman --url unix://$engine_socket"
  if ! $podman_api run -d --name "$probe_name" --health-cmd true --health-interval 1s --health-retries 1 \
    docker.io/library/alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc sleep "$((probe_seconds + 30))" >/dev/null 2>&1; then
    $podman_api rm -f -t 0 "$probe_name" >/dev/null 2>&1 || true
    echo "init.sh: could not check that Podman runs healthchecks (the probe container did not start); continuing. If up -d waits forever, see docs/deployment/podman.md" >&2
    return 0
  fi
  probe_health=
  waited=0
  while [ "$waited" -lt "$probe_seconds" ]; do
    probe_health=$($podman_api inspect --format '{{.State.Health.Status}}' "$probe_name" 2>/dev/null || true)
    [ "$probe_health" = healthy ] && break
    sleep 1
    waited=$((waited + 1))
  done
  $podman_api rm -f -t 0 "$probe_name" >/dev/null 2>&1 || true
  if [ "$probe_health" != healthy ]; then
    echo "init.sh: this Podman does not run healthchecks: a test container stayed '${probe_health:-unknown}' for ${probe_seconds}s, so the install would wait forever at up -d with no error. They run through systemd user timers, which a static Podman build and a host without a systemd user session do not have. Use the distribution's Podman, with lingering on (loginctl enable-linger), or use Docker. See docs/deployment/podman.md" >&2
    exit 1
  fi
}

# Some engines refuse to mount a file under /proc/1/net, and up -d then fails (EXC-1120). So the engine is asked
# to make the mount first. /proc/net/dev is no substitute: it mounts, but shows the container's own counters.
check_host_metrics_mount() {
  case $engine in
    podman) probe_api="podman --url unix://$engine_socket" ;;
    *) probe_api="docker --host unix://$engine_socket" ;;
  esac
  $probe_api run --rm --network none -v /proc/1/net/dev:/probe:ro docker.io/library/alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc true >/dev/null 2>&1 && return 0
  # The same container without the mount tells a refused mount from a probe that cannot run at all.
  if $probe_api run --rm --network none docker.io/library/alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc true >/dev/null 2>&1; then
    host_metrics=
    echo "init.sh: warning: this engine cannot mount /proc/1/net/dev, so --host-metrics is set up without the host's network figures; Studio's Host page shows the containers' network instead" >&2
  else
    echo "init.sh: could not check that the engine can mount /proc/1/net/dev (the probe container did not start); continuing. If up -d fails on that mount, remove HOST_METRICS_NET_DEV_SOURCE from $env_file" >&2
  fi
}

engine_socket=
engine_socket_uid=
engine_socket_gid=
studio_allow="0.0.0.0/0 ::/0"
manual_unseal=
apps=
documentdb=
host_metrics=
host_logs=
host_logs_fs=
host_logs_s3=
log_drains=
s3_endpoint=
host_firewall=1
app_domain=
app_sandbox=runsc
auth_hooks=
app_userns=auto
app_disk_root=/var/lib/excalibase-app-disks
app_disk_uid=
app_registry=
app_registry_root=/var/lib/excalibase-app-registry
grow_user=
max_apps=100
add_email_hash_key=

while [ $# -gt 0 ]; do
  case $1 in
    --env-file) env_file=$2; shift 2 ;;
    --domain) domain=$2; shift 2 ;;
    --admin-email) admin_email=$2; shift 2 ;;
    --engine) engine=$2; shift 2 ;;
    --engine-socket) engine_socket=$2; shift 2 ;;
    --engine-socket-gid) engine_socket_gid=$2; shift 2 ;;
    --studio-allow) studio_allow=$2; shift 2 ;;
    --manual-unseal) manual_unseal="VAULT_UNSEAL_PROVIDER=manual"; shift ;;
    --apps) apps="APP_HOSTING_ENABLED=true"; shift ;;
    --documentdb) documentdb="DOCUMENTDB_ENABLED=true"; shift ;;
    --host-metrics) host_metrics="HOST_METRICS_NET_DEV_SOURCE=/proc/1/net/dev"; shift ;;
    --host-logs) host_logs="HOST_LOGS_LOKI_URL=http://loki:3100"; host_logs_fs=1; shift ;;
    --host-logs-s3) host_logs="HOST_LOGS_LOKI_URL=http://loki:3100"; host_logs_s3=1; shift ;;
    --auth-hooks) auth_hooks=1; shift ;;
    --log-drains) log_drains=1; shift ;;
    --s3) s3_endpoint=1; shift ;;
    --no-host-firewall) host_firewall=; shift ;;
    --app-domain) app_domain=$2; shift 2 ;;
    --app-sandbox) app_sandbox=$2; shift 2 ;;
    --app-userns) app_userns=$2; shift 2 ;;
    --app-disk-root) app_disk_root=$2; shift 2 ;;
    --app-disk-uid) app_disk_uid=$2; shift 2 ;;
    --app-registry) app_registry=1; shift ;;
    --app-registry-root) app_registry_root=$2; shift 2 ;;
    --grow-subids) grow_user=$2; shift 2 ;;
    --add-email-hash-key) add_email_hash_key=1; shift ;;
    --max-apps) max_apps=$2; shift 2 ;;
    *) usage ;;
  esac
done

if [ -n "$host_logs_fs" ] && [ -n "$host_logs_s3" ]; then
  echo "init.sh: --host-logs and --host-logs-s3 are two stores for the same logs; pick one" >&2
  exit 2
fi

# One range of 65536 ids per app, after the shared one. Only ever appends a line after
# every other entry of the file, so no id is handed out twice and nothing is rewritten.
grow_subid_file() {
  file=$1 user=$2 uid=$3 needed=$4
  have=0
  next=100000
  if [ -e "$file" ]; then
    have=$(awk -F: -v u="$user" -v n="$uid" '$1 == u || $1 == n {sum += $3} END {printf "%.0f", sum}' "$file")
    next=$(awk -F: -v m=100000 'NF >= 3 && $2 + $3 > m {m = $2 + $3} END {printf "%.0f", m}' "$file")
  fi
  if [ "$have" -ge "$needed" ]; then
    echo "init.sh: $file already gives $user $have ids (needs $needed); left as it is"
    return 0
  fi
  missing=$((needed - have))
  if [ $((next + missing)) -gt 4294967295 ]; then
    echo "init.sh: $file has no room for $missing more ids after $next" >&2
    return 1
  fi
  if [ -s "$file" ] && [ -n "$(tail -c1 "$file")" ]; then
    printf '\n' >>"$file"
  fi
  printf '%s:%s:%s\n' "$user" "$next" "$missing" >>"$file"
  echo "init.sh: $file: added $user:$next:$missing ($have + $missing = $needed ids)"
}

if [ -n "$grow_user" ]; then
  case $max_apps in
    '' | *[!0-9]* | 0*) echo "init.sh: --max-apps must be a positive number" >&2; exit 2 ;;
  esac
  [ "${#max_apps}" -le 6 ] || { echo "init.sh: --max-apps $max_apps is more than any host holds" >&2; exit 2; }
  subid_dir=${SUBID_DIR:-/etc}
  if [ -z "${SUBID_DIR:-}" ] && [ "$(id -u)" != 0 ]; then
    echo "init.sh: --grow-subids edits /etc/subuid and /etc/subgid: run it as root (sudo ./init.sh --grow-subids $grow_user --max-apps $max_apps)" >&2
    exit 1
  fi
  user_id=$(id -u "$grow_user" 2>/dev/null) || { echo "init.sh: no user $grow_user on this host" >&2; exit 2; }
  [ "$user_id" != 0 ] || { echo "init.sh: the platform user is not root: rootful Podman is not supported" >&2; exit 2; }
  needed=$((65536 * (max_apps + 1)))
  [ "$needed" -le 4000000000 ] || { echo "init.sh: --max-apps $max_apps needs more ids than a host has" >&2; exit 2; }
  # One run at a time: two reading the same end of the file would hand out the same ids twice.
  command -v flock >/dev/null 2>&1 || { echo "init.sh: --grow-subids needs flock (util-linux)" >&2; exit 1; }
  exec 9>>"$subid_dir/subuid.lock"
  flock -w 60 9 || { echo "init.sh: $subid_dir/subuid.lock is held by another run" >&2; exit 1; }
  grow_subid_file "$subid_dir/subuid" "$grow_user" "$user_id" "$needed"
  grow_subid_file "$subid_dir/subgid" "$grow_user" "$user_id" "$needed"
  echo "init.sh: now, as $grow_user: podman system migrate (it restarts that user's containers), then restart the platform"
  exit 0
fi

secret() { od -An -N32 -tx1 /dev/urandom | tr -d ' \n'; }
# ACCOUNT_EMAIL_HASH_KEY keys the digest a deleted account's address becomes after 20 days (EXC-1111d); an install
# made before it has no such line. Adds one only when the file has none, and never changes a key that is there:
# a changed key would stop recognising the addresses already hashed. Back it up with the other secrets.
if [ -n "$add_email_hash_key" ]; then
  [ -f "$env_file" ] || { echo "init.sh: $env_file does not exist; a new install gets the key from init.sh itself" >&2; exit 1; }
  if grep -Eq '^ACCOUNT_EMAIL_HASH_KEY=.+' "$env_file"; then
    echo "init.sh: ACCOUNT_EMAIL_HASH_KEY is already set in $env_file; left as it is"
    exit 0
  fi
  if grep -Eq '^ACCOUNT_EMAIL_HASH_KEY=' "$env_file"; then
    echo "init.sh: $env_file has an empty ACCOUNT_EMAIL_HASH_KEY line; fill it in by hand (openssl rand -hex 32), then restart the platform" >&2
    exit 1
  fi
  umask 077
  printf 'ACCOUNT_EMAIL_HASH_KEY=%s\n' "$(secret)" >>"$env_file"
  echo "init.sh: added ACCOUNT_EMAIL_HASH_KEY to $env_file; back it up with the other secrets, then restart the platform"
  exit 0
fi

[ -n "$domain" ] && [ -n "$admin_email" ] || usage
if [ -e "$env_file" ]; then
  echo "init.sh: $env_file exists; its secrets are the ones the database was created with. Remove it only together with the volumes." >&2
  exit 1
fi

app_domain=${app_domain:-apps.$domain}
case $app_domain in
  *[!a-z0-9.-]* | .* | *. | *..*) echo "init.sh: --app-domain must be a lowercase DNS name" >&2; exit 2 ;;
esac
case $app_sandbox in
  runsc | none) ;;
  *) echo "init.sh: --app-sandbox must be runsc (gVisor) or none" >&2; exit 2 ;;
esac
case $app_userns in
  auto | per-app | shared) ;;
  *) echo "init.sh: --app-userns must be auto, per-app or shared" >&2; exit 2 ;;
esac

case $engine in
  docker)
    engine_socket=${engine_socket:-/var/run/docker.sock}
    engine_socket_uid=1000
    if [ -z "${engine_socket_gid:-}" ]; then
      # ls -n is POSIX; stat -c is GNU only and fails on macOS.
      [ -e "$engine_socket" ] || { echo "init.sh: no engine socket at $engine_socket (set --engine-socket)" >&2; exit 2; }
      engine_socket_gid=$(ls -nd -- "$engine_socket" | awk '{print $4}')
    fi
    ;;
  podman)
    # Rootless: the container's root is this unprivileged user, the socket's owner.
    engine_socket=${engine_socket:-${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/podman/podman.sock}
    # Rootful Podman's bridges are on the host and it has no DOCKER-USER chain:
    # nothing would keep a tenant off the host (EXC-683). Fail closed.
    rootless_hint="Run this as an unprivileged user with rootless Podman (systemctl --user enable --now podman.socket), or use Docker."
    init_uid=${INIT_UID:-$(id -u)}
    if [ "$init_uid" = 0 ]; then
      echo "init.sh: rootful Podman is not supported: this is running as root, and nothing would guard the host from tenant containers. $rootless_hint" >&2
      exit 1
    fi
    if [ ! -e "$engine_socket" ]; then
      echo "init.sh: no engine socket at $engine_socket to check for rootless Podman. Start it first (systemctl --user enable --now podman.socket), or set --engine-socket." >&2
      exit 1
    fi
    socket_owner=$(ls -nLd -- "$engine_socket" | awk '{print $3}')
    if [ "$socket_owner" != "$init_uid" ]; then
      echo "init.sh: rootful Podman is not supported: $engine_socket belongs to uid $socket_owner, not this user, and nothing would guard the host from tenant containers. $rootless_hint" >&2
      exit 1
    fi
    # The owner of a file proves nothing alone: ask the engine. The engine proxy asks it again on every start.
    rootless=$(${PODMAN_INFO:-podman --url "unix://$engine_socket" info --format '{{.Host.Security.Rootless}}'} 2>/dev/null || true)
    case $rootless in
      true) ;;
      false)
        echo "init.sh: rootful Podman is not supported: the engine at $engine_socket says it is not rootless, and nothing would guard the host from tenant containers. $rootless_hint" >&2
        exit 1 ;;
      *)
        echo "init.sh: the engine at $engine_socket did not say whether it is rootless. Check it answers (systemctl --user enable --now podman.socket), or set --engine-socket." >&2
        exit 1 ;;
    esac
    check_podman_healthchecks
    engine_socket_uid=0
    engine_socket_gid=0
    ;;
  *) echo "init.sh: --engine must be docker or podman" >&2; exit 2 ;;
esac

[ -z "$host_metrics" ] || check_host_metrics_mount

# Docker has no per-mount noexec, so apps' disks are directories under a root made noexec by
# app-disk-root.sh (EXC-844). Without the mount the disks would be executable and nobody told.
app_disks=
compose_files=compose.yaml
compose_file_line=
case $app_disk_root in
  /?* ) ;;
  *) echo "init.sh: --app-disk-root must be an absolute path" >&2; exit 2 ;;
esac
case $app_disk_root in
  *[!A-Za-z0-9/._-]* | */ | *//* | */./* | */../* | */. | */..) echo "init.sh: --app-disk-root must be a clean path of letters, digits and / . _ -" >&2; exit 2 ;;
esac
if [ -n "$apps" ] && [ "$engine" = docker ]; then
  options=$(findmnt -n --target "$app_disk_root" -o OPTIONS 2>/dev/null || true)
  for needed in noexec nosuid nodev; do
    case ",$options," in
      *",$needed,"*) ;;
      *) echo "init.sh: $app_disk_root is not a mount with $needed, where apps' disks go. As root: ./app-disk-root.sh --root $app_disk_root, then run this again (see --app-disk-root)." >&2
         exit 1 ;;
    esac
  done
  # The same rule app-disk-root.sh holds: a real number, not root, and nobody who logs in.
  case ${app_disk_uid:-61000} in
    "" | *[!0-9]* | 0 | ?????????*) echo "init.sh: --app-disk-uid must be a number from 1 to 99999999" >&2; exit 2 ;;
  esac
  login=$(getent passwd "${app_disk_uid:-61000}" | awk -F: '$7 !~ /(nologin|false)$/ && $7 != "" {print $1}')
  if [ -n "$login" ]; then
    echo "init.sh: --app-disk-uid ${app_disk_uid:-61000} is $login, who can log in; use a number no account has (the default is 61000)" >&2; exit 2
  fi
  app_disks="# Apps' disks are directories here, on a noexec mount (EXC-844).
APP_DISK_ROOT=$app_disk_root
APP_DISK_UID=${app_disk_uid:-61000}"
  compose_files=$compose_files:compose.app-disks.yaml
fi

# The registry of built images keeps them on a disk of a fixed size (EXC-677), which only root can
# mount: without it zot would write to this host's own disk with no limit and nobody told.
registry=
case $app_registry_root in
  /?*) ;;
  *) echo "init.sh: --app-registry-root must be an absolute path" >&2; exit 2 ;;
esac
case $app_registry_root in
  *[!A-Za-z0-9/._-]* | */ | *//* | */./* | */../* | */. | */..) echo "init.sh: --app-registry-root must be a clean path of letters, digits and / . _ -" >&2; exit 2 ;;
esac
if [ -n "$app_registry" ]; then
  arch=${HOST_ARCH:-$(uname -m)}
  if [ "$arch" != x86_64 ]; then
    echo "init.sh: --app-registry needs an x86_64 host: the registry's pinned image does not run on $arch" >&2
    exit 1
  fi
  options=$(findmnt -n --mountpoint "$app_registry_root" -o OPTIONS 2>/dev/null || true)
  for needed in nosuid nodev noexec; do
    case ",$options," in
      *",$needed,"*) ;;
      *) echo "init.sh: $app_registry_root is not the registry's disk, a mount with $needed. As root: ./app-registry-disk.sh --root $app_registry_root, then run this again (see --app-registry-root)." >&2
         exit 1 ;;
    esac
  done
  # The registry is uid 65533 in its container, a uid no other service or image runs as, and the disk must be its
  # own or it cannot write it. On rootless Podman that uid is one of this user's subordinate ids on the host.
  registry_uid=65533
  if [ "$engine" = podman ]; then
    registry_uid=$(${PODMAN_UID_MAP:-podman unshare cat /proc/self/uid_map} 2>/dev/null | awk '$1 <= 65533 && 65533 < $1 + $3 {printf "%.0f", $2 + 65533 - $1; exit}')
    if [ -z "$registry_uid" ]; then
      echo "init.sh: could not read which host id this user's containers run uid 65533 as (podman unshare cat /proc/self/uid_map); --app-registry needs it" >&2
      exit 1
    fi
  fi
  registry_owner=$(stat -c %u "$app_registry_root" 2>/dev/null || true)
  if [ -n "$registry_owner" ] && [ "$registry_owner" != "$registry_uid" ]; then
    if [ "$engine" = podman ]; then
      echo "init.sh: $app_registry_root belongs to uid $registry_owner; on rootless Podman the registry writes it as uid $registry_uid. As root: ./app-registry-disk.sh --podman-user $(id -un) --root $app_registry_root (a disk made for another uid: chown -R it to $registry_uid first), then run this again." >&2
    else
      echo "init.sh: $app_registry_root belongs to uid $registry_owner; the registry writes it as uid $registry_uid. As root: ./app-registry-disk.sh --uid $registry_uid --root $app_registry_root (a disk made for another uid: chown -R it to $registry_uid first), then run this again." >&2
    fi
    exit 1
  fi
  if [ "$engine" = podman ] && [ -z "$registry_owner" ]; then
    echo "init.sh: $app_registry_root belongs to uid nobody known; on rootless Podman the registry writes it as uid $registry_uid. As root: ./app-registry-disk.sh --podman-user $(id -un) --root $app_registry_root, then run this again." >&2
    exit 1
  fi
  registry="# The registry of built images keeps them on this capped disk (EXC-677).
APP_REGISTRY_ROOT=$app_registry_root"
  compose_files=$compose_files:compose.app-registry.yaml
fi
[ "$compose_files" = compose.yaml ] || compose_file_line="COMPOSE_FILE=$compose_files"

# Certificate authorities refuse example, reserved and malformed addresses as the account's
# contact, so a public domain would never get a certificate and nothing would say why (EXC-1120).
check_certificate_email() {
  case $(printf '%s' "$admin_email" | tr '[:upper:]' '[:lower:]') in
    *[[:space:]]* | *'<'* | *'>'* | *@*@* | *@.* | *..* | *.) ;;
    *@example.com | *@example.net | *@example.org | *.example | *.test | *.invalid | *.localhost | *.local) ;;
    ?*@?*.?*) return 0 ;;
  esac
  echo "init.sh: --admin-email $(printf '%s' "$admin_email" | tr -d '\r\n') cannot be used: certificate authorities refuse example, reserved and malformed addresses, so Studio would never get a certificate. Use your own address." >&2
  exit 2
}

secret() { od -An -N32 -tx1 /dev/urandom | tr -d ' \n'; }

case $domain in
  localhost | *.localhost) tls=internal ;;
  *[!0-9.]*) check_certificate_email; tls=$admin_email ;;
  *) echo "init.sh: Studio and the API are served on subdomains; use a DNS name (for a bare address, $domain.sslip.io)" >&2; exit 2 ;;
esac

# Rootless Podman: tenant limits need the cpu and memory cgroup controllers
# delegated to this user, and ports below ip_unprivileged_port_start are out
# of reach of the edge.
edge_ports=
if [ "$engine" = podman ]; then
  controllers=${CGROUP_CONTROLLERS:-$(cat "/sys/fs/cgroup/user.slice/user-$(id -u).slice/user@$(id -u).service/cgroup.controllers" 2>/dev/null)}
  for needed in cpu memory; do
    case " $controllers " in
      *" $needed "*) ;;
      *) echo "init.sh: the $needed cgroup controller is not delegated to $(id -un); projects run with CPU and memory limits." >&2
         echo "  As root: mkdir -p /etc/systemd/system/user@.service.d && printf '[Service]\\nDelegate=cpu cpuset io memory pids\\n' > /etc/systemd/system/user@.service.d/delegate.conf && systemctl daemon-reload, then log in again." >&2
         exit 1 ;;
    esac
  done
  port_start=${UNPRIVILEGED_PORT_START:-$(cat /proc/sys/net/ipv4/ip_unprivileged_port_start)}
  if [ "$port_start" -gt 80 ]; then
    if [ "$tls" != internal ]; then
      echo "init.sh: Let's Encrypt needs ports 80 and 443, which rootless Podman cannot open here." >&2
      echo "  As root: echo 'net.ipv4.ip_unprivileged_port_start=80' > /etc/sysctl.d/90-excalibase.conf && sysctl --system" >&2
      exit 1
    fi
    edge_ports="EDGE_HTTP_PORT=8080
EDGE_HTTPS_PORT=8443"
  fi
fi
# On an SELinux host a confined container may not connect to the engine socket.
selinux_label=
if [ "${SELINUX_MODE:-$(getenforce 2>/dev/null || echo Disabled)}" = Enforcing ]; then
  selinux_label="ENGINE_PROXY_SELINUX_LABEL=disable"
fi

# Auth hooks may call only public addresses, and this host's own is one: refuse
# what its names resolve to (a host behind NAT does not hold that address) and
# every global address on its interfaces (behind a CDN the names resolve to the CDN).
hooks=
if [ -n "$auth_hooks" ]; then
  resolved=$(for name in "studio.$domain" "api.$domain" "files.$domain" "$app_domain"; do
    ${RESOLVE_HOSTS:-getent ahosts} "$name" 2>/dev/null | awk '{print $1}'
  done | awk '/:/ || /^[0-9.]+$/' | sort -u)
  if [ -z "$resolved" ]; then
    echo "init.sh: --auth-hooks: no name of this install resolves yet; point api.$domain at this host first, or write the host's public addresses to AUTH_HOOKS_DENY_CIDRS yourself" >&2
    exit 1
  fi
  list_addresses=${LIST_ADDRESSES:-ip -o addr show scope global}
  if command -v "${list_addresses%% *}" >/dev/null 2>&1; then
    local_addresses=$($list_addresses | awk '$3 == "inet" || $3 == "inet6" {sub(/\/.*/, "", $4); print $4}' | sort -u)
    for address in $resolved; do
      if ! printf '%s\n' "$local_addresses" | grep -qxF "$address"; then
        echo "init.sh: WARNING: --auth-hooks: $address (from DNS) is not on this host's interfaces; behind a CDN, proxy or NAT, add the host's public address to AUTH_HOOKS_DENY_CIDRS" >&2
      fi
    done
  else
    local_addresses=
    echo "init.sh: WARNING: --auth-hooks: '${list_addresses%% *}' not found, so this host's interface addresses were not read; add its public addresses to AUTH_HOOKS_DENY_CIDRS yourself" >&2
  fi
  own=$(printf '%s\n%s\n' "$resolved" "$local_addresses" | sort -u \
    | awk '/:/ {printf "%s%s/128", sep, $1; sep=","; next} /^[0-9.]+$/ {printf "%s%s/32", sep, $1; sep=","}')
  hooks="# Addresses the install's names resolved to and the host's interface addresses at init, refused to auth hooks.
AUTH_HOOKS_DENY_CIDRS=$own"
fi

# Log drains read the stored logs, so they bring them; the IPv6 table is
# mounted only where the host has one.
drains=
if [ -n "$log_drains" ]; then
  host_logs="HOST_LOGS_LOKI_URL=http://loki:3100"
  inet6=${HOST_IF_INET6:-/proc/1/net/if_inet6}
  [ -r "$inet6" ] || inet6=/dev/null
  # A host behind NAT does not hold the address its names point at: refuse those too.
  own=$(for name in "studio.$domain" "api.$domain" "files.$domain" "$app_domain"; do
    ${RESOLVE_HOSTS:-getent ahosts} "$name" 2>/dev/null | awk '{print $1}'
  done | sort -u | awk '/:/ {printf "%s%s/128", sep, $1; sep=","; next} /^[0-9.]+$/ {printf "%s%s/32", sep, $1; sep=","}')
  drains="LOG_FORWARDER_TOKEN=$(secret)
# Addresses the install's names resolved to at init, refused to drains. Behind a CDN or proxy, remove its addresses.
LOG_FORWARDER_EXTRA_DENY_CIDRS=$own
HOST_IF_INET6_SOURCE=$inet6"
fi

umask 077
cat >"$env_file" <<ENV
# Written by init.sh on $(date -u +%Y-%m-%dT%H:%M:%SZ). Keep it private and with the volumes.
EXCALIBASE_DOMAIN=$domain
# "internal" (the edge's own CA) or the ACME account address for Let's Encrypt.
EXCALIBASE_TLS=$tls
# Who may open Studio, space-separated CIDRs. Narrow it to your own addresses if you can.
STUDIO_ALLOW_CIDRS=$studio_allow
ADMIN_EMAIL=$admin_email
POSTGRES_PASSWORD=$(secret)
SETUP_TOKEN=$(secret)
TRIAGE_OWNER_REF_KEY=$(secret)
# Keys the digest a deleted account's address becomes after 20 days. Never change it: the addresses already hashed would stop matching.
ACCOUNT_EMAIL_HASH_KEY=$(secret)
# The bundled object store (backups, customer files): its root key and one key per bucket.
OBJECTSTORE_ROOT_SECRET=$(secret)
OBJECTSTORE_BACKUPS_SECRET=$(secret)
OBJECTSTORE_FILES_SECRET=$(secret)
FILES_PUBLIC_URL=https://files.$domain${edge_ports:+:8443}
# Links to a public bucket's files: the platform's public origin answers only for public buckets.
STORAGE_PUBLIC_URL=https://api.$domain${edge_ports:+:8443}/storage/v1/public-origin
# Every file link names the platform's own address (EXC-1076); Studio's page policy allows uploads to it.
API_PUBLIC_ORIGIN=https://api.$domain${edge_ports:+:8443}
ENGINE_SOCKET=$engine_socket
ENGINE_SOCKET_UID=$engine_socket_uid
ENGINE_SOCKET_GID=$engine_socket_gid
# Apps are served at <app>-<project>.$app_domain; point *.$app_domain at this host.
APP_DOMAIN=$app_domain
APP_SANDBOX_RUNTIME=$app_sandbox
# Rootless Podman without a sandbox: per-app user ranges (auto, per-app or shared). See init.sh --grow-subids.
APP_USERNS=$app_userns
ENV
# Rootless Podman's bridges are in the user's own namespace: no host firewall to set.
# On Docker, either the firewall or an explicit off, which preflight requires (EXC-683).
profiles=
firewall_env=
if [ "$engine" = docker ] && [ -n "$host_firewall" ]; then
  # The firewall lets tenants' DNS through only to the resolvers Docker forwards to:
  # systemd-resolved's upstream file when /etc/resolv.conf names only its stub, as Docker reads it.
  etc_resolv=${HOST_ETC_RESOLV_CONF:-/etc/resolv.conf}
  resolv=/etc/resolv.conf
  if ! awk '$1 == "nameserver" && $2 !~ /^(127\.|::1$)/ { found = 1 } END { exit !found }' "$etc_resolv" 2>/dev/null &&
    [ -r "${HOST_SYSTEMD_RESOLV_CONF:-/run/systemd/resolve/resolv.conf}" ]; then
    resolv=/run/systemd/resolve/resolv.conf
  fi
  firewall_env="HOST_RESOLV_CONF=$resolv"
  # The tenant fence (EXC-683) sees traffic between two tenant databases only with br_netfilter on; without it the
  # host firewall stays unhealthy and tenants do not start. Say so here, where the fix is one command away.
  bridge_nf=${HOST_BRIDGE_NF_DIR:-/proc/sys/net/bridge}
  if [ "$(cat "$bridge_nf/bridge-nf-call-iptables" 2>/dev/null || echo off)" != 1 ] || [ "$(cat "$bridge_nf/bridge-nf-call-ip6tables" 2>/dev/null || echo off)" != 1 ]; then
    echo "init.sh: warning: net.bridge.bridge-nf-call-iptables or -ip6tables is not 1 here (br_netfilter not loaded). The host firewall keeps tenants from reaching each other only with it: sudo modprobe br_netfilter and set it (docs/deployment/docker-local.md, tenant databases), or the firewall stays unhealthy." >&2
  fi
elif [ "$engine" = docker ]; then
  firewall_env="HOST_FIREWALL=off"
fi
if [ -n "$host_logs" ]; then
  logs_profile=hostlogs
  [ -z "$host_logs_s3" ] || logs_profile=hostlogs-s3
  profiles=${profiles:+$profiles,}$logs_profile
fi
[ -n "$log_drains" ] && profiles=${profiles:+$profiles,}logdrains
s3_env=
mkdir -p "$(dirname "$env_file")/edge/s3.d"
if [ -n "$s3_endpoint" ]; then
  profiles=${profiles:+$profiles,}s3
  # The address Studio shows S3 clients (the key page's endpoint and --endpoint-url).
  s3_env="S3_PUBLIC_URL=https://s3.$domain${edge_ports:+:8443}"
  cat >"$(dirname "$env_file")/edge/s3.d/s3.caddy" <<'CADDY'
s3.{$EXCALIBASE_DOMAIN} {
	import tls_mode
	import security_headers
	# Objects stream both ways: no body cap, no buffering. The gateway bounds what a request may send.
	handle {
		reverse_proxy s3gateway:8333 {
			flush_interval -1
		}
	}
}
CADDY
  # Site config holds no secret; the edge runs as another user with no capabilities, and umask 077 would shut it out.
  chmod 755 "$(dirname "$env_file")/edge/s3.d"
  chmod 644 "$(dirname "$env_file")/edge/s3.d/s3.caddy"
else
  rm -f "$(dirname "$env_file")/edge/s3.d/s3.caddy"
fi
profiles=${profiles:+COMPOSE_PROFILES=$profiles}
logs_s3_blanks=
# The first day the bucket is used: tomorrow, so what is written today stays readable on the volume.
[ -n "$host_logs_s3" ] && logs_s3_blanks="LOG_S3_ENDPOINT=
LOG_S3_BUCKET=
LOG_S3_REGION=
LOG_S3_FROM=$(date -u -d tomorrow +%F)
LOG_S3_ACCESS_KEY_ID=
LOG_S3_SECRET_ACCESS_KEY="
for line in "$edge_ports" "$selinux_label" "$manual_unseal" "$apps" "$app_disks" "$registry" "$compose_file_line" "$documentdb" "$host_metrics" "$host_logs" "$logs_s3_blanks" "$profiles" "$firewall_env" "$hooks" "$drains" "$s3_env"; do
  [ -n "$line" ] && printf '%s\n' "$line" >>"$env_file"
done
chmod 600 "$env_file"
port=${edge_ports:+:8443}
echo "init.sh: wrote $env_file (Studio: https://studio.$domain$port, API: https://api.$domain$port)"
echo "init.sh: after 'up -d', 'logs bootstrap' shows the admin's generated password, once."
echo "init.sh: the admin's first sign-in asks to set up two-step sign-in (an authenticator app)."
