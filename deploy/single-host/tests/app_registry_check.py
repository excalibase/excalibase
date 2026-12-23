"""EXC-677: the registry of built images on a single host, as the compose files render it.

    docker compose -f compose.yaml -f compose.app-registry.yaml config | python3 app_registry_check.py REPO_ROOT

zot is reached by provisioning alone, on a network of their own; it is never published, takes only
tokens provisioning signs, never holds the signing key, and keeps its images on the capped disk
app-registry-disk.sh makes.
"""
import json
import pathlib
import re
import sys

import yaml

from registry_uid_scan import image_uids

root = pathlib.Path(sys.argv[1])
cfg = yaml.safe_load(sys.stdin)
services, networks, volumes = cfg["services"], cfg["networks"], cfg["volumes"]
failures = []
DISK = "/var/lib/excalibase-app-registry"


def nets(name):
    return set(services[name].get("networks") or {})


def mounts(name):
    return {v.get("target"): v for v in services[name].get("volumes") or []}


zot, keys, disk_check, prov = services.get("app-registry"), services.get("app-registry-key"), services.get("app-registry-disk"), services["provisioning"]
if not zot or not keys or not disk_check:
    sys.exit("no app-registry, app-registry-key or app-registry-disk service")
one_shots = {"app-registry-key": keys, "app-registry-disk": disk_check}
zot_conf = json.loads((root / "deploy/single-host/app-registry/config.json").read_text())

# The image is the one the chart runs and the integration tests prove tokens against, by digest.
pinned = re.search(r'const zotImage = "([^"]+)"', (root / "server-go/internal/appregistry/zot_integration_test.go").read_text()).group(1)
if zot.get("image") != pinned:
    failures.append(f"app-registry image {zot.get('image')!r}, want the tested {pinned!r}")

# Reached by provisioning alone: an internal network of their own, nothing published.
net = networks.get("registry") or {}
if net.get("name") != "excalibase-registry" or not net.get("internal"):
    failures.append(f"registry network {net}, want internal excalibase-registry")
if nets("app-registry") != {"registry"}:
    failures.append(f"app-registry networks {sorted(nets('app-registry'))}, want only registry")
members = {n for n, s in services.items() if "registry" in (s.get("networks") or {})}
if members != {"app-registry", "provisioning"}:
    failures.append(f"registry network members {sorted(members)}, want app-registry and provisioning")
if zot.get("ports"):
    failures.append("app-registry publishes ports")
for name, one_shot in one_shots.items():
    if one_shot.get("ports") or one_shot.get("network_mode") != "none":
        failures.append(f"{name} has a network or a published port")
    if "ALL" not in (one_shot.get("cap_drop") or []) or one_shot.get("cap_add") or "no-new-privileges:true" not in (one_shot.get("security_opt") or []):
        failures.append(f"{name} keeps capabilities")
    if one_shot.get("restart") != "no" or not one_shot.get("read_only"):
        failures.append(f"{name} is not a read-only one-shot")
    if one_shot.get("image") != prov.get("image"):
        failures.append(f"{name} does not run the release's own image")

# Tenant containers never join it: the proxy admits neither its name nor its prefix, and the firewall guards its bridge.
proxy_env = services["engine-proxy"]["environment"]
if net.get("name") in proxy_env.get("PROXY_NETWORKS", "").split(",") or str(net.get("name")).startswith(proxy_env.get("PROXY_NETWORK_PREFIX", "-")):
    failures.append("the engine proxy admits containers to the registry network")
if net.get("name") not in proxy_env.get("PROXY_BRIDGE_NETWORKS", "").split(","):
    failures.append("the engine proxy does not name the registry network's bridge")
if net.get("name") not in services["host-firewall"]["environment"].get("HOST_FIREWALL_NETWORKS", "").split(","):
    failures.append("the host firewall does not guard the registry network's bridge")
if net.get("name") not in services["host-firewall"]["environment"].get("HOST_FIREWALL_CLOSED_NETWORKS", "").split(","):
    failures.append("the host firewall lets the tenants' bridge forward to the registry network")

# zot's uid is its own. On both engines a container uid is a host id (rootless Podman maps it into the platform
# user's subordinate ids), so a uid another service or image runs as would let a zot escape read that service's
# /proc/<pid>/environ and files, and provisioning's secrets and the registry token key with them.
ZOT_UID = "65533"
zot_uid = str(zot.get("user", "")).split(":")[0]
if zot_uid != ZOT_UID:
    failures.append(f"zot runs as uid {zot_uid!r}, want its own {ZOT_UID}")
others = {name: str(svc["user"]).split(":")[0] for name, svc in services.items() if name != "app-registry" and svc.get("user")}
# (Dockerfile, user) -> the uid the base image gives it (documentdb: `id documentdb` in the gateway image; deno: adduser --uid 1000 in denoland/deno_docker alpine.dockerfile).
BASE_IMAGE_USERS = {("charts/documentdb-gateway/Dockerfile", "documentdb"): "1000", ("deno-server/Dockerfile", "deno"): "1000"}
image_users = {}
for dockerfile in sorted(root.rglob("Dockerfile*")):
    if "node_modules" in dockerfile.parts or "testdata" in dockerfile.parts:
        continue
    name = str(dockerfile.relative_to(root))
    # A user the base image made: its uid is named in BASE_IMAGE_USERS, so a new one nobody has looked at fails.
    found, failure = image_uids(name, dockerfile.read_text(), BASE_IMAGE_USERS)
    image_users[name] = found
    if failure:
        failures.append(f"{failure}: the scan cannot tell whether it is zot's uid {ZOT_UID}")
clashes = [name for name, uid in others.items() if uid == zot_uid] + [f for f, uids in image_users.items() if zot_uid in uids]
if clashes:
    failures.append(f"another service or image runs as zot's uid {zot_uid}: {clashes}")
if not any("1000" in uids for uids in image_users.values()):
    failures.append("the uid scan found no Dockerfile user (provisioning's appuser is 1000): the scan is broken")

# Hardened: no root, no capabilities, a read-only root, bounded memory and processes.
if zot.get("user") != f"{ZOT_UID}:{ZOT_UID}" or not zot.get("read_only") or "ALL" not in (zot.get("cap_drop") or []) \
        or "no-new-privileges:true" not in (zot.get("security_opt") or []):
    failures.append("app-registry is not an unprivileged read-only container")
if not zot.get("mem_limit") or not zot.get("pids_limit"):
    failures.append("app-registry has no memory or pids limit")
if zot.get("restart") != "unless-stopped":
    failures.append("app-registry does not restart")

# The signing key: made by the release's own binary, kept from zot, read-only to provisioning.
key_volume, public_volume = "app_registry_key", "app_registry_public"
for key in (key_volume, public_volume):
    if not (volumes.get(key) or {}).get("name", "").startswith("excalibase-platform-app-registry-"):
        failures.append(f"volume {key} is not named excalibase-platform-app-registry-*")
if (keys.get("entrypoint") or [])[:3] != ["/bin/excalibase-provisioning", "app-registry", "keys"]:
    failures.append(f"app-registry-key does not make the key with the release binary: {keys.get('entrypoint')!r}")
if ".excalibase-registry-disk" not in " ".join(disk_check.get("entrypoint") or []):
    failures.append("app-registry-disk does not refuse a registry disk that is not mounted")
key_mounts, check_mounts, zot_mounts, prov_mounts = mounts("app-registry-key"), mounts("app-registry-disk"), mounts("app-registry"), mounts("provisioning")
if {v.get("source") for v in key_mounts.values()} != {key_volume, public_volume}:
    failures.append(f"app-registry-key mounts {sorted(str(v.get('source')) for v in key_mounts.values())}, want the two key volumes alone")
if [v.get("source") for v in check_mounts.values()] != [DISK] or not all(v.get("read_only") for v in check_mounts.values()):
    failures.append("app-registry-disk does not mount the registry disk alone, read-only")
if any(v.get("source") == key_volume for v in check_mounts.values()):
    failures.append("the disk check mounts the signing key")
# A missing disk takes down the registry, never provisioning: only zot waits for the disk check.
if "app-registry-disk" in (prov.get("depends_on") or {}):
    failures.append("provisioning waits for the registry's disk")
# An SELinux host lets a container touch the disk only with its label.
for name, mount in (("app-registry-disk", check_mounts.get("/registry-disk")), ("app-registry", zot_mounts.get("/var/lib/registry"))):
    if ((mount or {}).get("bind") or {}).get("selinux") != "z":
        failures.append(f"{name} mounts the registry disk without an SELinux label (:z)")
if any(v.get("source") == key_volume for v in zot_mounts.values()):
    failures.append("zot mounts the signing key")
key_file = prov["environment"].get("APP_REGISTRY_TOKEN_KEY_FILE", "")
key_mount = [v for t, v in prov_mounts.items() if v.get("source") == key_volume and key_file.startswith(t + "/")]
if len(key_mount) != 1 or not key_mount[0].get("read_only"):
    failures.append(f"provisioning does not read {key_file!r} from the key volume read-only")
if (prov.get("depends_on") or {}).get("app-registry-key", {}).get("condition") != "service_completed_successfully":
    failures.append("provisioning starts before the key exists")
for needed in one_shots:
    if (zot.get("depends_on") or {}).get(needed, {}).get("condition") != "service_completed_successfully":
        failures.append(f"zot starts before {needed} has finished")
# A failed disk check must not fail `compose up`: a required dependency would stop every service still waiting to start.
if (zot.get("depends_on") or {}).get("app-registry-disk", {}).get("required") is not False:
    failures.append("a missing registry disk stops the whole stack: app-registry-disk must be an optional dependency")

# A publish takes a built image in on a volume of its own, which no other service mounts.
spool = prov["environment"].get("APP_BUILD_SPOOL_PATH", "")
spool_mount = prov_mounts.get(spool) or {}
if not spool or spool_mount.get("type") != "volume" or spool_mount.get("read_only"):
    failures.append(f"provisioning has no writable volume at its app build spool {spool!r}")
elif (volumes.get(spool_mount.get("source")) or {}).get("name") != "excalibase-platform-app-build-spool":
    failures.append(f"the app build spool's volume is {volumes.get(spool_mount.get('source'))}, want excalibase-platform-app-build-spool")
sharing = sorted(n for n, svc in services.items() if n != "provisioning" and any(v.get("source") == spool_mount.get("source") for v in svc.get("volumes") or []))
if spool_mount and sharing:
    failures.append(f"{sharing} mount the app build spool")
if spool and spool == prov["environment"].get("STORAGE_PATH"):
    failures.append("the app build spool is the platform's own storage path")

# zot: tokens only, signed by provisioning, for the name provisioning's images carry.
http = zot_conf.get("http") or {}
auth = http.get("auth") or {}
bearer = auth.get("bearer") or {}
if set(auth) != {"bearer"} or "accessControl" in http:
    failures.append(f"zot auth is {sorted(auth)} (accessControl: {'accessControl' in http}), want bearer tokens only")
# Buildpacks build onto a run image whose manifest is Docker's, and the built image keeps that type: zot
# answers such a manifest 415 unless told to take it.
if "docker2s2" not in (http.get("compat") or []):
    failures.append("zot refuses Docker-schema manifests (http.compat lacks docker2s2), which a Buildpacks build pushes")
penv = prov["environment"]
if bearer.get("service") != penv.get("APP_REGISTRY_HOST") or not penv.get("APP_REGISTRY_HOST"):
    failures.append(f"zot serves {bearer.get('service')!r}, provisioning signs for {penv.get('APP_REGISTRY_HOST')!r}")
if bearer.get("realm") != f"http://provisioning:{penv.get('PORT')}/internal/registry/token":
    failures.append(f"zot's realm {bearer.get('realm')!r} is not provisioning's token service on its internal port")
if penv.get("APP_REGISTRY_URL") != f"http://app-registry:{http.get('port')}":
    failures.append(f"APP_REGISTRY_URL={penv.get('APP_REGISTRY_URL')!r}, zot listens on {http.get('port')!r}")
if set(penv.get("APP_REGISTRY_ALIASES", "").split(",")) != {"app-registry", zot.get("container_name")}:
    failures.append(f"APP_REGISTRY_ALIASES={penv.get('APP_REGISTRY_ALIASES')!r}, want the names that reach zot here")
cert = bearer.get("cert", "")
cert_mount = [v for t, v in zot_mounts.items() if v.get("source") == public_volume and cert.startswith(t + "/")]
if len(cert_mount) != 1 or not cert_mount[0].get("read_only"):
    failures.append(f"zot does not read its token certificate {cert!r} from the public volume read-only")
conf_mount = [v for v in zot_mounts.values() if v.get("target") == "/etc/zot/config.json"]
if len(conf_mount) != 1 or not conf_mount[0].get("read_only") or "/etc/zot/config.json" not in (zot.get("command") or []):
    failures.append("zot does not serve the checked-in config, read-only")

# Images on the capped disk alone: the mount app-registry-disk.sh makes, below its lost+found and marker.
store = (zot_conf.get("storage") or {}).get("rootDirectory", "")
data = [v for t, v in zot_mounts.items() if store.startswith(t + "/")]
if len(data) != 1 or data[0].get("source") != DISK or data[0].get("type") != "bind":
    failures.append(f"zot's store {store!r} is not on the registry disk {DISK}")
writable = sorted(t for t, v in zot_mounts.items() if not v.get("read_only"))
if writable != ["/var/lib/registry"]:
    failures.append(f"zot can write {writable}, want its store only")
if not (zot_conf.get("storage") or {}).get("gc"):
    failures.append("zot never frees untagged images")

# Built images reach the engine as a checked load, never a pull (EXC-677): the proxy caps a load at the largest
# image a plan allows, and refuses a pull or a create naming any of the registry's names.
load_max = proxy_env.get("PROXY_IMAGE_LOAD_MAX_BYTES", "")
if not str(load_max).isdigit() or int(load_max) < 5 << 30:
    failures.append(f"PROXY_IMAGE_LOAD_MAX_BYTES={load_max!r}, want at least the largest plan's image (5 GiB)")
names = {penv.get("APP_REGISTRY_HOST"), *penv.get("APP_REGISTRY_ALIASES", "").split(",")} - {None, ""}
if set(proxy_env.get("PROXY_BUILT_IMAGE_REGISTRIES", "").split(",")) != names:
    failures.append(f"PROXY_BUILT_IMAGE_REGISTRIES={proxy_env.get('PROXY_BUILT_IMAGE_REGISTRIES')!r}, want every name of the registry {sorted(names)}")

if failures:
    sys.exit("\n".join(failures))
print("single-host app registry ok")
