#!/usr/bin/env sh
# EXC-489: on a single host only the HTTPS edge is published, only the engine
# proxy holds the Docker/Podman socket, and the stack refuses to render
# without its generated secrets. Pure `docker compose config`, nothing started.
#
#   sh deploy/single-host/tests/single-host.sh
set -eu

DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
COMPOSE="$DIR/../compose.yaml"
python3 -c 'import yaml' 2>/dev/null || pip3 install --quiet pyyaml

hex=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
render() {
  env -i PATH="$PATH" HOME="$HOME" \
    POSTGRES_PASSWORD=$hex SETUP_TOKEN=$hex \
    EXCALIBASE_DOMAIN=example.test EXCALIBASE_TLS=internal STUDIO_ALLOW_CIDRS="0.0.0.0/0 ::/0" \
    ADMIN_EMAIL=a@example.test ENGINE_SOCKET=/var/run/docker.sock ENGINE_SOCKET_GID=999 \
    OBJECTSTORE_ROOT_SECRET=${hex%?}1 OBJECTSTORE_BACKUPS_SECRET=${hex%?}2 OBJECTSTORE_FILES_SECRET=${hex%?}3 \
    FILES_PUBLIC_URL=https://files.example.test \
    "$@" docker compose --project-directory "$DIR/.." -f "$COMPOSE" config
}

render | python3 "$DIR/single_host_check.py"
# The most the installer's token may mint is exactly what bootstrap.sh asks for (EXC-1199): a list added in one
# place only would be refused at install time, or allow more than the install uses.
render | python3 -c '
import json, re, sys, yaml
script = open(sys.argv[1]).read()
def asked(name):
    lines = [l for l in script.splitlines() if l.startswith(name + "=")]
    found = [p for l in lines for a in re.findall(r"\[\"[^\]]*\"\]", l) for p in json.loads(a)]
    return sorted(set(found))
want = {"svc-auth": asked("AUTH_PERMISSIONS"), "svc-graphql": asked("GRAPHQL_PERMISSIONS"),
        "svc-s3gateway": asked("S3GATEWAY_PERMISSIONS")}
raw = yaml.safe_load(sys.stdin)["services"]["provisioning"]["environment"].get("SERVICE_TOKEN_CEILINGS")
got = {name: sorted(set(perms)) for name, perms in json.loads(raw or "{}").items()}
if got != want or not all(want.values()):
    sys.exit(f"SERVICE_TOKEN_CEILINGS {got} differs from what bootstrap.sh asks for {want}")
' "$DIR/../bootstrap.sh"

# EXC-910: every image the install names is pinned by digest; the checker's own cases (every way a
# reference was once slipped past it) run first.
python3 "$DIR/pinned_images_test.py"
python3 "$DIR/pinned-images.py"

# Every generated secret is required: leaving one out fails the render.
for missing in POSTGRES_PASSWORD SETUP_TOKEN EXCALIBASE_DOMAIN EXCALIBASE_TLS STUDIO_ALLOW_CIDRS ENGINE_SOCKET_GID \
  OBJECTSTORE_ROOT_SECRET OBJECTSTORE_BACKUPS_SECRET OBJECTSTORE_FILES_SECRET FILES_PUBLIC_URL; do
  if render "$missing=" >/dev/null 2>&1; then
    echo "rendered without $missing" >&2
    exit 1
  fi
done
# An outside bucket still wins over the bundled store (R2, S3, B2).
render BACKUP_DEFAULT_ENDPOINT=https://acct.r2.cloudflarestorage.com BACKUP_DEFAULT_ACCESS_KEY_ID=r2key \
  BACKUP_DEFAULT_SECRET_ACCESS_KEY=r2secret | grep -q 'BACKUP_DEFAULT_ENDPOINT: https://acct.r2.cloudflarestorage.com' \
  || { echo "an outside backup bucket does not override the bundled store" >&2; exit 1; }
# EXC-1125: staff two-step is on unless the env file turns it off on purpose, and the off switch reaches provisioning.
render STUDIO_STAFF_REQUIRE_TWO_STEP=false | grep -q 'STUDIO_STAFF_REQUIRE_TWO_STEP: "false"' \
  || { echo "STUDIO_STAFF_REQUIRE_TWO_STEP=false does not reach provisioning" >&2; exit 1; }
# Manual unseal (EXC-579) reaches provisioning when chosen.
render VAULT_UNSEAL_PROVIDER=manual | grep -q 'VAULT_UNSEAL_PROVIDER: manual' \
  || { echo "VAULT_UNSEAL_PROVIDER=manual does not reach provisioning" >&2; exit 1; }
# EXC-844: the app-disks file gives the proxy the noexec root and provisioning the same path; it renders
# only with a root named, and without it the stock install has no such setting.
disks=$(env -i PATH="$PATH" HOME="$HOME" POSTGRES_PASSWORD=$hex SETUP_TOKEN=$hex EXCALIBASE_DOMAIN=example.test \
  EXCALIBASE_TLS=internal STUDIO_ALLOW_CIDRS="0.0.0.0/0 ::/0" ADMIN_EMAIL=a@example.test ENGINE_SOCKET=/var/run/docker.sock \
  ENGINE_SOCKET_GID=999 OBJECTSTORE_ROOT_SECRET=${hex%?}1 OBJECTSTORE_BACKUPS_SECRET=${hex%?}2 OBJECTSTORE_FILES_SECRET=${hex%?}3 \
  FILES_PUBLIC_URL=https://files.example.test APP_DISK_ROOT=/var/lib/excalibase-app-disks APP_DISK_UID=61000 \
  docker compose --project-directory "$DIR/.." -f "$DIR/../compose.yaml" -f "$DIR/../compose.app-disks.yaml" config)
echo "$disks" | grep -q 'PROXY_APP_DISK_ROOT: /var/lib/excalibase-app-disks' \
  || { echo "the proxy is not given the app disk root" >&2; exit 1; }
echo "$disks" | grep -q '^ *APP_DISK_ROOT: /var/lib/excalibase-app-disks' \
  || { echo "provisioning is not given the app disk root" >&2; exit 1; }
echo "$disks" | grep -q 'user: 61000:999' \
  || { echo "the proxy does not run as the dedicated app disk user" >&2; exit 1; }
echo "$disks" | grep -q 'target: /var/lib/excalibase-app-disks' \
  || { echo "the proxy does not mount the app disk root" >&2; exit 1; }
echo "$disks" | grep -q 'touch /b/.owner && chown 61000:999 /b' \
  || { echo "the bridges volume is not handed to the proxy's user, which cannot then write the firewall's file" >&2; exit 1; }
echo "$disks" | grep -q 'condition: service_completed_successfully' \
  || { echo "the proxy does not wait for the bridges volume to be handed over" >&2; exit 1; }
! render | grep -q 'bridges-owner' || { echo "the stock install runs the bridges owner" >&2; exit 1; }
! render | grep -q 'APP_DISK_ROOT' || { echo "the stock install names an app disk root" >&2; exit 1; }
# EXC-677: the registry of built images is its own file, off in the stock install; with it, zot is reached by
# provisioning alone, takes only tokens provisioning signs and keeps its images on the capped disk.
! render | grep -q 'app-registry\|APP_REGISTRY' || { echo "the stock install names an app registry" >&2; exit 1; }
render_registry() {
  env -i PATH="$PATH" HOME="$HOME" POSTGRES_PASSWORD=$hex SETUP_TOKEN=$hex EXCALIBASE_DOMAIN=example.test \
    EXCALIBASE_TLS=internal STUDIO_ALLOW_CIDRS="0.0.0.0/0 ::/0" ADMIN_EMAIL=a@example.test ENGINE_SOCKET=/var/run/docker.sock \
    ENGINE_SOCKET_GID=999 OBJECTSTORE_ROOT_SECRET=${hex%?}1 OBJECTSTORE_BACKUPS_SECRET=${hex%?}2 OBJECTSTORE_FILES_SECRET=${hex%?}3 \
    FILES_PUBLIC_URL=https://files.example.test "$@" \
    docker compose --project-directory "$DIR/.." -f "$DIR/../compose.yaml" -f "$DIR/../compose.app-registry.yaml" config
}
python3 -I -m unittest discover -s "$DIR" -p "registry_uid_scan_test.py" >/dev/null 2>&1 || { echo "the registry uid scan fixtures fail" >&2; exit 1; }
render_registry APP_REGISTRY_ROOT=/var/lib/excalibase-app-registry | python3 "$DIR/app_registry_check.py" "$DIR/../../.."
if render_registry >/dev/null 2>&1; then
  echo "the app registry renders without the disk app-registry-disk.sh makes" >&2; exit 1
fi
# The disk check also refuses a disk the registry cannot write: inside the container it shows as uid 65533 on both
# engines, and a disk made for uid 1000 (before zot had a uid of its own) must say how to fix it, not let zot fail.
disk_script=$(render_registry APP_REGISTRY_ROOT=/var/lib/excalibase-app-registry | python3 -c '
import sys, yaml
print(yaml.safe_load(sys.stdin)["services"]["app-registry-disk"]["entrypoint"][2])')
disk_dir=$(mktemp -d)
mkdir "$disk_dir/disk" "$disk_dir/bin"; : >"$disk_dir/disk/.excalibase-registry-disk"
printf '#!/bin/sh\necho "$FAKE_UID"\n' >"$disk_dir/bin/stat"; chmod +x "$disk_dir/bin/stat"
printf '%s\n' "$disk_script" | sed 's|[$][$]|$|g' | sed "s|/registry-disk|$disk_dir/disk|g" >"$disk_dir/check.sh"
FAKE_UID=65533 PATH="$disk_dir/bin:$PATH" sh -ec "$(cat "$disk_dir/check.sh")" >/dev/null 2>&1 \
  || { echo "the registry disk check refuses a disk owned by uid 65533" >&2; rm -rf "$disk_dir"; exit 1; }
if FAKE_UID=1000 PATH="$disk_dir/bin:$PATH" sh -ec "$(cat "$disk_dir/check.sh")" >"$disk_dir/out" 2>&1; then
  echo "the registry disk check accepts a disk owned by uid 1000" >&2; rm -rf "$disk_dir"; exit 1
fi
grep -q 'chown -R 65533:65533 /var/lib/excalibase-app-registry' "$disk_dir/out" \
  || { echo "the registry disk check does not give the chown remedy: $(cat "$disk_dir/out")" >&2; rm -rf "$disk_dir"; exit 1; }
rm -rf "$disk_dir"
# DocumentDB (EXC-576) reaches provisioning, and the proxy admits exactly the
# catalogue's gateway, so the two cannot drift apart.
gateway=$(sed -n 's/^documentDBGatewayImage: //p' "$DIR/../../../server-go/internal/config/postgres_catalog.yaml")
[ -n "$gateway" ] || { echo "no gateway image in the catalogue" >&2; exit 1; }
documentdb=$(render DOCUMENTDB_ENABLED=true)
echo "$documentdb" | grep -q 'DOCUMENTDB_ENABLED: "true"' \
  || { echo "DOCUMENTDB_ENABLED=true does not reach provisioning" >&2; exit 1; }
echo "$documentdb" | grep -q "PROXY_NETNS_JOIN_IMAGES: $gateway\$" \
  || { echo "the proxy does not admit the catalogue's gateway $gateway" >&2; exit 1; }
# Host monitoring (EXC-670): with --host-metrics provisioning reads the copy of the host's counters (EXC-1217).
render HOST_METRICS_NET_DEV_SOURCE=/proc/1/net/dev | grep -q 'HOST_METRICS_NET_DEV: /run/host-net/dev' \
  || { echo "--host-metrics does not give provisioning the host's network counters" >&2; exit 1; }
# Log drains: the forwarder reads the copied tables, mounts nothing of the host's, and waits for them.
render COMPOSE_PROFILES=hostlogs,logdrains | python3 -c '
import sys, yaml
svc = yaml.safe_load(sys.stdin)["services"]["log-forwarder"]
env = svc["environment"]
if (env.get("LOG_FORWARDER_HOST_FIB_TRIE"), env.get("LOG_FORWARDER_HOST_IF_INET6")) != ("/run/host-net/fib_trie", "/run/host-net/if_inet6"):
    sys.exit("the log forwarder does not read the copied host tables: %s" % env)
if [(v["source"], v["target"], v.get("read_only")) for v in svc.get("volumes") or []] != [("host_net", "/run/host-net", True)]:
    sys.exit("log forwarder mounts: %s" % svc.get("volumes"))
if svc["depends_on"].get("host-firewall", {}).get("condition") != "service_healthy":
    sys.exit("the log forwarder does not wait for the host tables")
'
# EXC-683: no network sets driver options (a changed option makes compose
# re-create a network tenants are attached to, which fails on upgrade); the
# firewall guards the networks the engine proxy names the bridges of, runs only
# with its profile, from the release's image (no download at start), alone in
# the host's network namespace with nothing but the capabilities iptables needs,
# and is healthy only while its rules hold.
render | python3 -c '
import sys, yaml
doc = yaml.safe_load(sys.stdin)
for key, net in doc["networks"].items():
    opts = net.get("driver_opts")
    if opts:
        sys.exit(f"network {key} sets driver_opts {opts}: an upgrade would re-create it under its tenants")
if doc["services"].get("host-firewall", {}).get("profiles"):
    sys.exit("the host firewall is behind a profile: off it, gated services fail open")
names = {net["name"] for net in doc["networks"].values()}
listed = set(doc["services"]["engine-proxy"]["environment"]["PROXY_BRIDGE_NETWORKS"].split(","))
if not names <= listed:
    sys.exit(f"the proxy does not name the bridges of {sorted(names - listed)}")
'
render TAG=1.9.9 HOST_RESOLV_CONF=/run/systemd/resolve/resolv.conf | python3 -c '
import sys, yaml
doc = yaml.safe_load(sys.stdin)
fw = doc["services"].get("host-firewall") or sys.exit("no host firewall")
proxy = doc["services"]["engine-proxy"]
if fw["image"] != proxy["image"]:
    sys.exit("host firewall image %s, want the release image %s" % (fw["image"], proxy["image"]))
if "apk" in str(fw.get("command")) + str(fw.get("entrypoint")):
    sys.exit("the host firewall downloads packages when it starts")
if fw.get("network_mode") != "host":
    sys.exit("host firewall must run in the host network namespace, got %r" % fw.get("network_mode"))
if sorted(fw.get("cap_add") or []) != ["NET_ADMIN", "NET_RAW"] or fw.get("cap_drop") != ["ALL"]:
    sys.exit("host firewall capabilities %r / %r" % (fw.get("cap_add"), fw.get("cap_drop")))
if fw.get("privileged") or fw.get("ports") or not fw.get("read_only"):
    sys.exit("host firewall is privileged, published or writable")
mounts = {v.get("target"): v for v in fw.get("volumes") or []}
writable = sorted(target for target, v in mounts.items() if not v.get("read_only"))
if set(mounts) != {"/host-firewall.sh", "/var/lib/excalibase-bridges", "/etc/host-resolv.conf", "/run/host-net"} or writable != ["/run/host-net"]:
    sys.exit(f"host firewall mounts {sorted(mounts)} (writable {writable}), want its script, the bridges and the host resolv.conf read-only, and the host tables it writes")
if mounts["/etc/host-resolv.conf"].get("source") != "/run/systemd/resolve/resolv.conf":
    sys.exit("the firewall does not read the resolv.conf HOST_RESOLV_CONF names")
pre = doc["services"]["preflight"]["environment"]
want = {"HOST_FIREWALL": "", "PLATFORM_TAG": "1.9.9", "ENGINE_SOCKET_UID": "1000", "HOST_RESOLV_CONF": "/run/systemd/resolve/resolv.conf"}
for key, value in want.items():
    if pre.get(key) != value:
        sys.exit(f"preflight sees {key}={pre.get(key)!r}, want {value!r}: it cannot refuse an unguarded start")
if "/var/run/engine.sock" in str(fw):
    sys.exit("the host firewall holds the engine socket")
if fw["environment"]["HOST_FIREWALL_NETWORKS"] != proxy["environment"]["PROXY_BRIDGE_NETWORKS"]:
    sys.exit("the firewall guards other networks than the proxy names")
for key in ("HOST_FIREWALL", "ENGINE_SOCKET_UID"):
    if key not in fw["environment"]:
        sys.exit(f"the firewall cannot tell it is off: no {key}")
proxy_env = proxy["environment"]
if proxy_env.get("PROXY_FIREWALL_CONTAINER") != fw.get("container_name"):
    sys.exit("the proxy holds tenants to another container than the host firewall")
if doc["services"]["provisioning"]["environment"].get("HOST_FIREWALL_CONTAINER") != fw.get("container_name"):
    sys.exit("provisioning checks another container than the host firewall before changing a database")
if "ENGINE_SOCKET_UID" not in doc["services"]["provisioning"]["environment"]:
    sys.exit("provisioning cannot tell rootless Podman, which holds no tenant back")
if fw.get("container_name") not in proxy_env.get("PROXY_STATS_CONTAINERS", "").split(","):
    sys.exit("the proxy does not let provisioning read the state of the host firewall")
if not proxy_env.get("PROXY_STOPPED_FILE", "").startswith("/var/lib/excalibase-bridges/") or "ENGINE_SOCKET_UID" not in proxy_env:
    sys.exit("the proxy cannot record stops on its volume, or cannot tell rootless Podman")
if fw["environment"].get("HOST_FIREWALL_PROJECT_BRIDGES") != "exnet+" or fw["environment"].get("HOST_FIREWALL_EDGE_NETWORK") != "excalibase-edge":
    sys.exit("the firewall does not guard project bridges by the wildcard engineproxy names them under")
if fw["environment"].get("HOST_FIREWALL_FUNCTION_BRIDGES") != "exnetz+":
    sys.exit("the firewall does not hold function runtime bridges to their ports by the wildcard engineproxy names them under")
if "APP_EGRESS_EXTRA_DENY_CIDRS" not in fw["environment"]:
    sys.exit("the firewall does not read the deny list of the operator")
if "HOST_FIREWALL" not in doc["services"]["provisioning"]["environment"]:
    sys.exit("provisioning cannot tell the firewall is off, and would count apps as guarded")
if fw["environment"]["HOST_FIREWALL_TENANT_NETWORKS"] != "excalibase-tenants":
    sys.exit("the tenant network is not the one guarded from metadata and the LAN")
if fw.get("healthcheck", {}).get("test") != ["CMD", "sh", "/host-firewall.sh", "check"]:
    sys.exit("the host firewall is healthy without checking its rules")
if "no-new-privileges:true" not in (fw.get("security_opt") or []):
    sys.exit("host firewall may gain privileges")
# What must not run unguarded waits for the firewall healthy; without the profile it starts anyway.
for name in ("provisioning", "edge"):
    gate = (doc["services"][name].get("depends_on") or {}).get("host-firewall")
    # required stays true: an optional dependency that fails is skipped, and the service starts unguarded.
    if (gate or {}).get("condition") != "service_healthy" or (gate or {}).get("required", True) is not True:
        sys.exit(f"{name} does not wait for a healthy host firewall: {gate}")
'
# Public bucket links go through the platform's public origin (api.<domain>), never the bundled store's own host.
render | python3 -c '
import sys, yaml
env = yaml.safe_load(sys.stdin)["services"]["provisioning"]["environment"]
want = "https://api.example.test/storage/v1/public-origin"
if env.get("STORAGE_PUBLIC_URL") != want:
    sys.exit("provisioning serves public links from %r, want %r" % (env.get("STORAGE_PUBLIC_URL"), want))
'
# EXC-630: the S3 gateway runs as a uid of its own and mounts only its own token's volume, so a gateway
# compromise cannot read svc-auth's token (which reads the platform signing key) or svc-graphql's.
render COMPOSE_PROFILES=s3 S3_PUBLIC_URL=https://s3.example.test | python3 -c '
import re, sys, yaml
doc = yaml.safe_load(sys.stdin)
services = doc["services"]
if "S3_PUBLIC_URL" not in (services["provisioning"].get("environment") or {}):
    sys.exit("provisioning is not given S3_PUBLIC_URL, so the key page cannot name the endpoint")
gw = services.get("s3gateway") or sys.exit("no s3gateway with the s3 profile")
uid = str(gw.get("user", "")).split(":")[0]
boot = open(sys.argv[1]).read()
want = re.search(r"^S3GATEWAY_TOKEN_UID=\"\$\{S3GATEWAY_TOKEN_UID:-(\d+)\}\"$", boot, re.M)
if not want or want.group(1) != uid:
    sys.exit(f"the gateway runs as {uid!r} but bootstrap.sh gives its token to {want and want.group(1)!r}")
if uid in ("", "0", "65532", "1000"):
    sys.exit(f"the gateway uid {uid!r} is shared with another service")
others = {n: str(s["user"]).split(":")[0] for n, s in services.items() if n != "s3gateway" and s.get("user")}
if uid in others.values():
    sys.exit(f"the gateway uid {uid} is also {others}")
sources = [v.get("source") if isinstance(v, dict) else str(v).split(":")[0] for v in gw.get("volumes", [])]
if "excalibase_secrets" in sources:
    sys.exit(f"the gateway mounts the shared secrets volume: {sources}")
if "s3gateway_secrets" not in sources:
    sys.exit(f"the gateway does not mount its own token volume: {sources}")
bsrc = [v.get("source") for v in services["bootstrap"].get("volumes", []) if isinstance(v, dict)]
if "s3gateway_secrets" not in bsrc or not services["bootstrap"]["environment"].get("S3GATEWAY_SECRETS_DIR"):
    sys.exit("bootstrap does not write the gateway token to its own volume")
' "$DIR/../bootstrap.sh"
# Stored log search (EXC-672): Loki only with the profile, on a network only provisioning shares.
render | python3 -c 'import sys,yaml; sys.exit("loki runs without the hostlogs profile" if "loki" in yaml.safe_load(sys.stdin)["services"] else 0)'
render COMPOSE_PROFILES=hostlogs HOST_LOGS_LOKI_URL=http://loki:3100 | python3 -c '
import sys, yaml
doc = yaml.safe_load(sys.stdin)
services, networks = doc["services"], doc["networks"]
loki = services.get("loki") or sys.exit("no loki with the hostlogs profile")
prov = services["provisioning"]
if prov["environment"].get("HOST_LOGS_LOKI_URL") != "http://loki:3100":
    sys.exit("provisioning is not pointed at the bundled loki")
if set(loki.get("networks") or {}) != {"logs"} or not networks["logs"].get("internal"):
    sys.exit("loki must sit alone on the internal logs network")
joined = sorted(n for n, s in services.items() if "logs" in (s.get("networks") or {}))
if joined != ["loki", "provisioning"]:
    sys.exit(f"the logs network is joined by {joined}")
if loki.get("ports") or not loki.get("read_only") or "ALL" not in (loki.get("cap_drop") or []):
    sys.exit("loki is published or not hardened")
if not loki.get("mem_limit"):
    sys.exit("loki has no memory limit")
env = prov["environment"]
if env.get("HOST_LOGS_DAILY_MB_BY_PLAN") != "free=64,standard=256,enterprise=1024" or env.get("HOST_LOGS_MIN_FREE_PERCENT") != "10":
    sys.exit("the per-plan budget or the disk floor does not reach provisioning")
'
python3 - "$DIR/../loki/loki.yaml" <<'PY' || exit 1
import sys, yaml
config = yaml.safe_load(open(sys.argv[1]))
if config["limits_config"].get("deletion_mode") != "filter-and-delete":
    sys.exit("loki.yaml does not state deletion_mode: filter-and-delete")
compactor = config["compactor"]
if not compactor.get("retention_enabled") or compactor.get("delete_request_store") != "filesystem" \
        or compactor.get("delete_request_cancel_period") != "24h":
    sys.exit(f"loki.yaml compactor {compactor} does not take delete requests as the chart does")
PY
# Stored logs in S3-compatible storage (EXC-905): its own profile in place of hostlogs, the
# bucket reached through a network of its own, the filesystem service untouched.
S3ENV="COMPOSE_PROFILES=hostlogs-s3 HOST_LOGS_LOKI_URL=http://loki:3100 LOG_S3_ENDPOINT=https://acct.r2.cloudflarestorage.com LOG_S3_BUCKET=excalibase-logs LOG_S3_REGION=auto LOG_S3_FROM=2027-01-15 LOG_S3_ACCESS_KEY_ID=logskeyid LOG_S3_SECRET_ACCESS_KEY=$hex"
render COMPOSE_PROFILES=hostlogs HOST_LOGS_LOKI_URL=http://loki:3100 | python3 -c '
import sys, yaml
loki = yaml.safe_load(sys.stdin)["services"]
if "loki-s3" in loki:
    sys.exit("the S3 Loki runs on the filesystem profile")
if any(k.startswith("LOG_S3") for k in loki["loki"].get("environment") or {}):
    sys.exit("the filesystem Loki carries S3 settings")
if loki["loki"]["container_name"] != "excalibase-loki":
    sys.exit("the filesystem Loki changed its name")
if not any(v.get("target") == "/etc/loki/loki.yaml" and v["source"].endswith("/loki/loki.yaml") for v in loki["loki"]["volumes"]):
    sys.exit("the filesystem Loki changed its config")
'
# shellcheck disable=SC2086
render $S3ENV | python3 -c '
import sys, yaml
doc = yaml.safe_load(sys.stdin)
services, networks = doc["services"], doc["networks"]
if "loki" in services:
    sys.exit("both Lokis run with hostlogs-s3")
loki = services.get("loki-s3") or sys.exit("no loki-s3 with the hostlogs-s3 profile")
if loki["container_name"] != "excalibase-loki" or "loki" in services:
    sys.exit("both Lokis share one container name: starting one beside the other fails loudly, never two on one volume")
if (loki.get("depends_on") or {}).get("preflight", {}).get("condition") != "service_completed_successfully":
    sys.exit("loki-s3 starts without waiting for preflight")
if set(loki["networks"]) != {"logs", "logs-out"} or not networks["logs"].get("internal") or networks["logs-out"].get("internal"):
    sys.exit("loki-s3 must join the internal logs network and logs-out, which reaches the bucket")
if "loki" not in (loki["networks"]["logs"] or {}).get("aliases", []):
    sys.exit("provisioning reaches Loki as loki")
joined = sorted(n for n, s in services.items() if "logs" in (s.get("networks") or {}))
if joined != ["loki-s3", "provisioning"]:
    sys.exit(f"the logs network is joined by {joined}")
joined = sorted(n for n, s in services.items() if "logs-out" in (s.get("networks") or {}))
if joined != ["loki-s3"]:
    sys.exit(f"the way out is joined by {joined}")
if loki.get("ports") or not loki.get("read_only") or "ALL" not in (loki.get("cap_drop") or []) or not loki.get("mem_limit"):
    sys.exit("loki-s3 is published or not hardened")
if not any(v.get("target") == "/etc/loki/loki.yaml" and v["source"].endswith("/loki/loki-s3.yaml") for v in loki["volumes"]):
    sys.exit("loki-s3 does not read loki-s3.yaml")
env = loki["environment"]
for key, want in (("LOG_S3_ENDPOINT", "https://acct.r2.cloudflarestorage.com"), ("LOG_S3_BUCKET", "excalibase-logs"),
                  ("LOG_S3_REGION", "auto"), ("LOG_S3_FROM", "2027-01-15"), ("LOG_S3_ACCESS_KEY_ID", "logskeyid")):
    if env.get(key) != want:
        sys.exit(f"{key} is {env.get(key)!r}, want {want!r}")
if "LOG_S3_FALLBACK_FROM" not in env:
    sys.exit("the rollback day does not reach loki-s3")
if not env.get("LOG_S3_SECRET_ACCESS_KEY"):
    sys.exit("the secret key does not reach loki-s3")
if "-config.expand-env=true" not in loki["command"]:
    sys.exit("loki-s3 does not expand the environment")
if "excalibase-logs-out" not in services["host-firewall"]["environment"]["HOST_FIREWALL_NETWORKS"].split(","):
    sys.exit("the host firewall does not guard the logs way out")
if services["provisioning"]["environment"].get("HOST_LOGS_LOKI_URL") != "http://loki:3100":
    sys.exit("provisioning is not pointed at loki")
preflight = services["preflight"]["environment"]
if preflight.get("COMPOSE_PROFILES") != "hostlogs-s3" or not preflight.get("LOG_S3_FROM"):
    sys.exit("preflight is not told the profile and the values")
if preflight.get("HOST_LOGS_LOKI_URL") != "http://loki:3100":
    sys.exit("preflight is not told the Loki URL, so it refuses every log profile")
for key in ("BACKUP_DEFAULT_SECRET_ACCESS_KEY", "STORAGE_SECRET_ACCESS_KEY", "BACKUP_DEFAULT_ACCESS_KEY_ID", "STORAGE_ACCESS_KEY_ID"):
    if key not in preflight:
        sys.exit(f"preflight cannot compare the logs key with {key}")
'
# loki-s3.yaml: the chart's Loki, with the s3 period after the filesystem one and retention intact.
python3 - "$DIR/../loki/loki.yaml" "$DIR/../loki/loki-s3.yaml" <<'PY' || exit 1
import sys, yaml
fs, s3 = (yaml.safe_load(open(path).read().replace("${LOG_S3_FROM}", "2027-01-15").replace("${LOG_S3_FALLBACK_FROM:-2099-12-31}", "2099-12-31")) for path in sys.argv[1:3])
periods = s3["schema_config"]["configs"]
if periods[0] != fs["schema_config"]["configs"][0] or len(periods) != 3:
    sys.exit(f"the filesystem period must stay first: {periods}")
if periods[1]["object_store"] != "s3" or str(periods[1]["from"]) != "2027-01-15" or periods[1]["schema"] != "v13" or periods[1]["store"] != "tsdb":
    sys.exit(f"the s3 period: {periods[1]}")
aws = s3["storage_config"]["aws"]
if aws["bucketnames"] != "${LOG_S3_BUCKET}" or aws["access_key_id"] != "${LOG_S3_ACCESS_KEY_ID}" or aws["secret_access_key"] != "${LOG_S3_SECRET_ACCESS_KEY}":
    sys.exit(f"storage_config.aws: {aws}")
if s3["compactor"]["delete_request_store"] != "s3" or not s3["compactor"]["retention_enabled"]:
    sys.exit(f"compactor: {s3['compactor']}")
if "${LOG_S3_FALLBACK_FROM:-2099-12-31}" not in open(sys.argv[2]).read():
    sys.exit("the rollback day does not come from LOG_S3_FALLBACK_FROM")
back = periods[2]
if back["object_store"] != "filesystem" or str(back["from"]) != "2099-12-31" or back["schema"] != "v13":
    sys.exit(f"the rollback period must be a far day until LOG_S3_FALLBACK_FROM is set: {back}")
if s3["ingester"] != dict(fs["ingester"], max_chunk_age="1h"):
    sys.exit(f"ingester: {s3['ingester']}")
for section in ("limits_config", "query_range", "server", "common"):
    if s3[section] != fs[section]:
        sys.exit(f"{section} differs from loki.yaml: retention, per-plan periods and limits must match")
rest = {k: v for k, v in s3["compactor"].items() if k != "delete_request_store"}
if rest != {k: v for k, v in fs["compactor"].items() if k != "delete_request_store"}:
    sys.exit("the compactor differs from loki.yaml beyond the delete store")
PY
# Log drains (EXC-658): the forwarder only with the profile; it reaches provisioning and the internet only.
render | python3 "$DIR/log_drains_check.py" off
render COMPOSE_PROFILES=hostlogs,logdrains HOST_LOGS_LOKI_URL=http://loki:3100 LOG_FORWARDER_TOKEN=$hex \
  | python3 "$DIR/log_drains_check.py" on
# Previews (EXC-660): the flag reaches provisioning.
# MCP invoke_function (EXC-684): the flag reaches provisioning.
echo "single-host required settings ok"
# Email through the operator's own relay (EXC-580) or SES: every setting in .env reaches provisioning.
out=$(render EMAIL_PROVIDER=smtp SMTP_HOST=mail.example.test SMTP_PORT=2587 SMTP_TLS=starttls \
  SMTP_USERNAME=relay-user SMTP_PASSWORD=relay-pass EMAIL_FROM_ADDRESS=noreply@example.test EMAIL_FROM_NAME=Acme \
  SES_ACCESS_KEY_ID=ses-id SES_SECRET_ACCESS_KEY=ses-secret SES_REGION=eu-west-1)
for want in 'EMAIL_PROVIDER: smtp' 'SMTP_HOST: mail.example.test' 'SMTP_PORT: "2587"' 'SMTP_TLS: starttls' \
  'SMTP_USERNAME: relay-user' 'SMTP_PASSWORD: relay-pass' 'EMAIL_FROM_NAME: Acme' \
  'SES_ACCESS_KEY_ID: ses-id' 'SES_SECRET_ACCESS_KEY: ses-secret' 'SES_REGION: eu-west-1'; do
  printf '%s\n' "$out" | grep -qF "$want" || { echo "email setting does not reach provisioning: $want" >&2; exit 1; }
done
# Sites (EXC-353): every Cloudflare setting in .env reaches provisioning.
out=$(render SITES_ENABLED=true SITES_CLOUDFLARE_ACCOUNT_ID=acct-9f3e SITES_CLOUDFLARE_API_TOKEN=cf-token \
  SITES_DISPATCH_NAMESPACE=excalibase-sites SITES_HOSTS_KV_NAMESPACE_ID=kv-7c21 SITES_BASE_DOMAIN=example.site \
  SITES_ZONE_ID=0123456789abcdef0123456789abcdef SITES_CUSTOM_DOMAIN_TARGET=cname.example.site SITES_MAX_ZONE_HOSTNAMES=40 \
  SITES_OUTBOUND_WORKER=excalibase-sites-outbound)
for want in 'SITES_ENABLED: "true"' 'SITES_CLOUDFLARE_ACCOUNT_ID: acct-9f3e' 'SITES_CLOUDFLARE_API_TOKEN: cf-token' \
  'SITES_DISPATCH_NAMESPACE: excalibase-sites' 'SITES_HOSTS_KV_NAMESPACE_ID: kv-7c21' 'SITES_BASE_DOMAIN: example.site' \
  'SITES_ZONE_ID: 0123456789abcdef0123456789abcdef' 'SITES_CUSTOM_DOMAIN_TARGET: cname.example.site' 'SITES_MAX_ZONE_HOSTNAMES: "40"' \
  'SITES_OUTBOUND_WORKER: excalibase-sites-outbound'; do
  printf '%s\n' "$out" | grep -qF "$want" || { echo "sites setting does not reach provisioning: $want" >&2; exit 1; }
done
# Git builds of sites on this host (EXC-671): off by default, and every setting in .env reaches provisioning.
out=$(render)
for want in 'SITES_GIT_BUILDS_ENABLED: "false"' 'SITES_BUILD_SLOTS: "1"'; do
  printf '%s\n' "$out" | grep -qF "$want" || { echo "site builds default does not reach provisioning: $want" >&2; exit 1; }
done
out=$(render TAG=9.9.9 SITES_GIT_BUILDS_ENABLED=true SITES_GITHUB_APP_ID=4242 SITES_GITHUB_APP_SLUG=acme-sites \
  SITES_GITHUB_CLIENT_ID=Iv1.abc SITES_GITHUB_CLIENT_SECRET=gh-secret SITES_GITHUB_APP_PRIVATE_KEY_FILE=/run/app.pem \
  SITES_GITHUB_WEBHOOK_SECRET=hook-secret SITES_BUILD_SLOTS=2 SITES_BUILD_EGRESS_ALLOW=git.lan:8080 SITES_CLOUDFLARE_API_URL=http://cf.test)
for want in 'SITES_GIT_BUILDS_ENABLED: "true"' 'SITES_GITHUB_APP_ID: "4242"' \
  'SITES_GITHUB_APP_SLUG: acme-sites' 'SITES_GITHUB_CLIENT_ID: Iv1.abc' 'SITES_GITHUB_CLIENT_SECRET: gh-secret' \
  'SITES_GITHUB_APP_PRIVATE_KEY_FILE: /run/app.pem' 'SITES_GITHUB_WEBHOOK_SECRET: hook-secret' 'SITES_BUILD_SLOTS: "2"' \
  'SITES_BUILD_EGRESS_ALLOW: git.lan:8080' 'SITES_CLOUDFLARE_API_URL: http://cf.test' \
  'SITES_BUILD_EGRESS_IMAGE: docker.io/excalibase/provisioning:9.9.9' 'SITES_GITHUB_API_URL: https://api.github.com'; do
  printf '%s\n' "$out" | grep -qF "$want" || { echo "site build setting does not reach provisioning: $want" >&2; exit 1; }
done
# Each deny list reaches provisioning under its own name, and neither stands in for the other (EXC-547).
out=$(render APP_EGRESS_EXTRA_DENY_CIDRS=198.51.100.1/32)
printf '%s\n' "$out" | grep -qF 'APP_EGRESS_EXTRA_DENY_CIDRS: 198.51.100.1/32' || { echo "the apps' list does not reach provisioning" >&2; exit 1; }
printf '%s\n' "$out" | grep -qF 'BUILD_EGRESS_EXTRA_DENY_CIDRS: ""' || { echo "the apps' list stood in for the builds'" >&2; exit 1; }
out=$(render BUILD_EGRESS_EXTRA_DENY_CIDRS=203.0.113.1/32)
printf '%s\n' "$out" | grep -qF 'BUILD_EGRESS_EXTRA_DENY_CIDRS: 203.0.113.1/32' || { echo "the builds' list does not reach provisioning" >&2; exit 1; }
printf '%s\n' "$out" | grep -qF 'APP_EGRESS_EXTRA_DENY_CIDRS: ""' || { echo "the builds' list stood in for the apps'" >&2; exit 1; }
echo "single-host site build settings ok"
