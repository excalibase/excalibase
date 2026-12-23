#!/usr/bin/env sh
# EXC-489: init.sh writes a private .env of random secrets and refuses to
# overwrite one, so no install starts on a published or reused secret.
#
#   sh deploy/single-host/tests/init-env.sh
set -eu

DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
# The engine's own answer on whether it is rootless; a refusal below sets its own.
export PODMAN_INFO="echo true"
fail() { echo "FAIL: $*" >&2; exit 1; }

sh "$DIR/../init.sh" --env-file "$WORK/.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 >/dev/null
[ "$(stat -c %a "$WORK/.env")" = 600 ] || fail ".env is readable by others"

value() { sed -n "s/^$1=//p" "$WORK/.env"; }
for key in POSTGRES_PASSWORD SETUP_TOKEN TRIAGE_OWNER_REF_KEY ACCOUNT_EMAIL_HASH_KEY; do
  echo "$(value $key)" | grep -Eq '^[0-9a-f]{64}$' || fail "$key is not 64 random hex characters"
done
for key in OBJECTSTORE_ROOT_SECRET OBJECTSTORE_BACKUPS_SECRET OBJECTSTORE_FILES_SECRET; do
  echo "$(value $key)" | grep -Eq '^[0-9a-f]{64}$' || fail "$key is not 64 random hex characters"
done
[ "$(for key in POSTGRES_PASSWORD SETUP_TOKEN TRIAGE_OWNER_REF_KEY ACCOUNT_EMAIL_HASH_KEY OBJECTSTORE_ROOT_SECRET OBJECTSTORE_BACKUPS_SECRET OBJECTSTORE_FILES_SECRET; do value $key; done | sort -u | wc -l)" = 7 ] \
  || fail "two secrets are equal"
# An install made before the key gets one added, once, and a rerun leaves it as it is.
(umask 077; grep -v '^ACCOUNT_EMAIL_HASH_KEY=' "$WORK/.env" >"$WORK/old.env")
sh "$DIR/../init.sh" --add-email-hash-key --env-file "$WORK/old.env" >/dev/null
added=$(sed -n 's/^ACCOUNT_EMAIL_HASH_KEY=//p' "$WORK/old.env")
echo "$added" | grep -Eq '^[0-9a-f]{64}$' || fail "the key was not added to an older .env"
sh "$DIR/../init.sh" --add-email-hash-key --env-file "$WORK/old.env" >/dev/null
[ "$(sed -n 's/^ACCOUNT_EMAIL_HASH_KEY=//p' "$WORK/old.env")" = "$added" ] || fail "a rerun changed the key"
[ "$(grep -c '^ACCOUNT_EMAIL_HASH_KEY=' "$WORK/old.env")" = 1 ] || fail "the key line is there twice"
[ "$(stat -c %a "$WORK/old.env")" = 600 ] || fail "the older .env is readable by others"
if sh "$DIR/../init.sh" --add-email-hash-key --env-file "$WORK/missing.env" >/dev/null 2>&1; then fail "a missing .env was accepted"; fi
[ "$(value FILES_PUBLIC_URL)" = https://files.example.com ] || fail "file links are not served at files.<domain>"
[ "$(value API_PUBLIC_ORIGIN)" = https://api.example.com ] || fail "Studio's storage origin is not the platform's own address: $(value API_PUBLIC_ORIGIN)"
# A public bucket's links go through the platform's public origin, which checks the bucket is public; the bundled
# store alone answers 403 to an unsigned read.
[ "$(value STORAGE_PUBLIC_URL)" = https://api.example.com/storage/v1/public-origin ] || fail "public file links are not served by the public origin: $(value STORAGE_PUBLIC_URL)"
! grep -q '^VAULT_UNSEAL_PROVIDER' "$WORK/.env" || fail "manual unseal chosen without --manual-unseal"
# EXC-1199: init.sh's last lines say where the first password shows and that the admin sets up a second step.
last=$(sh "$DIR/../init.sh" --env-file "$WORK/last.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 | tail -3)
case $last in *"logs bootstrap"*"two-step sign-in"*) ;; *) fail "init.sh's last lines: $last" ;; esac
sh "$DIR/../init.sh" --env-file "$WORK/manual.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --manual-unseal >/dev/null
grep -q '^VAULT_UNSEAL_PROVIDER=manual$' "$WORK/manual.env" || fail "--manual-unseal not written"
! grep -q '^BACKUP_DEFAULT_' "$WORK/.env" || fail "init.sh wrote a backup target"
! grep -q '^HOST_METRICS_NET_DEV_SOURCE' "$WORK/.env" || fail "host network counters mounted without --host-metrics"
# EXC-1120: --host-metrics writes the mount only if the engine can make it. Some engines refuse a bind source
# under /proc/1/net, and `up -d` then fails. A stand-in engine (docker or podman) answers the probe here.
mkdir "$WORK/enginebin"
cat >"$WORK/enginebin/docker" <<'FAKE'
#!/bin/sh
echo "$*" >>"$FAKE_ENGINE_LOG"
case " $* " in *" inspect "*) echo healthy; exit 0 ;; *" rm "* | *" -d "*) exit 0 ;; esac
case $FAKE_ENGINE in
  mounts) exit 0 ;;
  unmountable) case " $* " in *" -v "*) echo "error mounting: no such file or directory" >&2; exit 125 ;; esac; exit 0 ;;
  *) exit 125 ;;
esac
FAKE
chmod +x "$WORK/enginebin/docker"
cp "$WORK/enginebin/docker" "$WORK/enginebin/podman"
# metrics_init <what the engine does> <env file name> <engine> <socket> [domain]
metrics_init() {
  : >"$WORK/engine.log"
  env PATH="$WORK/enginebin:$PATH" FAKE_ENGINE="$1" FAKE_ENGINE_LOG="$WORK/engine.log" \
    CGROUP_CONTROLLERS="cpu memory" UNPRIVILEGED_PORT_START=80 SELINUX_MODE=Disabled \
    sh "$DIR/../init.sh" --env-file "$WORK/$2" --domain mydomain.dev --admin-email me@mydomain.dev \
    --engine "$3" --engine-socket "$4" --engine-socket-gid 998 --host-metrics >/dev/null 2>"$WORK/err"
}
: >"$WORK/metrics.sock"
for engine in docker podman; do
  metrics_init mounts "$engine-mounts.env" "$engine" "$WORK/metrics.sock" || fail "$engine: --host-metrics refused: $(cat "$WORK/err")"
  grep -qx 'HOST_METRICS_NET_DEV_SOURCE=/proc/1/net/dev' "$WORK/$engine-mounts.env" || fail "$engine: --host-metrics not written"
  ! grep -q 'network' "$WORK/err" || fail "$engine: warned about a mount that works: $(cat "$WORK/err")"
  grep -q -- "unix://$WORK/metrics.sock .*-v /proc/1/net/dev:" "$WORK/engine.log" \
    || fail "$engine: the probe did not mount the counters on the install's engine: $(cat "$WORK/engine.log")"

  metrics_init unmountable "$engine-nomount.env" "$engine" "$WORK/metrics.sock" \
    || fail "$engine: an engine that cannot mount the counters refused the install: $(cat "$WORK/err")"
  ! grep -q '^HOST_METRICS_NET_DEV_SOURCE' "$WORK/$engine-nomount.env" \
    || fail "$engine: wrote a mount the engine cannot make"
  grep -q 'warning: .*network figures' "$WORK/err" || fail "$engine: left the host network figures out silently: $(cat "$WORK/err")"

  # Nothing learned (no image, no network): the line stays, as before.
  metrics_init broken "$engine-unknown.env" "$engine" "$WORK/metrics.sock" \
    || fail "$engine: a probe that could not run refused the install: $(cat "$WORK/err")"
  grep -qx 'HOST_METRICS_NET_DEV_SOURCE=/proc/1/net/dev' "$WORK/$engine-unknown.env" \
    || fail "$engine: a probe that could not run dropped the counters"
  grep -q 'could not check.*/proc/1/net/dev' "$WORK/err" || fail "$engine: a probe that could not run said nothing: $(cat "$WORK/err")"
done
! grep -q '^HOST_LOGS_LOKI_URL' "$WORK/.env" || fail "stored logs on without --host-logs"
# EXC-683: Docker installs guard the host from the platform's bridges unless told not to.
! grep -q '^COMPOSE_PROFILES' "$WORK/.env" || fail "the firewall is a profile again: off profiles, a gated service would start unguarded"
sh "$DIR/../init.sh" --env-file "$WORK/nofw.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --no-host-firewall >/dev/null
! grep -q '^COMPOSE_PROFILES' "$WORK/nofw.env" || fail "--no-host-firewall still runs it"
# Preflight stops an install with neither the firewall nor this explicit opt-out.
grep -qx 'HOST_FIREWALL=off' "$WORK/nofw.env" || fail "--no-host-firewall is not recorded as a choice"
! grep -q '^HOST_FIREWALL=' "$WORK/.env" || fail "a firewalled install says HOST_FIREWALL"
# The firewall allows DNS to the resolvers Docker forwards to: the file Docker reads.
grep -q '^HOST_RESOLV_CONF=/' "$WORK/.env" || fail "a firewalled install names no resolv.conf"
printf 'nameserver 10.0.0.2\n' >"$WORK/plain-resolv.conf"
HOST_ETC_RESOLV_CONF="$WORK/plain-resolv.conf" sh "$DIR/../init.sh" --env-file "$WORK/plain.env" --domain example.com \
  --admin-email me@mydomain.dev --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 >/dev/null
grep -qx 'HOST_RESOLV_CONF=/etc/resolv.conf' "$WORK/plain.env" || fail "HOST_RESOLV_CONF: $(grep HOST_RESOLV "$WORK/plain.env")"
printf 'nameserver 127.0.0.53\noptions edns0\n' >"$WORK/stub-resolv.conf"
printf 'nameserver 192.168.1.1\n' >"$WORK/upstream-resolv.conf"
HOST_ETC_RESOLV_CONF="$WORK/stub-resolv.conf" HOST_SYSTEMD_RESOLV_CONF="$WORK/upstream-resolv.conf" sh "$DIR/../init.sh" \
  --env-file "$WORK/resolved.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 >/dev/null
grep -qx 'HOST_RESOLV_CONF=/run/systemd/resolve/resolv.conf' "$WORK/resolved.env" \
  || fail "systemd-resolved's stub: Docker reads the upstream file, $(grep HOST_RESOLV "$WORK/resolved.env")"
sh "$DIR/../init.sh" --env-file "$WORK/logs.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --host-logs >/dev/null
grep -q '^HOST_LOGS_LOKI_URL=http://loki:3100$' "$WORK/logs.env" && grep -q '^COMPOSE_PROFILES=hostlogs$' "$WORK/logs.env" \
  || fail "--host-logs not written"
! grep -q '^LOG_FORWARDER' "$WORK/.env" "$WORK/logs.env" || fail "log drains on without --log-drains"
# EXC-905: --host-logs-s3 stores logs in S3-compatible storage; the values to fill come blank.
sh "$DIR/../init.sh" --env-file "$WORK/logs-s3.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --host-logs-s3 >/dev/null
grep -qx 'HOST_LOGS_LOKI_URL=http://loki:3100' "$WORK/logs-s3.env" && grep -qx 'COMPOSE_PROFILES=hostlogs-s3' "$WORK/logs-s3.env" \
  || fail "--host-logs-s3 profile: $(grep -E 'LOKI|PROFILES' "$WORK/logs-s3.env")"
grep -qx "LOG_S3_FROM=$(date -u -d tomorrow +%F)" "$WORK/logs-s3.env" || fail "LOG_S3_FROM is not tomorrow: $(grep LOG_S3_FROM "$WORK/logs-s3.env")"
for key in LOG_S3_ENDPOINT LOG_S3_BUCKET LOG_S3_REGION LOG_S3_ACCESS_KEY_ID LOG_S3_SECRET_ACCESS_KEY; do
  grep -qx "$key=" "$WORK/logs-s3.env" || fail "--host-logs-s3 wrote no blank $key"
done
! grep -q '^LOG_S3_' "$WORK/logs.env" "$WORK/.env" || fail "object storage values without --host-logs-s3"
if sh "$DIR/../init.sh" --env-file "$WORK/both.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --host-logs --host-logs-s3 >/dev/null 2>&1; then
  fail "--host-logs with --host-logs-s3 accepted: two stores"
fi
printf '#!/bin/sh\ncase $1 in api.*) echo "203.0.113.7 STREAM $1"; echo "2001:db8::7 STREAM $1" ;; esac\n' > "$WORK/resolve"; chmod +x "$WORK/resolve"
RESOLVE_HOSTS="$WORK/resolve" HOST_IF_INET6="$WORK/no-ipv6" sh "$DIR/../init.sh" --env-file "$WORK/drains.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --log-drains >/dev/null
for line in HOST_LOGS_LOKI_URL=http://loki:3100 COMPOSE_PROFILES=hostlogs,logdrains HOST_IF_INET6_SOURCE=/dev/null; do
  grep -qx "$line" "$WORK/drains.env" || fail "--log-drains did not write $line"
done
grep -qx 'LOG_FORWARDER_EXTRA_DENY_CIDRS=2001:db8::7/128,203.0.113.7/32' "$WORK/drains.env" || fail "--log-drains did not refuse the addresses the install's names resolve to"
sed -n 's/^LOG_FORWARDER_TOKEN=//p' "$WORK/drains.env" | grep -Eq '^[0-9a-f]{64}$' || fail "the forwarder token is not 64 random hex characters"
[ "$(value EXCALIBASE_DOMAIN)" = example.com ] || fail "domain not written"
[ "$(value ADMIN_EMAIL)" = me@mydomain.dev ] || fail "admin email not written"
[ "$(value EXCALIBASE_TLS)" = me@mydomain.dev ] || fail "a public domain must get ACME certificates for the admin address"
[ "$(value ENGINE_SOCKET_GID)" = 998 ] || fail "engine socket group not written"

# A second run keeps the secrets the database was initialised with.
first=$(value POSTGRES_PASSWORD)
if sh "$DIR/../init.sh" --env-file "$WORK/.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 >/dev/null 2>&1; then
  fail "init.sh overwrote an existing .env"
fi
[ "$(value POSTGRES_PASSWORD)" = "$first" ] || fail "existing secrets changed"

# localhost and bare addresses cannot get public certificates.
sh "$DIR/../init.sh" --env-file "$WORK/local.env" --domain localhost --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 >/dev/null
grep -q '^EXCALIBASE_TLS=internal$' "$WORK/local.env" || fail "localhost must use the internal CA"


# A bare address has no subdomains for Studio and the API.
if sh "$DIR/../init.sh" --env-file "$WORK/ip.env" --domain 203.0.113.7 --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 >/dev/null 2>&1; then
  fail "init.sh accepted a bare address"
fi

# EXC-1120: a public domain's certificates are registered to --admin-email, and certificate authorities refuse
# example, reserved and malformed addresses: Studio would never get a certificate, with nothing said.
mail_init() {
  rm -f "$WORK/mail.env"
  mail_status=0
  sh "$DIR/../init.sh" --env-file "$WORK/mail.env" --domain "$1" --admin-email "$2" \
    --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 >/dev/null 2>"$WORK/err" || mail_status=$?
}
newline_address=$(printf 'me@mydomain.dev\nEXTRA=1')
for address in you@example.com You@Example.COM a@example.org a@example.net a@foo.test a@foo.invalid a@foo.example \
  a@foo.localhost a@foo.local nodomain a@nodot @mydomain.dev a@ a@@mydomain.dev a@mydomain.dev. a@.dev \
  'a b@mydomain.dev' '<your-email>' "$newline_address"; do
  mail_init mydomain.dev "$address"
  [ "$mail_status" = 2 ] || fail "--admin-email '$address' on a public domain: exit $mail_status, want 2"
  [ ! -e "$WORK/mail.env" ] || fail "--admin-email '$address' refused but .env written"
  grep -q -- '--admin-email.*cannot be used.*own address' "$WORK/err" || fail "the refusal is not plain: $(cat "$WORK/err")"
done
# The control: a real-looking mailbox passes, including names that only resemble the reserved ones.
for address in me@mydomain.dev first.last+x@sub.mydomain.co.uk a@notexample.com a@test.dev a@example.dev; do
  mail_init mydomain.dev "$address"
  [ "$mail_status" = 0 ] || fail "--admin-email $address refused: $(cat "$WORK/err")"
  grep -qx "EXCALIBASE_TLS=$address" "$WORK/mail.env" || fail "$address is not the certificate account"
done
# localhost uses the edge's own CA: no authority sees the address.
mail_init localhost you@example.com
[ "$mail_status" = 0 ] || fail "a localhost install refused the example address: $(cat "$WORK/err")"
# The documented commands must not be refused when pasted with a real domain.
if grep -rnE -- '--admin-email [^ ]*@example' "$DIR/../../../README.md" "$DIR/../../../docs" "$DIR/../init.sh" \
  | grep -v -e '--domain localhost'; then
  fail "a documented command for a public domain passes an example address (use <your-email>)"
fi

# EXC-683: rootful Podman has neither the rootless exemption nor Docker's DOCKER-USER chain,
# so nothing would guard the host. A root-owned socket, or running as root, is refused.
refused_rootful() {
  if env CGROUP_CONTROLLERS="cpu memory" UNPRIVILEGED_PORT_START=80 "$@" sh "$DIR/../init.sh" --env-file "$WORK/rootful.env" --domain example.com \
    --admin-email me@mydomain.dev --engine podman $engine_socket_arg >"$WORK/out" 2>&1; then
    fail "rootful Podman accepted ($*, socket: $engine_socket_arg)"
  fi
  grep -q "rootful Podman" "$WORK/out" || fail "rootful Podman refused without saying so: $(cat "$WORK/out")"
  grep -q "rootless" "$WORK/out" || fail "the refusal does not say what to do: $(cat "$WORK/out")"
  [ ! -e "$WORK/rootful.env" ] || fail "rootful Podman refused but .env written"
}
: >"$WORK/podman.sock"
engine_socket_arg="--engine-socket /etc/passwd" refused_rootful
engine_socket_arg="--engine-socket $WORK/podman.sock" refused_rootful INIT_UID=0
# The file's owner proves nothing alone: a chowned rootful socket, or an engine that does not answer.
engine_socket_arg="--engine-socket $WORK/podman.sock" refused_rootful PODMAN_INFO="echo false"
if env PODMAN_INFO=false CGROUP_CONTROLLERS="cpu memory" UNPRIVILEGED_PORT_START=80 sh "$DIR/../init.sh" --env-file "$WORK/mute.env" --domain example.com \
  --admin-email me@mydomain.dev --engine podman --engine-socket "$WORK/podman.sock" >"$WORK/out" 2>&1; then
  fail "podman accepted with an engine that does not say it is rootless"
fi
grep -q "podman.socket" "$WORK/out" || fail "the refusal does not say how to start the socket: $(cat "$WORK/out")"
# A Podman that never runs healthchecks (a static build, no systemd timers) would leave
# `up -d` waiting forever with no error. Probed with a real container, through a stand-in here.
fake_podman() {
  mkdir -p "$WORK/fakebin"
  cat >"$WORK/fakebin/podman" <<FAKE
#!/bin/sh
for arg in "\$@"; do
  case "\$arg" in
    run) echo "\$*" >>"$WORK/probe.log"; [ "${2:-}" = no-run ] && exit 125; echo probe-id; exit 0 ;;
    inspect) echo "$1"; exit 0 ;;
    rm) echo removed >>"$WORK/probe.log"; exit 0 ;;
  esac
done
exit 0
FAKE
  chmod +x "$WORK/fakebin/podman"
  : >"$WORK/probe.log"
}
probed_init() {
  rm -f "$WORK/probed.env"
  env PATH="$WORK/fakebin:$PATH" INIT_HEALTH_PROBE_SECONDS=2 CGROUP_CONTROLLERS="cpu memory" UNPRIVILEGED_PORT_START=80 \
    sh "$DIR/../init.sh" --env-file "$WORK/probed.env" --domain example.com --admin-email me@mydomain.dev \
    --engine podman --engine-socket "$WORK/podman.sock" >"$WORK/out" 2>&1
}
fake_podman starting
if probed_init; then fail "a Podman that runs no healthchecks was accepted"; fi
grep -q "healthchecks" "$WORK/out" || fail "the refusal does not name healthchecks: $(cat "$WORK/out")"
grep -q "static" "$WORK/out" || fail "the refusal does not name the static build: $(cat "$WORK/out")"
[ ! -e "$WORK/probed.env" ] || fail "a refused engine still wrote .env"
grep -q removed "$WORK/probe.log" || fail "the probe container was left behind"
grep -q -- "--health-cmd" "$WORK/probe.log" || fail "the probe asked for no healthcheck: $(cat "$WORK/probe.log")"
fake_podman healthy
probed_init || fail "a Podman that runs healthchecks was refused: $(cat "$WORK/out")"
grep -q removed "$WORK/probe.log" || fail "the probe container was left behind on success"
# Nothing learned (no network for the image): not a reason to refuse a working Podman.
fake_podman unused no-run
probed_init || fail "a probe that could not run refused the install: $(cat "$WORK/out")"
grep -q "could not check" "$WORK/out" || fail "a probe that could not run said nothing: $(cat "$WORK/out")"
# No socket to check is no proof of a rootless engine.
if env CGROUP_CONTROLLERS="cpu memory" UNPRIVILEGED_PORT_START=80 sh "$DIR/../init.sh" --env-file "$WORK/nosock.env" --domain example.com \
  --admin-email me@mydomain.dev --engine podman --engine-socket "$WORK/absent.sock" >"$WORK/out" 2>&1; then
  fail "podman accepted with no socket to check"
fi
grep -q "podman.socket" "$WORK/out" || fail "the refusal does not say how to start the socket: $(cat "$WORK/out")"
# Rootless Podman: the proxy runs as the container's root, which is the
# unprivileged owner of the socket; low edge ports need the sysctl.
host() { env UNPRIVILEGED_PORT_START=1024 CGROUP_CONTROLLERS="cpuset cpu io memory pids" SELINUX_MODE=Disabled "$@"; }
host sh "$DIR/../init.sh" --env-file "$WORK/pm.env" --domain localhost --admin-email me@mydomain.dev \
  --engine podman --engine-socket "$WORK/podman.sock" >/dev/null || fail "podman init refused"
pm() { sed -n "s/^$1=//p" "$WORK/pm.env"; }
[ "$(pm ENGINE_SOCKET_UID):$(pm ENGINE_SOCKET_GID)" = 0:0 ] || fail "podman proxy is not the container root (the socket owner)"
[ "$(pm EDGE_HTTP_PORT):$(pm EDGE_HTTPS_PORT)" = 8080:8443 ] || fail "rootless edge not moved above the privileged ports"
! grep -q '^COMPOSE_PROFILES' "$WORK/pm.env" || fail "rootless Podman runs a host firewall it cannot set"
[ "$(pm FILES_PUBLIC_URL)" = https://files.localhost:8443 ] || fail "file links do not carry the moved edge port"
[ "$(pm API_PUBLIC_ORIGIN)" = https://api.localhost:8443 ] || fail "Studio's storage origin does not carry the moved edge port"
[ "$(pm STORAGE_PUBLIC_URL)" = https://api.localhost:8443/storage/v1/public-origin ] || fail "public file links do not carry the moved edge port"
if host sh "$DIR/../init.sh" --env-file "$WORK/pm2.env" --domain example.com --admin-email me@mydomain.dev \
  --engine podman --engine-socket "$WORK/podman.sock" >"$WORK/out" 2>&1; then
  fail "public domain accepted with ports 80/443 out of reach"
fi
grep -q ip_unprivileged_port_start "$WORK/out" || fail "refusal does not say how to open ports 80/443"
UNPRIVILEGED_PORT_START=80 CGROUP_CONTROLLERS="memory pids" SELINUX_MODE=Disabled sh "$DIR/../init.sh" --env-file "$WORK/pm3.env" \
  --domain example.com --admin-email me@mydomain.dev --engine podman --engine-socket "$WORK/podman.sock" >"$WORK/out" 2>&1 &&
  fail "podman accepted without the cpu controller delegated"
grep -q Delegate "$WORK/out" || fail "refusal does not say how to delegate cpu"
UNPRIVILEGED_PORT_START=80 CGROUP_CONTROLLERS="cpu memory pids" SELINUX_MODE=Enforcing sh "$DIR/../init.sh" --env-file "$WORK/pm4.env" \
  --domain example.com --admin-email me@mydomain.dev --engine podman --engine-socket "$WORK/podman.sock" >/dev/null || fail "podman with sysctl refused"
grep -q '^ENGINE_PROXY_SELINUX_LABEL=disable$' "$WORK/pm4.env" || fail "SELinux host: the proxy cannot reach the socket"
! grep -q '^EDGE_HTTP_PORT' "$WORK/pm4.env" || fail "ports moved although 80/443 are reachable"

# Apps (EXC-575): off and at apps.<domain> unless asked; the sandbox is gVisor unless opted out.
[ "$(value APP_DOMAIN)" = apps.example.com ] || fail "apps are not at apps.<domain> by default"
! grep -q '^APP_HOSTING_ENABLED' "$WORK/.env" || fail "apps turned on without --apps"
# EXC-844: on Docker, --apps needs the noexec root app-disk-root.sh makes, and says so when it is missing.
if sh "$DIR/../init.sh" --env-file "$WORK/nodisks.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --apps \
  --app-disk-root "$WORK/no-such-root" >/dev/null 2>"$WORK/nodisks.err"; then
  fail "--apps on Docker was accepted without a noexec app disk root"
fi
grep -q 'app-disk-root.sh' "$WORK/nodisks.err" || fail "the refusal does not name app-disk-root.sh"
[ ! -e "$WORK/nodisks.env" ] || fail "an .env was written for a refused install"
# findmnt is the installer's only word on a mount; the tests answer it from a stand-in first on PATH.
mkdir "$WORK/bin"
printf '#!/bin/sh\necho "$FAKE_FINDMNT_OPTIONS"\n' >"$WORK/bin/findmnt"
chmod +x "$WORK/bin/findmnt"
PATH="$WORK/bin:$PATH"
if FAKE_FINDMNT_OPTIONS=rw,nosuid,nodev sh "$DIR/../init.sh" --env-file "$WORK/exec.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --apps >/dev/null 2>&1; then
  fail "a root mounted without noexec was accepted"
fi
if sh "$DIR/../init.sh" --env-file "$WORK/badroot.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --apps --app-disk-root '/srv/a b' >/dev/null 2>&1; then
  fail "an app disk root with a space was accepted"
fi
export FAKE_FINDMNT_OPTIONS=rw,nosuid,nodev,noexec,relatime
for bad_uid in 0 abc -5 1000x 65536000000 "$(id -u)"; do
  if sh "$DIR/../init.sh" --env-file "$WORK/baduid.env" --domain example.com --admin-email me@mydomain.dev \
    --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --apps --app-disk-uid "$bad_uid" >/dev/null 2>&1; then
    fail "--app-disk-uid $bad_uid was accepted"
  fi
done
[ ! -e "$WORK/baduid.env" ] || fail "an .env was written for a refused uid"
sh "$DIR/../init.sh" --env-file "$WORK/apps.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 \
  --apps --app-domain run.example.org --app-sandbox none >/dev/null || fail "--apps refused"
grep -qx 'APP_DISK_ROOT=/var/lib/excalibase-app-disks' "$WORK/apps.env" || fail "the app disk root is not written"
grep -qx 'APP_DISK_UID=61000' "$WORK/apps.env" || fail "the dedicated user of the app disk root is not written"
grep -qx 'COMPOSE_FILE=compose.yaml:compose.app-disks.yaml' "$WORK/apps.env" || fail "the app disks file is not turned on"
! grep -q '^APP_DISK_ROOT' "$WORK/.env" || fail "app disks named without --apps"
apps() { sed -n "s/^$1=//p" "$WORK/apps.env"; }
[ "$(apps APP_HOSTING_ENABLED):$(apps APP_DOMAIN):$(apps APP_SANDBOX_RUNTIME)" = true:run.example.org:none ] \
  || fail "--apps, --app-domain and --app-sandbox not written"
if sh "$DIR/../init.sh" --env-file "$WORK/apps2.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --apps --app-sandbox kata >/dev/null 2>&1; then
  fail "an unknown sandbox was accepted"
fi
if sh "$DIR/../init.sh" --env-file "$WORK/apps3.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --app-domain 'bad domain' >/dev/null 2>&1; then
  fail "an app domain that is not a DNS name was accepted"
fi

# EXC-677: the registry of built images is off unless asked; on Docker it needs the capped disk
# app-registry-disk.sh mounts; rootless Podman needs the same disk, owned by the uid its containers run uid 65533 as.
! grep -q 'APP_REGISTRY\|compose.app-registry.yaml' "$WORK/.env" || fail "an app registry named without --app-registry"
! grep -q 'compose.app-registry.yaml' "$WORK/apps.env" || fail "--apps turned the app registry on"
registry_init() {
  env_name=$1; shift
  sh "$DIR/../init.sh" --env-file "$WORK/$env_name" --domain example.com --admin-email me@mydomain.dev \
    --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 "$@"
}
if FAKE_FINDMNT_OPTIONS= registry_init noregdisk.env --app-registry >/dev/null 2>"$WORK/noregdisk.err"; then
  fail "--app-registry was accepted without its disk mounted"
fi
grep -q 'app-registry-disk.sh' "$WORK/noregdisk.err" || fail "the refusal does not name app-registry-disk.sh"
[ ! -e "$WORK/noregdisk.env" ] || fail "an .env was written for a refused registry"
if FAKE_FINDMNT_OPTIONS=rw,nosuid,nodev,relatime registry_init execreg.env --app-registry >/dev/null 2>&1; then
  fail "a registry disk mounted without noexec was accepted"
fi
if registry_init badreg.env --app-registry --app-registry-root '/srv/a b' >/dev/null 2>&1; then
  fail "a registry root with a space was accepted"
fi
HOST_ARCH=x86_64 registry_init registry.env --app-registry >/dev/null || fail "--app-registry refused with its disk mounted"
grep -qx 'APP_REGISTRY_ROOT=/var/lib/excalibase-app-registry' "$WORK/registry.env" || fail "the registry disk is not written"
grep -qx 'COMPOSE_FILE=compose.yaml:compose.app-registry.yaml' "$WORK/registry.env" || fail "the app registry file is not turned on"
! grep -q '^SITES_GIT_BUILDS_ENABLED=true' "$WORK/registry.env" || fail "--app-registry turned app git builds on"
HOST_ARCH=x86_64 registry_init both.env --apps --app-sandbox none --app-registry --app-registry-root /srv/registry >/dev/null || fail "--apps with --app-registry refused"
grep -qx 'COMPOSE_FILE=compose.yaml:compose.app-disks.yaml:compose.app-registry.yaml' "$WORK/both.env" || fail "apps and the registry are not both turned on"
[ "$(grep -c '^COMPOSE_FILE=' "$WORK/both.env")" = 1 ] || fail "COMPOSE_FILE is written twice"
grep -qx 'APP_REGISTRY_ROOT=/srv/registry' "$WORK/both.env" || fail "--app-registry-root is not written"
# Rootless Podman: the disk must belong to the host uid its containers run uid 65533 as, or zot could not write it.
podman_registry_init() {
  env_name=$1; shift
  HOST_ARCH=x86_64 UNPRIVILEGED_PORT_START=80 CGROUP_CONTROLLERS="cpu memory pids" sh "$DIR/../init.sh" --env-file "$WORK/$env_name" --domain example.com \
    --admin-email me@mydomain.dev --engine podman --engine-socket "$WORK/podman.sock" --app-registry --app-registry-root "$WORK/regdisk" "$@"
}
mkdir "$WORK/regdisk"
printf '0 %s 1\n1 100000 65536\n' "$(id -u)" >"$WORK/uidmap"
if PODMAN_UID_MAP="cat $WORK/uidmap" podman_registry_init pmreg.env >/dev/null 2>"$WORK/pmreg.err"; then
  fail "--app-registry was accepted on rootless Podman with a disk the registry's user does not own"
fi
grep -q -- "--podman-user" "$WORK/pmreg.err" || fail "the Podman refusal does not name --podman-user: $(cat "$WORK/pmreg.err")"
grep -q 'uid 165532' "$WORK/pmreg.err" || fail "the Podman refusal does not name the uid the disk needs: $(cat "$WORK/pmreg.err")"
[ ! -e "$WORK/pmreg.env" ] || fail "an .env was written for a refused Podman registry"
if PODMAN_UID_MAP=false podman_registry_init pmnomap.env >/dev/null 2>"$WORK/pmnomap.err"; then
  fail "--app-registry was accepted on rootless Podman without knowing its user ids"
fi
[ ! -e "$WORK/pmnomap.env" ] || fail "an .env was written for a Podman registry with no known user ids"
printf '0 5000 1\n1 7000 500\n65533 %s 1\n' "$(id -u)" >"$WORK/uidmap"
PODMAN_UID_MAP="cat $WORK/uidmap" podman_registry_init pmregok.env >/dev/null || fail "--app-registry refused on rootless Podman with its disk"
grep -qx "APP_REGISTRY_ROOT=$WORK/regdisk" "$WORK/pmregok.env" || fail "the Podman registry disk is not written"
grep -q '^COMPOSE_FILE=.*compose.app-registry.yaml' "$WORK/pmregok.env" || fail "the app registry file is not turned on for Podman"
# On Docker the disk must belong to zot's own uid too, or it cannot write it.
mkdir "$WORK/dockerdisk"
if registry_init dockerdisk.env --app-registry --app-registry-root "$WORK/dockerdisk" >/dev/null 2>"$WORK/dockerdisk.err"; then
  fail "--app-registry was accepted on Docker with a disk the registry's uid does not own"
fi
grep -q 'uid 65533' "$WORK/dockerdisk.err" || fail "the Docker refusal does not name the uid the disk needs: $(cat "$WORK/dockerdisk.err")"
grep -q 'app-registry-disk.sh' "$WORK/dockerdisk.err" || fail "the Docker refusal does not name app-registry-disk.sh"
[ ! -e "$WORK/dockerdisk.env" ] || fail "an .env was written for a Docker registry disk of the wrong owner"
# zot's pinned image is amd64 alone: another architecture is told at install, not by a container that cannot start.
if HOST_ARCH=aarch64 registry_init armreg.env --app-registry >/dev/null 2>"$WORK/armreg.err"; then
  fail "--app-registry was accepted on aarch64, which the registry's image does not run on"
fi
grep -q 'x86_64' "$WORK/armreg.err" || fail "the refusal does not name the architecture: $(cat "$WORK/armreg.err")"
[ ! -e "$WORK/armreg.env" ] || fail "an .env was written for a refused architecture"
HOST_ARCH=aarch64 registry_init arm.env >/dev/null || fail "an install without the registry was refused on aarch64"

# EXC-682: per-app user ranges are auto unless chosen, and only three values are accepted.
[ "$(value APP_USERNS)" = auto ] || fail "APP_USERNS is not auto by default"
sh "$DIR/../init.sh" --env-file "$WORK/userns.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --apps --app-sandbox none --app-userns per-app >/dev/null \
  || fail "--app-userns refused"
grep -qx 'APP_USERNS=per-app' "$WORK/userns.env" || fail "--app-userns not written"
if sh "$DIR/../init.sh" --env-file "$WORK/userns2.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --app-userns host >/dev/null 2>&1; then
  fail "an unknown --app-userns was accepted"
fi

# DocumentDB (EXC-576): off unless asked.
! grep -q '^DOCUMENTDB_ENABLED' "$WORK/.env" || fail "DocumentDB turned on without --documentdb"
sh "$DIR/../init.sh" --env-file "$WORK/docdb.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --documentdb >/dev/null || fail "--documentdb refused"
grep -qx 'DOCUMENTDB_ENABLED=true' "$WORK/docdb.env" || fail "--documentdb not written"

# Auth hooks (EXC-662): off unless asked; on, the addresses the install's names resolve to are refused to them.
! grep -q '^AUTH_HOOKS_DENY_CIDRS' "$WORK/.env" || fail "auth hooks turned on without --auth-hooks"
printf '#!/bin/sh\ncase $1 in api.*) echo "203.0.113.7 STREAM $1"; echo "2001:db8::7 STREAM $1" ;; esac\n' > "$WORK/resolve"; chmod +x "$WORK/resolve"
# The host's own interfaces count too: behind a CDN the names resolve to the CDN.
cat > "$WORK/addrs" <<'ADDRS'
#!/bin/sh
echo "2: eth0    inet 198.51.100.9/24 brd 198.51.100.255 scope global eth0\       valid_lft forever preferred_lft forever"
echo "2: eth0    inet 203.0.113.7/24 brd 203.0.113.255 scope global secondary eth0\       valid_lft forever preferred_lft forever"
echo "2: eth0    inet6 2001:db8::9/64 scope global dynamic \       valid_lft 86000sec preferred_lft 14000sec"
ADDRS
chmod +x "$WORK/addrs"
RESOLVE_HOSTS="$WORK/resolve" LIST_ADDRESSES="$WORK/addrs" sh "$DIR/../init.sh" --env-file "$WORK/hooks.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --auth-hooks >/dev/null 2>"$WORK/out" || fail "--auth-hooks refused"
grep -q '^AUTH_HOOKS_DENY_CIDRS=.' "$WORK/hooks.env" || fail "--auth-hooks not written"
grep -qx 'AUTH_HOOKS_DENY_CIDRS=198.51.100.9/32,2001:db8::7/128,2001:db8::9/128,203.0.113.7/32' "$WORK/hooks.env" \
  || fail "--auth-hooks did not refuse the resolved and the host's own addresses, once each"
grep 'WARNING' "$WORK/out" | grep -q '2001:db8::7' || fail "no warning that a resolved address is not on this host"
! grep 'WARNING' "$WORK/out" | grep -q '203.0.113.7' || fail "warned about a resolved address the host holds"
# Without the ip tool (macOS) the resolved addresses still apply, with a warning.
RESOLVE_HOSTS="$WORK/resolve" LIST_ADDRESSES="$WORK/no-such-ip" sh "$DIR/../init.sh" --env-file "$WORK/hooks3.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --auth-hooks >/dev/null 2>"$WORK/out" || fail "--auth-hooks refused without ip"
grep -qx 'AUTH_HOOKS_DENY_CIDRS=2001:db8::7/128,203.0.113.7/32' "$WORK/hooks3.env" || fail "resolved addresses lost without ip"
grep 'WARNING' "$WORK/out" | grep -q 'interface' || fail "no warning that the host's own addresses were not read"
printf '#!/bin/sh\nexit 2\n' > "$WORK/unresolved"; chmod +x "$WORK/unresolved"
if RESOLVE_HOSTS="$WORK/unresolved" sh "$DIR/../init.sh" --env-file "$WORK/hooks2.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --auth-hooks >"$WORK/out" 2>&1; then
  fail "--auth-hooks accepted with no address to refuse"
fi
grep -q AUTH_HOOKS_DENY_CIDRS "$WORK/out" || fail "refusal does not name AUTH_HOOKS_DENY_CIDRS"

# macOS (EXC-629): the socket's group is read without GNU-only stat flags. A BSD
# stat on PATH refuses -c, as macOS's does.
mkdir "$WORK/bsd"
cat > "$WORK/bsd/stat" <<'STAT'
#!/bin/sh
case $1 in -c|--format*|--printf*) echo "stat: illegal option -- c" >&2; exit 1 ;; esac
echo "stat: unsupported in this test" >&2; exit 1
STAT
chmod +x "$WORK/bsd/stat"
: > "$WORK/owned.sock"
for path in "$WORK/bsd:$PATH" "$PATH"; do
  rm -f "$WORK/gid.env"
  PATH=$path sh "$DIR/../init.sh" --env-file "$WORK/gid.env" --domain example.com --admin-email me@mydomain.dev \
    --engine docker --engine-socket "$WORK/owned.sock" >/dev/null || fail "init.sh failed to read the socket's group (PATH=$path)"
  [ "$(sed -n 's/^ENGINE_SOCKET_GID=//p' "$WORK/gid.env")" = "$(id -g)" ] || fail "wrong engine socket group (PATH=$path)"
done
if sh "$DIR/../init.sh" --env-file "$WORK/nosock.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/missing.sock" >/dev/null 2>&1; then
  fail "init.sh accepted an engine socket that does not exist"
fi

# EXC-630: the S3 endpoint is off unless asked for, and --s3 turns on the flag, the compose profile
# and the edge's s3.<domain> site together.
! grep -q '^S3_PUBLIC_URL' "$WORK/.env" || fail "the S3 endpoint is on without --s3"
[ ! -e "$WORK/edge/s3.d/s3.caddy" ] || fail "the edge serves s3.<domain> without --s3"
mkdir "$WORK/s3"
sh "$DIR/../init.sh" --env-file "$WORK/s3/.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 --s3 >/dev/null 2>&1
grep -q '^S3_PUBLIC_URL=.' "$WORK/s3/.env" || fail "--s3 did not set the S3 endpoint"
grep -Eq '^COMPOSE_PROFILES=(.*,)?s3(,.*)?$' "$WORK/s3/.env" || fail "--s3 did not select the s3 profile"
grep -q 'reverse_proxy s3gateway:8333' "$WORK/s3/edge/s3.d/s3.caddy" || fail "--s3 wrote no edge site for the gateway"
# The edge runs with every capability dropped, as another user than the one running init.sh: umask 077 left the file
# 0600 and the directory 0700, and the edge crash-looped unable to read its config.
[ "$(stat -c %a "$WORK/s3/edge/s3.d/s3.caddy")" = 644 ] || fail "s3.caddy is not readable by the edge: $(stat -c %a "$WORK/s3/edge/s3.d/s3.caddy")"
[ "$(stat -c %a "$WORK/s3/edge/s3.d")" = 755 ] || fail "edge/s3.d is not traversable by the edge: $(stat -c %a "$WORK/s3/edge/s3.d")"
# Studio shows S3 clients this address; blank, the key page showed an empty --endpoint-url.
grep -qx 'S3_PUBLIC_URL=https://s3.example.com' "$WORK/s3/.env" || fail "--s3 did not tell the control plane where the gateway is: $(grep S3_ "$WORK/s3/.env")"
! grep -q '^S3_PUBLIC_URL' "$WORK/.env" || fail "S3_PUBLIC_URL is set without --s3"
rm -f "$WORK/s3/.env"
sh "$DIR/../init.sh" --env-file "$WORK/s3/.env" --domain example.com --admin-email me@mydomain.dev \
  --engine docker --engine-socket "$WORK/docker.sock" --engine-socket-gid 998 >/dev/null 2>&1
[ ! -e "$WORK/s3/edge/s3.d/s3.caddy" ] || fail "a run without --s3 left the edge serving s3.<domain>"

# Required arguments.
if sh "$DIR/../init.sh" --env-file "$WORK/none.env" --admin-email me@mydomain.dev >/dev/null 2>&1; then
  fail "init.sh ran without a domain"
fi
echo "init.sh ok"
