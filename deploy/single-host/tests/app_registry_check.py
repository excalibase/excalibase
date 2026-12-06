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

root = pathlib.Path(sys.argv[1])
cfg = yaml.safe_load(sys.stdin)
services, networks, volumes = cfg["services"], cfg["networks"], cfg["volumes"]
failures = []
DISK = "/var/lib/excalibase-app-registry"


def nets(name):
    return set(services[name].get("networks") or {})


def mounts(name):
    return {v.get("target"): v for v in services[name].get("volumes") or []}


zot, setup, prov = services.get("app-registry"), services.get("app-registry-setup"), services["provisioning"]
if not zot or not setup:
    sys.exit("no app-registry or no app-registry-setup service")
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
for name in ("app-registry", "app-registry-setup"):
    if services[name].get("ports"):
        failures.append(f"{name} publishes ports")
if setup.get("network_mode") != "none":
    failures.append(f"app-registry-setup network_mode {setup.get('network_mode')!r}, want none")

# Tenant containers never join it: the proxy admits neither its name nor its prefix, and the firewall guards its bridge.
proxy_env = services["engine-proxy"]["environment"]
if net.get("name") in proxy_env.get("PROXY_NETWORKS", "").split(",") or str(net.get("name")).startswith(proxy_env.get("PROXY_NETWORK_PREFIX", "-")):
    failures.append("the engine proxy admits containers to the registry network")
if net.get("name") not in proxy_env.get("PROXY_BRIDGE_NETWORKS", "").split(","):
    failures.append("the engine proxy does not name the registry network's bridge")
if net.get("name") not in services["host-firewall"]["environment"].get("HOST_FIREWALL_NETWORKS", "").split(","):
    failures.append("the host firewall does not guard the registry network's bridge")

# Hardened: no root, no capabilities, a read-only root, bounded memory and processes.
if zot.get("user") != "1000:1000" or not zot.get("read_only") or "ALL" not in (zot.get("cap_drop") or []) \
        or "no-new-privileges:true" not in (zot.get("security_opt") or []):
    failures.append("app-registry is not an unprivileged read-only container")
if not zot.get("mem_limit") or not zot.get("pids_limit"):
    failures.append("app-registry has no memory or pids limit")
if zot.get("restart") != "unless-stopped" or setup.get("restart") != "no":
    failures.append("app-registry must restart and its setup must be a one-shot")
if "ALL" not in (setup.get("cap_drop") or []) or setup.get("cap_add") or "no-new-privileges:true" not in (setup.get("security_opt") or []):
    failures.append("app-registry-setup keeps capabilities")

# The signing key: made by the release's own binary, kept from zot, read-only to provisioning.
key_volume, public_volume = "app_registry_key", "app_registry_public"
for key in (key_volume, public_volume):
    if not (volumes.get(key) or {}).get("name", "").startswith("excalibase-platform-app-registry-"):
        failures.append(f"volume {key} is not named excalibase-platform-app-registry-*")
if setup.get("image") != prov.get("image"):
    failures.append("app-registry-setup does not run the release's own image")
command = " ".join(setup.get("entrypoint") or []) + " " + " ".join(setup.get("command") or [])
if "app-registry keys" not in command or "apk" in command:
    failures.append(f"app-registry-setup does not make the key with the release binary: {command!r}")
if ".excalibase-registry-disk" not in command:
    failures.append("app-registry-setup does not refuse a registry disk that is not mounted")
setup_mounts, zot_mounts, prov_mounts = mounts("app-registry-setup"), mounts("app-registry"), mounts("provisioning")
if {v.get("source") for v in setup_mounts.values()} != {key_volume, public_volume, DISK}:
    failures.append(f"app-registry-setup mounts {sorted(str(v.get('source')) for v in setup_mounts.values())}")
if any(v.get("source") == DISK and not v.get("read_only") for v in setup_mounts.values()):
    failures.append("app-registry-setup can write the registry disk")
if any(v.get("source") == key_volume for v in zot_mounts.values()):
    failures.append("zot mounts the signing key")
key_file = prov["environment"].get("APP_REGISTRY_TOKEN_KEY_FILE", "")
key_mount = [v for t, v in prov_mounts.items() if v.get("source") == key_volume and key_file.startswith(t + "/")]
if len(key_mount) != 1 or not key_mount[0].get("read_only"):
    failures.append(f"provisioning does not read {key_file!r} from the key volume read-only")
if (prov.get("depends_on") or {}).get("app-registry-setup", {}).get("condition") != "service_completed_successfully":
    failures.append("provisioning starts before the key exists")
if (zot.get("depends_on") or {}).get("app-registry-setup", {}).get("condition") != "service_completed_successfully":
    failures.append("zot starts before its disk is checked and its key's public half exists")

# zot: tokens only, signed by provisioning, for the name provisioning's images carry.
http = zot_conf.get("http") or {}
auth = http.get("auth") or {}
bearer = auth.get("bearer") or {}
if set(auth) != {"bearer"} or "accessControl" in http:
    failures.append(f"zot auth is {sorted(auth)} (accessControl: {'accessControl' in http}), want bearer tokens only")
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

if failures:
    sys.exit("\n".join(failures))
print("single-host app registry ok")
