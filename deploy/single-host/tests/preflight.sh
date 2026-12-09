#!/usr/bin/env sh
# EXC-489: the stack refuses to start on a known or weak secret.
#
#   sh deploy/single-host/tests/preflight.sh
set -eu

DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
fail() { echo "FAIL: $*" >&2; exit 1; }
hex=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
good() {
  env -i POSTGRES_PASSWORD=$hex SETUP_TOKEN=${hex%?}d OBJECTSTORE_ROOT_SECRET=${hex%?}1 \
    OBJECTSTORE_BACKUPS_SECRET=${hex%?}2 OBJECTSTORE_FILES_SECRET=${hex%?}3 \
    ENGINE_SOCKET_UID=1000 PLATFORM_TAG=1.7.0 HOST_RESOLV_CONF=/etc/resolv.conf HOST_LOGS_LOKI_URL=http://loki:3100 \
    "$@" sh "$DIR/../preflight.sh"
}

good >/dev/null || fail "generated secrets refused"
for bad in POSTGRES_PASSWORD=password123 POSTGRES_PASSWORD= SETUP_TOKEN=abc123 \
  "SETUP_TOKEN=$(printf 'a%.0s' $(seq 64))" SETUP_TOKEN=$hex ADMIN_PASSWORD=password123 ADMIN_PASSWORD=short \
  OBJECTSTORE_ROOT_SECRET= OBJECTSTORE_ROOT_SECRET=changeme OBJECTSTORE_FILES_SECRET=${hex%?}2 OBJECTSTORE_BACKUPS_SECRET=$hex; do
  if good "$bad" >/dev/null 2>&1; then
    fail "preflight accepted $bad"
  fi
done
good ADMIN_PASSWORD='a-long-passphrase-of-mine' >/dev/null || fail "a strong admin password refused"

# EXC-687: the deny list and rootless Podman's egress are refused before anything starts.
for bad in APP_EGRESS_EXTRA_DENY_CIDRS=300.1.1.1/8 APP_EGRESS_EXTRA_DENY_CIDRS=203.0.113.7 'APP_EGRESS_EXTRA_DENY_CIDRS=203.0.113.0/24 -j ACCEPT'; do
  if good "$bad" >/dev/null 2>&1; then fail "preflight accepted $bad"; fi
done
good APP_EGRESS_EXTRA_DENY_CIDRS='203.0.113.0/24, 198.51.100.7/32' >/dev/null || fail "a good deny list refused"
# IPv4 alone, by notation, as provisioning's parser reads it: it stops the boot otherwise.
for bad in APP_EGRESS_EXTRA_DENY_CIDRS=2001:db8::/32 APP_EGRESS_EXTRA_DENY_CIDRS=::ffff:203.0.113.0/120; do
  if good "$bad" >/dev/null 2>&1; then fail "preflight accepted $bad"; fi
done
if good ENGINE_SOCKET_UID=0 APP_HOSTING_ENABLED=true APP_EGRESS=internet >/dev/null 2>&1; then fail "rootless Podman's unguarded egress passed"; fi
good ENGINE_SOCKET_UID=0 APP_HOSTING_ENABLED=true APP_EGRESS=internet APP_EGRESS_UNGUARDED=accept >/dev/null || fail "accepted egress refused"
good ENGINE_SOCKET_UID=0 APP_EGRESS=internet >/dev/null || fail "refused egress with app hosting off, where nothing uses it"
good ENGINE_SOCKET_UID=0 >/dev/null || fail "rootless Podman without egress refused"

# EXC-662: auth hooks may not start without the host's own addresses refused to them.
if good FEATURE_AUTHHOOKS=true >/dev/null 2>&1; then
  fail "auth hooks started with no AUTH_HOOKS_DENY_CIDRS"
fi
for blank in , ' ' ' , ' 203.0.113.7 'not-a-cidr/32' 203.0.113.7/32,bogus 203.0.113.7/33 2001:db8::7/129 '203.0.113.7/32 198.51.100.9/32'; do
  if good FEATURE_AUTHHOOKS=true "AUTH_HOOKS_DENY_CIDRS=$blank" >/dev/null 2>&1; then
    fail "auth hooks started with AUTH_HOOKS_DENY_CIDRS='$blank'"
  fi
done
good FEATURE_AUTHHOOKS=true AUTH_HOOKS_DENY_CIDRS=203.0.113.7/32 >/dev/null || fail "auth hooks with a deny list refused"
good FEATURE_AUTHHOOKS=true 'AUTH_HOOKS_DENY_CIDRS=203.0.113.0/24, 2001:db8::7/128,' >/dev/null \
  || fail "a deny list with spaces and a trailing comma refused, which the chart accepts"
good FEATURE_AUTHHOOKS=false >/dev/null || fail "auth hooks off needs no deny list"

# EXC-547: git builds run untrusted code; they may not start without the host's own addresses refused to them.
if good SITES_GIT_BUILDS_ENABLED=true >/dev/null 2>&1; then
  fail "git builds started with no BUILD_EGRESS_EXTRA_DENY_CIDRS"
fi
for bad_list in , ' , ' 203.0.113.7 not-a-cidr/32 203.0.113.7/33 2001:db8::/32 ::ffff:203.0.113.0/64 203.0.113.7/32,2001:db8::/32 0.0.0.0/0; do
  if good SITES_GIT_BUILDS_ENABLED=true "BUILD_EGRESS_EXTRA_DENY_CIDRS=$bad_list" >/dev/null 2>&1; then
    fail "git builds started with BUILD_EGRESS_EXTRA_DENY_CIDRS='$bad_list'"
  fi
done
if good SITES_GIT_BUILDS_ENABLED=true APP_EGRESS_EXTRA_DENY_CIDRS=203.0.113.7/32 >/dev/null 2>&1; then
  fail "the apps' list stood in for the builds'"
fi
good SITES_GIT_BUILDS_ENABLED=true 'BUILD_EGRESS_EXTRA_DENY_CIDRS=203.0.113.0/24, 198.51.100.7/32,' >/dev/null \
  || fail "a builds' list with spaces and a trailing comma refused, which the chart accepts"
good SITES_GIT_BUILDS_ENABLED=false >/dev/null || fail "git builds off need no list"

# EXC-658: the log forwarder's token unlocks every drain's key; checked when drains are on.
good LOG_FORWARDER_TOKEN=weak >/dev/null || fail "the forwarder token was checked with drains off"
good FEATURE_LOGDRAINS=true LOG_FORWARDER_TOKEN=${hex%?}4 >/dev/null || fail "a generated forwarder token refused"
for bad in LOG_FORWARDER_TOKEN= LOG_FORWARDER_TOKEN=changeme LOG_FORWARDER_TOKEN=$hex; do
  if good FEATURE_LOGDRAINS=true "$bad" >/dev/null 2>&1; then
    fail "preflight accepted $bad with drains on"
  fi
done
# EXC-683: on Docker the host firewall runs unless turned off on purpose; a
# v1.6 .env says nothing, so it is on, and preflight (on every up) stops an
# upgrade missing what it needs rather than let it start unhealthy.
refused() {
  if good "$@" >"$WORK_OUT" 2>&1; then fail "preflight accepted $*"; fi
  grep -q "$want" "$WORK_OUT" || fail "preflight on $* does not say '$want': $(cat "$WORK_OUT")"
}
WORK_OUT=$(mktemp); trap 'rm -f "$WORK_OUT"' EXIT
want=HOST_FIREWALL refused HOST_FIREWALL=no
want=HOST_FIREWALL refused HOST_FIREWALL=on
good HOST_FIREWALL=off HOST_RESOLV_CONF= >/dev/null || fail "an explicit opt-out refused"
good COMPOSE_PROFILES=hostlogs >/dev/null || fail "another profile refused"
# EXC-902: the log profiles need HOST_LOGS_LOKI_URL, which compose no longer defaults: an .env
# written before that has the profile and no URL, and shipping, drains and deletion would stop silently.
for profile in hostlogs hostlogs-s3 logdrains hostlogs,logdrains; do
  want=HOST_LOGS_LOKI_URL refused COMPOSE_PROFILES=$profile HOST_LOGS_LOKI_URL=
done
good HOST_LOGS_LOKI_URL= >/dev/null || fail "no log profile still needs a Loki URL"
# Rootless Podman (init.sh writes uid 0 for it alone): its bridges live in the
# user's own namespace and its engine has no DOCKER-USER chain, so no firewall.
good ENGINE_SOCKET_UID=0 HOST_RESOLV_CONF= PLATFORM_TAG=latest >/dev/null || fail "rootless Podman was asked for the host firewall"
# The firewall runs the release's image: 1.6.2 and before have no iptables in it
# and their proxy writes no bridges, so the firewall would never be healthy.
# Fail closed: floating tags (release.yml publishes 1.6, 1 and latest, today
# 1.6.2) and anything not a plain release or trunk build are refused.
for old in 1.5.0 1.6.2 1.0.9 latest 1.6 1 V1.5.0 v1.6.2 v2.0.0 1.6.2-rc1 1.7.0-rc1 main main- main-xyz '' ' 1.7.0'; do
  want=main- refused "PLATFORM_TAG=$old"
done
for newer in 1.6.3 1.7.0 1.6.10 2.0.0 main-1a2b3c4 main-1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b ci; do
  good PLATFORM_TAG=$newer >/dev/null || fail "release $newer refused"
done
good PLATFORM_TAG=1.5.0 HOST_FIREWALL=off >/dev/null || fail "an old release without the firewall refused"
# The firewall allows DNS only to the resolvers Docker forwards to: init.sh names that file.
want=HOST_RESOLV_CONF refused HOST_RESOLV_CONF=
# EXC-905: stored logs in S3-compatible storage (compose profile hostlogs-s3) need a bucket,
# a from date and a key of their own, never a tenant's.
s3key=$(printf '%s' "$hex" | rev)
s3() {
  good COMPOSE_PROFILES=hostlogs-s3 LOG_S3_ENDPOINT=https://acct.r2.cloudflarestorage.com LOG_S3_BUCKET=excalibase-logs \
    LOG_S3_REGION=auto LOG_S3_FROM=2027-01-15 LOG_S3_ACCESS_KEY_ID=logskeyid LOG_S3_SECRET_ACCESS_KEY=$s3key "$@"
}
s3 >/dev/null || fail "a complete object storage setup refused: $(s3 2>&1)"
good COMPOSE_PROFILES=hostlogs >/dev/null || fail "filesystem logs asked for an S3 setup"
for missing in LOG_S3_ENDPOINT LOG_S3_BUCKET LOG_S3_REGION LOG_S3_FROM LOG_S3_ACCESS_KEY_ID LOG_S3_SECRET_ACCESS_KEY; do
  want=$missing refused COMPOSE_PROFILES=hostlogs-s3 LOG_S3_ENDPOINT=https://acct.r2.cloudflarestorage.com LOG_S3_BUCKET=b \
    LOG_S3_REGION=auto LOG_S3_FROM=2027-01-15 LOG_S3_ACCESS_KEY_ID=k LOG_S3_SECRET_ACCESS_KEY=$s3key "$missing="
done
for from in 2027-13-45 15/01/2027 2027-1-5 tomorrow 2023-12-31; do
  want=LOG_S3_FROM refused COMPOSE_PROFILES=hostlogs-s3 LOG_S3_ENDPOINT=https://a.example LOG_S3_BUCKET=b LOG_S3_REGION=auto \
    LOG_S3_ACCESS_KEY_ID=k LOG_S3_SECRET_ACCESS_KEY=$s3key "LOG_S3_FROM=$from"
done
for endpoint in ftp://a.example a.example https://a.example/path 'https://a.example b'; do
  want=LOG_S3_ENDPOINT refused COMPOSE_PROFILES=hostlogs-s3 LOG_S3_BUCKET=b LOG_S3_REGION=auto LOG_S3_FROM=2027-01-15 \
    LOG_S3_ACCESS_KEY_ID=k LOG_S3_SECRET_ACCESS_KEY=$s3key "LOG_S3_ENDPOINT=$endpoint"
done
# The key is the logs' own: not the bundled store's, nor any tenant backup or file key.
for shared in "LOG_S3_SECRET_ACCESS_KEY=${hex%?}1" "LOG_S3_SECRET_ACCESS_KEY=${hex%?}2" "LOG_S3_SECRET_ACCESS_KEY=${hex%?}3" \
  "LOG_S3_SECRET_ACCESS_KEY=$hex"; do
  want=LOG_S3_SECRET_ACCESS_KEY s3 "$shared" >/dev/null 2>&1 && fail "logs took a shared secret: $shared"
  s3 "$shared" >"$WORK_OUT" 2>&1 && fail "preflight accepted $shared"; grep -q LOG_S3_SECRET_ACCESS_KEY "$WORK_OUT" || fail "no message for $shared: $(cat "$WORK_OUT")"
done
want=LOG_S3_SECRET_ACCESS_KEY refused COMPOSE_PROFILES=hostlogs-s3 LOG_S3_ENDPOINT=https://a.example LOG_S3_BUCKET=b LOG_S3_REGION=auto \
  LOG_S3_FROM=2027-01-15 LOG_S3_ACCESS_KEY_ID=k LOG_S3_SECRET_ACCESS_KEY=$s3key BACKUP_DEFAULT_SECRET_ACCESS_KEY=$s3key
want=LOG_S3_SECRET_ACCESS_KEY refused COMPOSE_PROFILES=hostlogs-s3 LOG_S3_ENDPOINT=https://a.example LOG_S3_BUCKET=b LOG_S3_REGION=auto \
  LOG_S3_FROM=2027-01-15 LOG_S3_ACCESS_KEY_ID=k LOG_S3_SECRET_ACCESS_KEY=$s3key STORAGE_SECRET_ACCESS_KEY=$s3key
want=LOG_S3_ACCESS_KEY_ID refused COMPOSE_PROFILES=hostlogs-s3 LOG_S3_ENDPOINT=https://a.example LOG_S3_BUCKET=b LOG_S3_REGION=auto \
  LOG_S3_FROM=2027-01-15 LOG_S3_ACCESS_KEY_ID=excalibase-backups LOG_S3_SECRET_ACCESS_KEY=$s3key
# The firewall lets the way out reach public addresses only: a LAN, loopback or in-cluster endpoint is refused here.
for endpoint in http://192.168.1.20:9000 http://10.0.0.5 http://172.16.4.4:9000 http://172.31.255.255 http://127.0.0.1:9000 http://169.254.169.254 \
  http://0x7f.0.0.1 http://0x7f.0x0.0x0.0x1 http://0177.0.0.1 http://2130706433 http://127.1 http://0x7f000001 http://010.1.1.1 http://8.8.8 http://NAS.LOCAL:9000 http://X.Lan http://Store.Internal http://LOCALHOST http://100.64.1.1 http://224.0.0.1 http://255.255.255.255 http://0.0.0.0 http://minio:9000 http://nas.local:9000 http://store.internal https://s3.lan http://x.svc http://nas.localdomain http://router.home.arpa; do
  want=LOG_S3_ENDPOINT refused COMPOSE_PROFILES=hostlogs-s3 LOG_S3_BUCKET=b LOG_S3_REGION=auto LOG_S3_FROM=2027-01-15 \
    LOG_S3_ACCESS_KEY_ID=k LOG_S3_SECRET_ACCESS_KEY=$s3key "LOG_S3_ENDPOINT=$endpoint"
done
for endpoint in https://acct.r2.cloudflarestorage.com http://s3.example.com:9000 https://8.8.8.8 https://172.32.0.1 https://s3.eu-west-1.amazonaws.com; do
  s3 "LOG_S3_ENDPOINT=$endpoint" >/dev/null || fail "a public endpoint $endpoint refused: $(s3 "LOG_S3_ENDPOINT=$endpoint" 2>&1)"
done
# A rollback day: a real date after LOG_S3_FROM.
s3 LOG_S3_FALLBACK_FROM=2027-02-01 >/dev/null || fail "a good rollback day refused"
for bad in 2027-01-15 2027-01-01 soon 2027-13-45; do
  want=LOG_S3_FALLBACK_FROM refused COMPOSE_PROFILES=hostlogs-s3 LOG_S3_ENDPOINT=https://a.example LOG_S3_BUCKET=b LOG_S3_REGION=auto \
    LOG_S3_FROM=2027-01-15 LOG_S3_ACCESS_KEY_ID=k LOG_S3_SECRET_ACCESS_KEY=$s3key "LOG_S3_FALLBACK_FROM=$bad"
done
echo "preflight ok"
