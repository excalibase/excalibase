#!/bin/bash
# Boots the bundle from fresh state and walks a user's first hour: weak secret
# refused, install, sign in, a Postgres project through the engine proxy at its
# tier's limits, GraphQL and REST with a secret key, a backup and a file in the
# bundled object store (EXC-578).
#   boot-smoke.sh <docker|podman>      (COMPOSE="podman compose" DOCKER=podman for Podman)
# MANUAL_UNSEAL=1 installs with --manual-unseal (EXC-579): the admin initializes
# the vault, a provisioning restart seals it, and the CLI unseals it.
# APPS=1 installs with --apps and walks Containers (EXC-575, apps-journey.sh):
# under gVisor where the engine has runsc, else the documented opt-out
# (--app-sandbox none), which the run says. APP_SANDBOX forces either.
# FUNCTIONS=1 (with APPS=1, under gVisor) sets DENO_RUNTIME_IMAGE and DENO_RUNTIME_SECRET (which is what offers the docker function runtime) and walks edge functions
# on the host (EXC-965, functions-journey.sh): a function deployed through the real engine and runsc, and called.
# DOCUMENTDB=1 installs with --documentdb and walks DocumentDB (EXC-576,
# documentdb-journey.sh): mongosh on the host, Studio's browser, Mongo users,
# pause, resume, backup and restore.
# DOCUMENTDB_ENGINE=1 (with DOCUMENTDB=1) walks the engine serving
# DocumentDB projects (EXC-930, documentdb-engine-journey.sh): the platform files each project's engine
# record, a project's key reads and writes its own collections, and another project's key reaches none of
# them. Needs GRAPHQL_IMAGE to be an engine that serves document projects.
# DOCUMENTDB_REALTIME=1 (with DOCUMENTDB=1) turns realtime on
# and walks document watchers (EXC-929, documentdb-realtime-journey.sh); with DOCUMENTDB_ENGINE=1 and
# GRAPHQL_IMAGE as well, subscribers through the engine too.
# PG_BACKUPS=1 walks the Postgres project's default backups (EXC-593,
# postgres-backup-journey.sh): schedule, WAL archive, point-in-time and
# in-place restore, pause, purge.
# MYSQL=1 turns the mysql feature on and walks MySQL (EXC-592, mysql-journey.sh):
# TLS clients, backups, point-in-time and in-place restore, pause, purge.
# HOST_METRICS=1 installs with --host-metrics and walks host monitoring (EXC-670,
# monitoring-journey.sh): host and container samples, the database's figures,
# a down alert raised and resolved. Without it the monitoring routes are absent.
# HOST_LOGS=1 installs with --host-logs and walks stored log search (EXC-672,
# log-search-journey.sh): a project's line in Loki under its own labels, found
# by its search and not another project's, after a restart and the container's
# removal, and a deleted project's lines asked of Loki for that project alone
# (EXC-678, stored logs go with a deleted project). Without it no Loki runs. It removes the project's database container,
# so it runs last.
# REQUEST_METRICS=1 turns request charts and slow queries on and walks them (EXC-673,
# request-charts-journey.sh): calls and a slow statement show in their own project
# only, and tenant containers cannot reach the counters. Without it both are absent.
# SITE_BUILDS=1 turns on Sites and their git builds on this host (EXC-671,
# sitebuilds-journey.sh) against stand-ins for GitHub and Cloudflare: a signed
# push is built under the sandbox runtime behind the build egress proxy and deployed.
# LOG_DRAINS=1 (with HOST_LOGS=1) installs with --log-drains and walks log drains (EXC-658,
# log-drains-journey.sh) against a test HTTPS intake. Without it no forwarder runs and the
# drain routes answer 404.
# APP_REGISTRY=1 installs with --app-registry and walks the registry of built images (EXC-677,
# app-registry-journey.sh): provisioning pushes an image and reads it back, nothing is taken without a
# token, and a tenant database cannot reach it. It makes the registry's capped disk with sudo
# (app-registry-disk.sh) unless APP_REGISTRY_ROOT_DIR names a mount that is already there. Without it no registry runs.
# With APPS=1 and SITE_BUILDS=1 as well it walks git builds of an app (app-builds-journey.sh): the host builds a
# connected repository under the sandbox, provisioning pushes the image to that registry, loads it into the
# engine unnamed, and the app runs it by id and answers at its host.
# PLATFORM_TAG names locally built provisioning/studio images (default: TAG);
# GRAPHQL_IMAGE and AUTH_IMAGE locally built engine images.
# MAJOR_UPGRADE=1 walks a major upgrade left open by a firewall outage (EXC-683, major-upgrade-journey.sh):
# what it says, its delete, its cancel, the way out it names, and a teardown that takes the old database.
# With APPS=1, MULTI_DATABASE=1 adds a second database to the project (EXC-946, multi-database-journey.sh):
# only the project's apps reach it, with its own login; it is backed up, restored and deleted on its own.
# Every run checks the read address (EXC-666, read-address-journey.sh): one copy, none.
# Every run checks that a schema or permission change made in Studio reaches the engine at once (EXC-1100,
# schema-change-journey.sh).
# Every run walks realtime (EXC-612, realtime-journey.sh): a subscriber receives
# a table's changes across a NATS restart, a pause and a resume.
# Destroys the bundle's containers and volumes; never run it on an install you keep.
set -uo pipefail
# A run that outlives its deadline ends itself with a failure instead of waiting on the CI timeout.
# The default sits under the CI step's 80 minutes.
BOOT_SMOKE_DEADLINE=${BOOT_SMOKE_DEADLINE:-4500}
trap 'echo "FAIL boot-smoke passed its ${BOOT_SMOKE_DEADLINE}s deadline"; exit 1' USR1
( sleep "$BOOT_SMOKE_DEADLINE"; kill -USR1 $$ 2>/dev/null ) >/dev/null 2>&1 &
WATCHDOG=$!
trap 'kill $WATCHDOG 2>/dev/null; rm -f "$BUNDLE/.compose.mirror.yaml" "$BUNDLE/.compose.app-disks.mirror.yaml" "$BUNDLE/.compose.app-registry.mirror.yaml"' EXIT
ENGINE=${1:-docker}
BUNDLE=$(cd "$(dirname "$0")/.." && pwd)
TESTS=$BUNDLE/tests
# EXC-881: CI pulls Docker Hub images from its mirror (IMAGE_MIRROR); unset, the names are unchanged.
# shellcheck disable=SC1091
. "$BUNDLE/../ci/mirror-images.sh"
W=$(mktemp -d)
cp "$(dirname "$0")/boot-smoke.override.yml" "$W/override.yml"
# With a mirror the bundle's compose file is read through a copy that names it: beside the original,
# so its relative paths still hold. Nothing changes in the checked-in file.
COMPOSE_YAML=$BUNDLE/compose.yaml
if [ -n "${IMAGE_MIRROR:-}" ]; then
  COMPOSE_YAML=$BUNDLE/.compose.mirror.yaml
  MIRROR_LIST_FILE=$BUNDLE/../ci/mirror-images.txt
  rewrite_stream < "$BUNDLE/compose.yaml" > "$COMPOSE_YAML"
  rewrite_stream < "$W/override.yml" > "$W/override.mirror.yml" && mv "$W/override.mirror.yml" "$W/override.yml"
fi
# The engine images a shard names run from the mirror too.
[ -z "${GRAPHQL_IMAGE:-}" ] || GRAPHQL_IMAGE=$(mirror_ref "$GRAPHQL_IMAGE")
[ -z "${AUTH_IMAGE:-}" ] || AUTH_IMAGE=$(mirror_ref "$AUTH_IMAGE")
PORT=${EDGE_PORT:-28443}
COMPOSE=${COMPOSE:-"docker compose"}
DOCKER=${DOCKER:-docker}
P="-p excalibase-smoke --env-file $W/.env -f $COMPOSE_YAML -f $W/override.yml"
pass=0; fail=0
ok() { echo "PASS $*"; pass=$((pass+1)); }
ko() { echo "FAIL $*"; fail=$((fail+1)); }
# Logs are read whole before matching: with pipefail, `logs | grep -q` fails
# when grep stops early and the engine's log writer gets SIGPIPE (Podman 4.9).
logs_have() { local out; out=$($DOCKER logs "$1" 2>&1); grep -qF -- "$2" <<< "$out"; }
c() { curl -sk --max-time 30 --resolve studio.localhost:$PORT:127.0.0.1 --resolve api.localhost:$PORT:127.0.0.1 --resolve files.localhost:$PORT:127.0.0.1 "$@"; }
# vault_field <project> <role> <field>: a stored login read as the platform admin;
# the credentials route no longer returns a password (EXC-759).
vault_field() { c -H "Authorization: Bearer $T" "https://studio.localhost:$PORT/api/vault/secrets/projects/$1/credentials/$2" | python3 -c "import json,sys;print(json.load(sys.stdin).get(sys.argv[1],''))" "$3" 2>/dev/null; }
# Apps leave per-project networks and disks; they go with the managed containers.
wipe_managed() {
  $DOCKER rm -f "$SMOKE_DNS" "$SITE_FAKES" >/dev/null 2>&1
  # The realtime journey's bus listeners (documentdb-realtime-journey.sh), also a dead run's.
  $DOCKER rm -f $($DOCKER ps -aq --filter label=excalibase.smoke=listen) >/dev/null 2>&1
  # A DocumentDB gateway holds its database's network namespace: Podman removes it first.
  $DOCKER rm -f $($DOCKER ps -aq --filter label=excalibase.managed=true --filter name=-documentdb) >/dev/null 2>&1
  $DOCKER rm -f -v $($DOCKER ps -aq --filter label=excalibase.managed=true) >/dev/null 2>&1
  $DOCKER volume rm $($DOCKER volume ls -q --filter label=excalibase.managed=true) >/dev/null 2>&1
  $DOCKER network rm $($DOCKER network ls -q --filter label=excalibase.managed=true) >/dev/null 2>&1
}
# The host firewall's chains and jumps are the host's, not the compose project's: smoke-cleanup.sh removes them at
# the end only when this run owns them. The project's networks carry its compose label and go with it; nothing
# else is removed by name.
FW_IMAGE=docker.io/excalibase/provisioning:${PLATFORM_TAG:-${TAG:-latest}}
. "$TESTS/smoke-cleanup.sh"
. "$TESTS/restore-logs.sh"
smoke_teardown() {
  $COMPOSE $P down -v >/dev/null 2>&1
  wipe_managed
  $DOCKER network rm $($DOCKER network ls -q --filter label=com.docker.compose.project=excalibase-smoke) >/dev/null 2>&1
  fw_release
}
APP_ARGS=
if [ -n "${APPS:-}${SITE_BUILDS:-}" ]; then
  if [ -z "${APP_SANDBOX:-}" ]; then
    if $DOCKER info 2>/dev/null | grep -q runsc; then APP_SANDBOX=runsc; else APP_SANDBOX=none; fi
  fi
  [ "$APP_SANDBOX" = none ] && echo "info: no runsc on this engine: apps run with the documented opt-out, --app-sandbox none (no gVisor)"
  [ -n "${APPS:-}" ] && APP_ARGS="--apps --app-sandbox $APP_SANDBOX"
  # EXC-844: on Docker the apps' disks live under a noexec root, which init.sh --apps requires to exist.
  if [ -n "${APPS:-}" ] && [ "$ENGINE" = docker ]; then
    APP_DISK_ROOT_DIR=${APP_DISK_ROOT_DIR:-/var/lib/excalibase-app-disks-smoke}
    sudo sh "$BUNDLE/app-disk-root.sh" --root "$APP_DISK_ROOT_DIR" || { echo "could not make the noexec app disk root"; exit 1; }
    APP_ARGS="$APP_ARGS --app-disk-root $APP_DISK_ROOT_DIR"
    # The compose files are named with -f below, so the COMPOSE_FILE line init.sh writes is not read:
    # the app disks file is named here too, with the proxy's image from this checkout like the rest.
    DISKS_YAML=$BUNDLE/compose.app-disks.yaml
    if [ -n "${IMAGE_MIRROR:-}" ]; then
      DISKS_YAML=$BUNDLE/.compose.app-disks.mirror.yaml
      rewrite_stream < "$BUNDLE/compose.app-disks.yaml" > "$DISKS_YAML"
    fi
    printf 'services:\n  bridges-owner:\n    image: docker.io/excalibase/provisioning:${PLATFORM_TAG:-${TAG:-latest}}\n' > "$W/app-disks.override.yml"
    [ -z "${IMAGE_MIRROR:-}" ] || { rewrite_stream < "$W/app-disks.override.yml" > "$W/app-disks.override.mirror.yml" && mv "$W/app-disks.override.mirror.yml" "$W/app-disks.override.yml"; }
    DISKS_ARGS="-f $DISKS_YAML -f $W/app-disks.override.yml"
  fi
fi
# EXC-677: the registry's images live on a capped disk only root can mount; init.sh --app-registry requires it.
REGISTRY_ARGS=
if [ -n "${APP_REGISTRY:-}" ]; then
  REGISTRY_ROOT=${APP_REGISTRY_ROOT_DIR:-/var/lib/excalibase-app-registry-smoke}
  findmnt -n --mountpoint "$REGISTRY_ROOT" >/dev/null 2>&1 \
    || sudo sh "$BUNDLE/app-registry-disk.sh" --root "$REGISTRY_ROOT" --size 1G $([ "$ENGINE" = podman ] && echo "--podman-user $(id -un)") || { echo "could not make the registry disk"; exit 1; }
  REGISTRY_ARGS="--app-registry --app-registry-root $REGISTRY_ROOT"
  # Named with -f like the app disks file, with the one-shot's image from this checkout.
  REGISTRY_YAML=$BUNDLE/compose.app-registry.yaml
  printf 'services:\n  app-registry-key:\n    image: docker.io/excalibase/provisioning:${PLATFORM_TAG:-${TAG:-latest}}\n  app-registry-disk:\n    image: docker.io/excalibase/provisioning:${PLATFORM_TAG:-${TAG:-latest}}\n' > "$W/app-registry.override.yml"
  if [ -n "${IMAGE_MIRROR:-}" ]; then
    REGISTRY_YAML=$BUNDLE/.compose.app-registry.mirror.yaml
    rewrite_stream < "$BUNDLE/compose.app-registry.yaml" > "$REGISTRY_YAML"
    rewrite_stream < "$W/app-registry.override.yml" > "$W/app-registry.override.mirror.yml" && mv "$W/app-registry.override.mirror.yml" "$W/app-registry.override.yml"
  fi
  DISKS_ARGS="${DISKS_ARGS:-} -f $REGISTRY_YAML -f $W/app-registry.override.yml"
fi
# The DNS server the apps journey verifies a custom domain against.
SMOKE_DNS=smoke-dns-excalibase
# GitHub and Cloudflare stand-ins for the site build journey.
SITE_FAKES=smoke-sitefakes
. "$TESTS/log-drains-journey.sh"
status() { c https://studio.localhost:$PORT/api/vault/status | python3 -c 'import json,sys;d=json.load(sys.stdin);print("uninitialized" if not d["initialized"] else ("sealed" if d["sealed"] else "open"))' 2>/dev/null; }

# From here a stopped run takes down what it made (smoke-cleanup.sh).
smoke_traps
echo "== fresh state"
cd "$BUNDLE"
# Before anything is taken down: beside another stack the run stops here (smoke-cleanup.sh).
smoke_enter || exit 2
$COMPOSE $P down -v --remove-orphans >/dev/null 2>&1
wipe_managed
drains_teardown
rm -f "$W/.env"
# Container names are fixed: another stack holding them would answer instead.
for name in excalibase-preflight excalibase-provisioning excalibase-edge; do
  if $DOCKER inspect "$name" >/dev/null 2>&1; then smoke_leave 2 "another stack holds $name; tear it down first"; fi
done

echo "== weak secret is refused"
./init.sh --env-file "$W/.env" --domain localhost --admin-email owner@example.com --engine "$ENGINE" >/dev/null || smoke_leave 1 "init refused"
sed -i 's/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=password123/' "$W/.env"
timeout 300 $COMPOSE $P up preflight >/dev/null 2>&1
pcode=$($DOCKER inspect excalibase-preflight --format '{{.State.ExitCode}}' 2>/dev/null)
if [ -n "$pcode" ] && [ "$pcode" != 0 ] && logs_have excalibase-preflight POSTGRES_PASSWORD; then ok "preflight refused password123"; else ko "preflight did not refuse password123 (exit '$pcode')"; fi
$COMPOSE $P down -v >/dev/null 2>&1; rm -f "$W/.env"

echo "== install"
./init.sh --env-file "$W/.env" --domain localhost --admin-email owner@example.com --engine "$ENGINE" ${MANUAL_UNSEAL:+--manual-unseal} $APP_ARGS $REGISTRY_ARGS ${DOCUMENTDB:+--documentdb} ${HOST_METRICS:+--host-metrics} ${HOST_LOGS:+--host-logs} ${LOG_DRAINS:+--log-drains} || smoke_leave 1 "init refused the install"
# The disks file needs the variables init.sh --apps just wrote, so it joins the compose arguments only now.
P="$P ${DISKS_ARGS:-}"
sed -i '/^EDGE_HTTP_PORT=\|^EDGE_HTTPS_PORT=/d; s|^FILES_PUBLIC_URL=.*|FILES_PUBLIC_URL=https://files.localhost:'"$PORT"'|; s|^STORAGE_PUBLIC_URL=.*|STORAGE_PUBLIC_URL=https://api.localhost:'"$PORT"'/storage/v1/public-origin|; s|^API_PUBLIC_ORIGIN=.*|API_PUBLIC_ORIGIN=https://api.localhost:'"$PORT"'|' "$W/.env"
[ -n "${APPS:-}" ] && echo "APP_DOMAIN_RESOLVER=$SMOKE_DNS:53" >> "$W/.env"
[ -n "${APP_REGISTRY:-}" ] && [ -n "${SITE_BUILDS:-}" ] && APP_PREVIEWS=1
# The read-only login and rotation ending old sessions (EXC-675, rotation-journey.sh).
# Stored logs go with a deleted project (EXC-678, log-search-journey.sh).
# Each project's function runtime as a gVisor container (EXC-965, functions-journey.sh).
if [ -n "${FUNCTIONS:-}" ]; then
  DENO_RUNTIME_SECRET=$(openssl rand -hex 24)
  printf 'DENO_RUNTIME_IMAGE=%s\nDENO_RUNTIME_SECRET=%s\n' \
    "$(mirror_ref docker.io/excalibase/deno-runtime:main-a5d6148@sha256:6fef932ecda5e78ecd2fbff79d9ffa5c40061506baaae8ca8d14955b1a6f62c4)" "$DENO_RUNTIME_SECRET" >> "$W/.env"
fi
# The apps journey deploys a catalog template, reached by its siblings by name (EXC-669).
# and the Cloudflare Tunnel connector, deployed with a made-up token (EXC-926).
# and a blue-green deploy with a switch back, behind a request loop through the edge (EXC-918).
# The deletion sweep looks every 15 minutes by default; each deletion a journey waits for would cost that.
echo "EXCALIBASE_DELETION_SWEEP_INTERVAL_SECONDS=15" >> "$W/.env"
# A second database in a project (EXC-946, multi-database-journey.sh), added through the project's container.
# The allow-list reports a single host's loopback-only database (EXC-665).
# Blocked addresses report host-only on a single host (EXC-923).
printf 'EDGE_BIND_ADDRESS=127.0.0.1\nEDGE_HTTP_PORT=%s\nEDGE_HTTPS_PORT=%s\n' $((PORT-363)) $PORT >> "$W/.env"
if [ -n "${SITE_BUILDS:-}" ]; then
  # Builds run under the apps' sandbox runtime, set here when apps are not installed.
  [ -z "${APPS:-}" ] && echo "APP_SANDBOX_RUNTIME=$APP_SANDBOX" >> "$W/.env"
  SITE_WEBHOOK_SECRET=$(openssl rand -hex 16)
  openssl genrsa -out "$W/github-app.pem" 2048 2>/dev/null && chmod 644 "$W/github-app.pem"
  cat >> "$W/.env" <<EOF
SITES_ENABLED=true
SITES_CLOUDFLARE_ACCOUNT_ID=smoke-account
SITES_CLOUDFLARE_API_TOKEN=smoke-token
SITES_DISPATCH_NAMESPACE=smoke-sites
SITES_HOSTS_KV_NAMESPACE_ID=smoke-kv
SITES_BASE_DOMAIN=sites.test
SITES_CLOUDFLARE_API_URL=http://$SITE_FAKES:8080/cf
SITES_GIT_BUILDS_ENABLED=true
BUILD_EGRESS_EXTRA_DENY_CIDRS=192.0.2.0/24
SITES_GITHUB_APP_ID=4242
SITES_GITHUB_APP_SLUG=smoke-app
SITES_GITHUB_CLIENT_ID=smoke-client
SITES_GITHUB_CLIENT_SECRET=smoke-client-secret
SITES_GITHUB_WEBHOOK_SECRET=$SITE_WEBHOOK_SECRET
SITES_GITHUB_API_URL=http://$SITE_FAKES:8080/gh
SITES_GITHUB_WEB_URL=http://$SITE_FAKES:8080/gh
SITES_GITHUB_APP_PRIVATE_KEY_FILE=/run/excalibase-github/app.pem
SITES_BUILD_EGRESS_ALLOW=$SITE_FAKES:8080
EOF
  printf 'services:\n  provisioning:\n    volumes:\n      - %s:/run/excalibase-github/app.pem:ro\n' "$W/github-app.pem" > "$W/sitebuilds.yml"
  P="$P -f $W/sitebuilds.yml"
  # The stand-ins install git (and git-daemon, which holds http-backend on Alpine) first, then join the platform and build egress networks.
  $DOCKER run -d --name "$SITE_FAKES" -v "$TESTS/sitebuild_fakes.py:/fakes.py:ro" "$(mirror_ref docker.io/library/python:3.13-alpine)" \
    sh -c 'apk add --no-cache git git-daemon >/dev/null && exec python3 /fakes.py 8080 /repos' >/dev/null
  $DOCKER network create --label excalibase.managed=true --label excalibase.component=site-build excalibase-net-build-egress >/dev/null
  $DOCKER network connect excalibase-net-build-egress "$SITE_FAKES"
fi
[ -n "${LOG_DRAINS:-}" ] && drains_setup
timeout 900 $COMPOSE $P up -d > "$W/up.log" 2>&1; up_rc=$?
echo "up exit $up_rc"
if [ "$up_rc" -ne 0 ]; then
  # Every later step waits on a stack that is not there: say why and stop (EXC-880).
  echo "== docker compose up failed (exit $up_rc); its output:"
  cat "$W/up.log"
  echo "== docker compose ps -a"
  $COMPOSE $P ps -a 2>&1
  # A one-shot that exited non-zero says why only in its own log.
  echo "== bootstrap and provisioning logs"
  $COMPOSE $P logs --no-color --tail 80 bootstrap provisioning 2>&1
  [ -n "${KEEP:-}" ] || { smoke_teardown; drains_teardown; }
  exit 1
fi
[ -n "${SITE_BUILDS:-}" ] && $DOCKER network connect excalibase-platform "$SITE_FAKES"
for i in $(seq 90); do [ "$($DOCKER inspect excalibase-objectstore-setup --format '{{.State.Status}}' 2>/dev/null)" = exited ] && break; sleep 2; done
if [ "$($DOCKER inspect excalibase-objectstore-setup --format '{{.State.ExitCode}}' 2>/dev/null)" = 0 ] && logs_have excalibase-objectstore-setup 'OBJECT STORE READY'; then
  ok "bundled object store set up"
else
  ko "objectstore-setup: $($DOCKER logs excalibase-objectstore-setup 2>&1 | tail -3)"
fi
for i in $(seq 90); do c -o /dev/null -w "%{http_code}" https://studio.localhost:$PORT/api/auth/me 2>/dev/null | grep -q 401 && break; sleep 2; done
for i in $(seq 60); do [ "$($DOCKER inspect excalibase-bootstrap --format '{{.State.Status}}' 2>/dev/null)" = exited ] && break; sleep 2; done
[ "$($DOCKER inspect excalibase-bootstrap --format '{{.State.ExitCode}}')" = 0 ] && ok "bootstrap completed" || ko "bootstrap exit $($DOCKER inspect excalibase-bootstrap --format '{{.State.ExitCode}}')"

# EXC-910: provisioning runs on a role that is no superuser, and the one-shot that made it finished.
[ "$($DOCKER inspect excalibase-platform-db-role --format '{{.State.ExitCode}}' 2>/dev/null)" = 0 ] && ok "platform-db-role completed" || ko "platform-db-role: $($DOCKER logs excalibase-platform-db-role 2>&1 | tail -3)"
platform_role=$($DOCKER exec excalibase-postgres psql -qtAX -U excalibase -d excalibase_platform -c "SELECT rolsuper::text || ' ' || (SELECT pg_catalog.pg_get_userbyid(datdba) FROM pg_database WHERE datname = 'excalibase_platform') FROM pg_roles WHERE rolname = 'platform'" 2>&1)
[ "$platform_role" = "false platform" ] && ok "the platform role owns its database and is no superuser" || ko "platform role: $platform_role"
connected_as=$($DOCKER exec excalibase-postgres psql -qtAX -U excalibase -d excalibase_platform -c "SELECT string_agg(DISTINCT usename, ',') FROM pg_stat_activity WHERE datname = 'excalibase_platform' AND application_name <> 'psql' AND usename <> 'excalibase'" 2>&1)
[ "$connected_as" = "platform" ] && ok "provisioning connects as the platform role" || ko "connections to the platform database: $connected_as"
superuser_password=$(sed -n 's/^POSTGRES_PASSWORD=//p' "$W/.env")
provisioning_env=$($DOCKER inspect excalibase-provisioning --format '{{range .Config.Env}}{{println .}}{{end}}')
if [ -z "$superuser_password" ] || [ -z "$provisioning_env" ]; then ko "could not read the superuser password or provisioning's environment"
elif printf '%s' "$provisioning_env" | grep -qF -- "$superuser_password"; then ko "provisioning holds the bootstrap superuser's password"
else ok "provisioning does not hold the bootstrap superuser's password"; fi

echo "== exposure"
published=$($DOCKER ps --filter name=excalibase- --format '{{.Names}} {{.Ports}}' | grep -- '->' | awk '{print $1}' | sort -u | tr '\n' ' ')
[ "$published" = "excalibase-edge " ] && ok "only the edge is published" || ko "published: $published"
mounts=$($DOCKER inspect excalibase-provisioning --format '{{range .Mounts}}{{.Source}} {{end}}')
case "$mounts" in *sock*) ko "provisioning mounts a socket: $mounts" ;; *) ok "provisioning holds no engine socket" ;; esac
# The api host answers a moment after the studio host (EXC-825): wait for any real reply, not a refused or bad-gateway one.
for i in $(seq 60); do
  code=$(c -o /dev/null -w '%{http_code}' https://api.localhost:$PORT/actuator/health 2>/dev/null)
  case "$code" in 000|502|503|504) sleep 2 ;; *) break ;; esac
done
c -o /dev/null -w '%{http_code}' https://api.localhost:$PORT/actuator/health | grep -q 404 && ok "api host hides actuator" || ko "actuator reachable"

echo "== studio sign-in"
PW=$($DOCKER logs excalibase-bootstrap 2>&1 | sed -n 's/.*password: //p' | tail -1)
T=$(c -X POST https://studio.localhost:$PORT/api/auth/login -H "X-Return-Session-Token: true" -H 'Content-Type: application/json' -d "{\"username\":\"admin\",\"password\":\"$PW\"}" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("token",""))')
[ -n "$T" ] && ok "admin signs in through the edge" || ko "sign-in failed"
if [ -n "${MANUAL_UNSEAL:-}" ]; then
  echo "== manual unseal: the admin initializes the vault"
  [ "$(status)" = uninitialized ] && ok "manual install waits uninitialized" || ko "vault is $(status) on a manual install"
  blog=$($DOCKER logs excalibase-bootstrap 2>&1)
  case "$blog" in *"the vault is uninitialized"*) ok "bootstrap says the vault waits for the admin" ;; *) ko "bootstrap did not report the waiting vault: $(echo "$blog" | tail -8)" ;; esac
  UNSEAL_KEY=$(c -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' https://studio.localhost:$PORT/api/vault/init -d '{"shares":1,"threshold":1}' | python3 -c 'import json,sys;print(json.load(sys.stdin)["shares"][0])' 2>/dev/null)
  [ -n "$UNSEAL_KEY" ] && [ "$(status)" = open ] && ok "vault initialized by the admin" || ko "vault init: $(status)"
fi
# The install runs with its default settings (EXC-1199), so the admin sets up two-step sign-in as a person
# does at the first sign-in; every later call here uses the same session. After a manual vault's
# initialization, as in Studio: the second step's secret is kept in the vault.
admin_post() { c -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' "https://studio.localhost:$PORT$1" -d "$2"; }
code=$(c -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $T" https://studio.localhost:$PORT/api/orgs)
[ "$code" = 403 ] && ok "a password-only admin is held until the second step is set up" || ko "password-only admin got $code, want 403"
SECRET=$(admin_post /api/auth/mfa/enroll "{\"password\":\"$PW\"}" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("secret",""))')
TOTP=$(python3 -c 'import base64,hmac,struct,sys,time
s=sys.argv[1]; k=base64.b32decode(s+"="*(-len(s)%8))
h=hmac.new(k,struct.pack(">Q",int(time.time())//30),"sha1").digest(); o=h[-1]&15
print("%06d" % ((struct.unpack(">I",h[o:o+4])[0]&0x7fffffff)%1000000))' "$SECRET")
admin_post /api/auth/mfa/enroll/confirm "{\"password\":\"$PW\",\"code\":\"$TOTP\"}" | grep -q '"enabled":true' && ok "the admin sets up two-step sign-in" || ko "two-step set-up failed"
# The installer's token: on its own volume, readable by nobody else, and in no environment or log.
boot_token=$($DOCKER exec excalibase-provisioning cat /bootstrap-token/token 2>/dev/null)
[ "${#boot_token}" = 64 ] && [ "$($DOCKER exec excalibase-provisioning stat -c '%a %u' /bootstrap-token/token)" = "600 1000" ] &&
  ok "the installer's token is a 0600 file of provisioning's user" || ko "installer token file"
if $DOCKER inspect excalibase-provisioning excalibase-bootstrap | grep -qF -- "$boot_token" ||
  $DOCKER logs excalibase-bootstrap 2>&1 | grep -qF -- "$boot_token" || $DOCKER logs excalibase-provisioning 2>&1 | grep -qF -- "$boot_token"; then
  ko "the installer's token shows in docker inspect or a log"
else ok "the installer's token is in no inspect output and no log"; fi
ORG=$(c -H "Authorization: Bearer $T" https://studio.localhost:$PORT/api/orgs | python3 -c 'import json,sys;d=json.load(sys.stdin);d=d if isinstance(d,list) else (d.get("orgs") or d.get("items"));print(d[0]["id"])')

echo "== postgres project"
R=$(c --max-time 600 -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' https://studio.localhost:$PORT/api/provision/ -d "{\"projectName\":\"shop\",\"orgId\":\"$ORG\",\"databaseType\":\"POSTGRESQL\",\"postgresVersion\":\"17\"}")
PID=$(echo "$R" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("projectId",""))' 2>/dev/null)
[ -n "$PID" ] || { ko "provision refused: $R"; }
st=
for i in $(seq 60); do st=$(c -H "Authorization: Bearer $T" https://studio.localhost:$PORT/api/provision/$PID/ | python3 -c 'import json,sys;d=json.load(sys.stdin);print(d.get("status"),d.get("failureReason") or "")' 2>/dev/null); case "$st" in ACTIVE*|FAILED*) break;; esac; sleep 3; done
case "$st" in ACTIVE*) ok "project ACTIVE" ;; *) ko "project status: $st" ;; esac
TC=$($DOCKER ps --filter label=excalibase.managed=true --filter name=-postgres --format '{{.Names}}' | head -1)
[ -n "$TC" ] && ok "tenant container $TC created through the proxy" || ko "no tenant container"
nets=$($DOCKER inspect "$TC" --format '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}' 2>/dev/null)
[ "$nets" = "excalibase-tenants " ] && ok "tenant on excalibase-tenants only" || ko "tenant networks: $nets"
tports=$($DOCKER port "$TC" 2>/dev/null | tr '\n' ' ')
case "$tports" in "") ko "tenant port unknown" ;; *0.0.0.0*|*::*|*"[::]"*) ko "tenant port on all addresses: $tports" ;; *) ok "tenant port on loopback ($tports)" ;; esac
$DOCKER logs excalibase-engine-proxy 2>&1 | grep -c ' 403 ' | xargs -I{} echo "info: proxy refusals during the run: {}"
. "$TESTS/read-address-journey.sh"
read_address_journey "$PID" postgres
. "$TESTS/host-firewall-journey.sh"
host_firewall_journey

echo "== allow-list"
AL=https://studio.localhost:$PORT/api/projects/$PID/db-endpoint/allowed-sources
access=$(c -H "Authorization: Bearer $T" "$AL" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("access",""))' 2>/dev/null)
[ "$access" = host ] && ok "allow-list says this host only" || ko "allow-list access: $access"
code=$(c -o /dev/null -w '%{http_code}' -X PUT -H "Authorization: Bearer $T" -H 'Content-Type: application/json' "$AL" -d '{"sources":["198.51.100.7"]}')
[ "$code" = 409 ] && ok "a single host refuses an allow-list change" || ko "allow-list PUT answered $code"

echo "== blocked addresses"
# The guard follows the edge datapath (DB_EDGE_DATAPATH=cilium); a single host has none, so it is not offered.
BANS=https://studio.localhost:$PORT/api/projects/$PID/db-endpoint/bans/
code=$(c -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $T" "$BANS")
[ "$code" = 404 ] && ok "blocked addresses are not offered on a single host" || ko "blocked addresses list answered $code"
code=$(c -o /dev/null -w '%{http_code}' -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' "$BANS" -d '{"cidr":"198.51.100.7","hours":2}')
[ "$code" = 404 ] && ok "a single host has no block to make" || ko "block POST answered $code"

echo "== tier limits"
mem=$($DOCKER inspect "$TC" --format '{{.HostConfig.Memory}} {{.HostConfig.NanoCpus}}' 2>/dev/null)
case "$mem" in "0 0"|"") ko "tenant has no limits ($mem)" ;; *) ok "tenant limited: memory/nanocpus $mem" ;; esac

echo "== data plane"
SLUG=$(c -H "Authorization: Bearer $T" https://studio.localhost:$PORT/api/orgs | python3 -c 'import json,sys;d=json.load(sys.stdin);d=d if isinstance(d,list) else (d.get("orgs") or d.get("items"));print(d[0].get("slug",""))')
q=$(c -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' https://studio.localhost:$PORT/api/schema/$PID/query -d '{"query":"CREATE TABLE notes (id serial primary key, body text not null); INSERT INTO notes (body) VALUES ('"'"'hello from a single host'"'"');"}' -w ' %{http_code}')
case "$q" in *" 200") ok "schema created through Studio's API" ;; *) ko "schema query: $q" ;; esac
KEY=$(c -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' https://studio.localhost:$PORT/api/projects/$PID/sdk-keys/ -d '{"name":"verify","keyType":"secret"}' | python3 -c 'import json,sys;print(json.load(sys.stdin).get("plaintext",""))')
[ -n "$KEY" ] && ok "secret key issued" || ko "no secret key"
AT=$(c -X POST -H 'Content-Type: application/json' https://api.localhost:$PORT/auth/$SLUG/$PID/token -d "{\"grant_type\":\"api_key\",\"api_key\":\"$KEY\"}" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("accessToken",""))')
[ -n "$AT" ] && ok "key exchanged at api.<domain>/auth" || ko "key exchange failed"
G=""
for i in $(seq 20); do G=$(c -X POST -H "Authorization: Bearer $AT" -H 'Content-Type: application/json' https://api.localhost:$PORT/$PID/graphql -d '{"query":"{ publicNotes { id body } }"}'); echo "$G" | grep -q 'hello from a single host' && break; sleep 3; done
echo "$G" | grep -q 'hello from a single host' && ok "GraphQL answers through the edge" || ko "GraphQL: $G"
RS=$(c -H "Authorization: Bearer $AT" https://api.localhost:$PORT/$PID/api/v1/notes)
echo "$RS" | grep -q 'hello from a single host' && ok "REST answers through the edge" || ko "REST: $RS"
AN=$(c -X POST -H 'Content-Type: application/json' https://api.localhost:$PORT/$PID/graphql -d '{"query":"{ publicNotes { id body } }"}' -w ' %{http_code}')
echo "$AN" | grep -q 'hello from a single host' && ko "anonymous read without a grant: $AN" || ok "no token, no rows (${AN: -3})"

. "$TESTS/schema-change-journey.sh"
. "$TESTS/realtime-journey.sh"

echo "== backups"
B=$(c -X POST -H "Authorization: Bearer $T" https://studio.localhost:$PORT/api/provision/$PID/backup/trigger -w ' %{http_code}')
case "$B" in *" 200"|*" 201"|*" 202") ok "manual backup taken (${B: -3})" ;; *) ko "manual backup: $B" ;; esac
L=$(c -H "Authorization: Bearer $T" https://studio.localhost:$PORT/api/provision/$PID/backup/list)
echo "$L" | grep -q '"COMPLETED"' && ok "backup listed COMPLETED" || ko "backups: ${L:0:300}"

echo "== customer files in the bundled store"
bq=$(c -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' https://studio.localhost:$PORT/api/projects/$PID/storage/buckets -d '{"name":"smoke-files","public":false}' -w ' %{http_code}')
case "$bq" in *" 200"|*" 201") ok "bucket created" ;; *) ko "bucket: $bq" ;; esac
printf 'kept on a single host' > "$W/hello.txt"
U=$(c -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' https://studio.localhost:$PORT/api/projects/$PID/storage/buckets/smoke-files/upload-url -d '{"key":"hello.txt","mimeType":"text/plain","size":21}')
URL=$(echo "$U" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("url",""))' 2>/dev/null)
case "$URL" in https://api.localhost:$PORT/storage/v1/object/upload/*) ok "upload link is on the API address (EXC-1076)" ;; *) ko "upload link: ${U:0:300}" ;; esac
case "$U" in *files.localhost*|*bkt_*|*excalibase-storage*|*X-Amz*) ko "upload answer names the store: ${U:0:300}" ;; *) ok "upload answer names no store" ;; esac
pre=$(c -i -X OPTIONS "$URL" -H "Origin: https://studio.localhost:$PORT" -H 'Access-Control-Request-Method: PUT' -H 'Access-Control-Request-Headers: content-type' | tr -d '\r' | grep -i '^access-control-allow-origin')
[ -n "$pre" ] && ok "browser preflight allowed ($pre)" || ko "no CORS on the file bucket"
put=$(c -o /dev/null -w '%{http_code}' -X PUT -H 'Content-Type: text/plain' --data-binary @"$W/hello.txt" "$URL")
[ "$put" = 200 ] && ok "file uploaded through the edge" || ko "upload PUT $put"
UID_=$(echo "$U" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("uploadId",""))' 2>/dev/null)
cf=$(c -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' https://studio.localhost:$PORT/api/projects/$PID/storage/buckets/smoke-files/confirm-upload -d "{\"key\":\"hello.txt\",\"uploadId\":\"$UID_\"}" -w ' %{http_code}')
case "$cf" in *" 200"|*" 201") ok "upload confirmed" ;; *) ko "confirm: $cf" ;; esac
DL=$(c -H "Authorization: Bearer $T" https://studio.localhost:$PORT/api/projects/$PID/storage/buckets/smoke-files/download-url/hello.txt | python3 -c 'import json,sys;print(json.load(sys.stdin).get("url",""))' 2>/dev/null)
[ "$(c "$DL")" = "kept on a single host" ] && ok "file downloaded with the same bytes" || ko "download: $(c "$DL" | head -c 200)"
[ "$(c -o /dev/null -w '%{http_code}' https://files.localhost:$PORT/excalibase-backups/)" = 404 ] && ok "the backup bucket is not served at files.<domain>" || ko "files.<domain> serves the backup bucket"

if [ -n "${MANUAL_UNSEAL:-}" ]; then
  echo "== manual unseal: a restart seals the vault; the CLI unseals it"
  $COMPOSE $P restart provisioning >/dev/null 2>&1
  for i in $(seq 60); do s_=$(status); [ -n "$s_" ] && break; sleep 2; done
  [ "$(status)" = sealed ] && ok "sealed after a restart" || ko "after a restart the vault is $(status)"
  cli=$(printf '%s\n%s\n' "$T" "$UNSEAL_KEY" | $DOCKER exec -i excalibase-provisioning excalibase-provisioning vault unseal 2>&1)
  case "$cli" in *"The vault is unsealed"*) ok "unsealed with the CLI" ;; *) ko "the CLI did not unseal: $cli" ;; esac
  [ "$(status)" = open ] && ok "vault open again" || ko "vault is $(status)"
  for i in $(seq 30); do G=$(c -X POST -H "Authorization: Bearer $AT" -H 'Content-Type: application/json' https://api.localhost:$PORT/$PID/graphql -d '{"query":"{ publicNotes { id body } }"}'); echo "$G" | grep -q 'hello from a single host' && break; sleep 3; done
  echo "$G" | grep -q 'hello from a single host' && ok "GraphQL answers after the unseal" || ko "GraphQL after unseal: $G"
  AT2=$(c -X POST -H 'Content-Type: application/json' https://api.localhost:$PORT/auth/$SLUG/$PID/token -d "{\"grant_type\":\"api_key\",\"api_key\":\"$KEY\"}" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("accessToken",""))' 2>/dev/null)
  [ -n "$AT2" ] && ok "a new key exchange works after the unseal" || ko "key exchange after the unseal failed"
  leaked=0
  for name in excalibase-provisioning excalibase-auth excalibase-bootstrap; do logs_have "$name" "$UNSEAL_KEY" && leaked=1; done
  $DOCKER exec excalibase-provisioning grep -rqF "$UNSEAL_KEY" /var/lib/excalibase 2>/dev/null && leaked=1
  [ "$leaked" = 0 ] && ok "the unseal key is in no log and not on provisioning's volume" || ko "the unseal key leaked"
fi

[ -n "${APPS:-}" ] && . "$TESTS/apps-journey.sh"
[ -n "${APPS:-}" ] && [ -n "${MULTI_DATABASE:-}" ] && . "$TESTS/multi-database-journey.sh"
[ -n "${SITE_BUILDS:-}" ] && . "$TESTS/sitebuilds-journey.sh"
if [ -n "${APP_REGISTRY:-}" ]; then
  . "$TESTS/app-registry-journey.sh"
  [ -n "${APPS:-}" ] && [ -n "${SITE_BUILDS:-}" ] && . "$TESTS/app-builds-journey.sh"
else
  $DOCKER inspect excalibase-app-registry >/dev/null 2>&1 && ko "a registry runs without --app-registry" || ok "no registry without --app-registry"
fi
[ -n "${FUNCTIONS:-}" ] && . "$TESTS/functions-journey.sh"
[ -n "${DOCUMENTDB:-}" ] && . "$TESTS/documentdb-journey.sh"
[ -n "${DOCUMENTDB:-}" ] && [ -n "${DOCUMENTDB_ENGINE:-}" ] && . "$TESTS/documentdb-engine-journey.sh"
[ -n "${DOCUMENTDB:-}" ] && [ -n "${DOCUMENTDB_REALTIME:-}" ] && . "$TESTS/documentdb-realtime-journey.sh"
[ -n "${MYSQL:-}" ] && . "$TESTS/mysql-journey.sh"
[ -n "${PG_BACKUPS:-}" ] && . "$TESTS/postgres-backup-journey.sh"
[ -n "${MAJOR_UPGRADE:-}" ] && . "$TESTS/major-upgrade-journey.sh"
if [ -n "${REQUEST_METRICS:-}" ]; then
  . "$TESTS/request-charts-journey.sh"
else
  rq=$(c -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $T" "https://studio.localhost:$PORT/api/provision/$PID/requests?range=1h")
  sq=$(c -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $T" "https://studio.localhost:$PORT/api/provision/$PID/slow-queries/")
  [ "$rq" = 200 ] && [ "$sq" = 200 ] && ok "request charts and slow queries are on by default (200)" || ko "by default: requests $rq, slow queries $sq (want 200)"
fi
if [ -n "${HOST_METRICS:-}" ]; then
  . "$TESTS/monitoring-journey.sh"
else
  hm=$(c -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $T" https://studio.localhost:$PORT/api/admin/monitoring/host)
  [ "$hm" = 200 ] && ok "host monitoring is on by default (200)" || ko "host monitoring answers $hm, want 200"
fi

if [ -n "${LOG_DRAINS:-}" ]; then
  drains_journey
else
  $DOCKER inspect excalibase-log-forwarder >/dev/null 2>&1 && ko "a log forwarder runs without --log-drains" || ok "no log forwarder without --log-drains"
  ld=$(c -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $T" "https://studio.localhost:$PORT/api/projects/$PID/log-drains/")
  [ "$ld" = 404 ] && ok "log drains are not offered without --log-drains (404)" || ko "log drains answer $ld without --log-drains"
fi

# Before the log search journey, which removes the project database container.
. "$TESTS/rotation-journey.sh"
rotation_journey "$PID" postgres "$TC"

if [ -n "${HOST_LOGS:-}" ]; then
  . "$TESTS/log-search-journey.sh"
else
  $DOCKER inspect excalibase-loki >/dev/null 2>&1 && ko "Loki runs without --host-logs" || ok "no Loki without --host-logs"
fi

echo "== studio health"
code=$(c -o /dev/null -w '%{http_code}' https://studio.localhost:$PORT/); h=$($DOCKER inspect excalibase-studio --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' 2>/dev/null)
[ "$code" = 200 ] && ok "studio serves through the edge (container health: $h)" || ko "studio $code"

echo "== result: $pass passed, $fail failed"
if [ "$fail" -gt 0 ]; then
  $COMPOSE $P ps -a 2>&1 | tail -20
  $COMPOSE $P logs --tail 400 provisioning engine-proxy 2>&1 | tail -600
  # Who was let through to the tenants' databases, and when (EXC-683).
  $DOCKER logs -t --tail 60 excalibase-host-firewall 2>&1
fi
[ -n "${KEEP:-}" ] || { smoke_teardown; drains_teardown; }
[ "$fail" -eq 0 ]
