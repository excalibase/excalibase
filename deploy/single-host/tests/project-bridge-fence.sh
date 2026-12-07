#!/usr/bin/env sh
# EXC-687 on real bridges and real iptables: a Docker-in-Docker machine (its own
# network namespace, so the host's firewall is untouched) runs the bundle's firewall
# script, with project networks made as provisioning makes them, and upstreams that
# really answer for the metadata address, private ranges and the internet.
#
#   sh deploy/single-host/tests/project-bridge-fence.sh
#   DIND_IMAGE=docker.io/library/docker:27-dind sh deploy/single-host/tests/project-bridge-fence.sh
set -eu

DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
# EXC-881: CI pulls Docker Hub images from its mirror (IMAGE_MIRROR); unset, the names are unchanged.
# shellcheck disable=SC1091
. "$DIR/../../ci/mirror-images.sh"
IMG=$(mirror_ref docker.io/library/python:3.12-alpine)
DIND=${DIND_IMAGE:-$(mirror_ref docker.io/library/docker:29-dind)}
M=exc687-fence-$$
PUBLIC=203.0.113.5
DENIED=198.51.100.5
trap 'docker rm -f -v "$M" >/dev/null 2>&1 || true' EXIT
failed=0
ok() { echo "ok: $*"; }
ko() { echo "FAIL: $*" >&2; failed=1; }
d() { docker exec "$M" docker "$@"; }
on_machine() { docker exec "$M" sh -c "$1"; }

SERVE='import socket,sys
s=socket.socket();s.setsockopt(socket.SOL_SOCKET,socket.SO_REUSEADDR,1);s.bind(("0.0.0.0",int(sys.argv[1])));s.listen(50)
while True:
    c,_=s.accept();c.close()'
PROBE='import socket,sys
for spec in sys.argv[1:]:
    name,host,port=spec.split("=")
    s=socket.socket();s.settimeout(2)
    try: s.connect((host,int(port)));r="OPEN"
    except socket.timeout: r="dropped"
    except OSError as e: r="refused" if e.errno==111 else "unreachable"
    finally: s.close()
    print(name,r,flush=True)'

docker run -d --privileged --name "$M" -v /var/lib/docker -e DOCKER_TLS_CERTDIR= "$DIND" >/dev/null
tries=0
until d version >/dev/null 2>&1; do tries=$((tries + 1)); [ "$tries" -lt 120 ] || { ko "no daemon"; exit 1; }; sleep 1; done
docker image inspect "$IMG" >/dev/null 2>&1 || docker pull -q "$IMG" >/dev/null
docker save "$IMG" | docker exec -i "$M" docker load >/dev/null
docker exec "$M" apk add -q iproute2 >/dev/null
docker cp -q "$DIR/../host-firewall.sh" "$M:/host-firewall.sh"

# upstream <name> <machine's address> <its address>: a server off every bridge, routed by the machine.
upstream() {
  d run -d --name "up-$1" --network none "$IMG" python -c "$SERVE" 80 >/dev/null
  pid=$(d inspect -f '{{.State.Pid}}' "up-$1")
  on_machine "ip link add v$1 type veth peer name p$1 && ip link set p$1 netns $pid && ip addr add $2/24 dev v$1 && ip link set v$1 up && nsenter -t $pid -n ip addr add $3/24 dev p$1 && nsenter -t $pid -n ip link set p$1 up && nsenter -t $pid -n ip route add default via $2"
}
upstream meta 169.254.169.1 169.254.169.254
upstream prv 10.77.0.1 10.77.0.5
upstream lan 192.168.77.1 192.168.77.5
upstream inet 203.0.113.1 "$PUBLIC"
upstream deny 198.51.100.1 "$DENIED"
d run -d --name host-service --network host "$IMG" python -c "$SERVE" 2222 >/dev/null
ETH=$(on_machine "ip -4 -o addr show eth0 | awk '{print \$4}' | cut -d/ -f1")

d network create excalibase-tenants >/dev/null
d network create --subnet 10.203.250.0/28 excalibase-edge >/dev/null
d network create --internal --subnet 10.203.250.16/28 excalibase-dataplane >/dev/null
# What the edge publishes, and something else published on the host; wired as compose wires it.
d create --name edge --network excalibase-edge -p 0.0.0.0:443:443 -p 0.0.0.0:8443:8443 "$IMG" sh -c \
  "python -c '$SERVE' 443 & python -c '$SERVE' 8443 & wait" >/dev/null
d network connect excalibase-dataplane edge
d start edge >/dev/null
d run -d --name tenant-db --network excalibase-tenants "$IMG" python -c "$SERVE" 8080 >/dev/null

mkdir_bridges='mkdir -p /var/lib/excalibase-bridges; : >/var/lib/excalibase-bridges/networks; : >/var/lib/excalibase-bridges/members'
on_machine "$mkdir_bridges"
for network in excalibase-tenants excalibase-edge; do
  id=$(d network inspect "$network" -f '{{.Id}}' | cut -c1-12)
  subnet=$(d network inspect "$network" -f '{{(index .IPAM.Config 0).Subnet}}')
  on_machine "echo '$network br-$id $subnet' >>/var/lib/excalibase-bridges/networks"
done
on_machine 'printf "nameserver 8.8.8.8\n" >/tmp/resolv'
firewall() {
  on_machine "HOST_FIREWALL_NETWORKS=excalibase-tenants,excalibase-edge HOST_FIREWALL_TENANT_NETWORKS=excalibase-tenants \
    HOST_FIREWALL_PROJECT_BRIDGES=exnet+ HOST_FIREWALL_FUNCTION_BRIDGES=exnetz+ HOST_FIREWALL_EDGE_NETWORK=excalibase-edge HOST_FIREWALL_RESOLV_CONF=/tmp/resolv \
    APP_EGRESS_EXTRA_DENY_CIDRS=$DENIED/32 HOST_FIREWALL_ONCE=1 sh /host-firewall.sh $1"
}
firewall "" >/dev/null
firewall check || ko "the firewall's own check fails on real iptables"
ok "the firewall's rules hold on real iptables, with no project bridge yet"

# As provisioning names them: engineproxy.ProjectBridgeName.
bridge_name() { printf 'exnet%s' "$(printf '%s' "$1" | sha256sum | cut -c1-10)"; }
LABELS="--label excalibase.managed=true"
fenced_network() { d network create --driver bridge -o "com.docker.network.bridge.name=$(bridge_name "$1")" $LABELS "$1" >/dev/null; }

# Nothing told the firewall of this bridge, and the first thing the app does is try.
fenced_network excalibase-net-a
FIRST=$(d run --rm --name excalibase-app-first --network excalibase-net-a "$IMG" python -c "$PROBE" metadata=169.254.169.254=80 private=10.77.0.5=80 public="$PUBLIC"=80)
case "$FIRST" in
  *"metadata dropped"*"private dropped"*"public OPEN"*) ok "a bridge made after the firewall is fenced from an app's first instruction, internet open" ;;
  *) ko "the first instruction on a new bridge: $FIRST" ;;
esac

fenced_network excalibase-net-b
# Docker 27 refuses the isolated gateway, and provisioning names its bridge instead.
ISOLATED=1
d network create --driver bridge --internal -o com.docker.network.bridge.gateway_mode_ipv4=isolated \
  -o com.docker.network.bridge.gateway_mode_ipv6=isolated $LABELS excalibase-net-c >/dev/null 2>&1 || ISOLATED=
serve_on() { n=$1; shift; d run -d --name "$n" --label excalibase.managed=true "$@" "$IMG" python -c "$SERVE" 8080 >/dev/null; }
serve_on app-a --network excalibase-net-a
serve_on peer-a --network excalibase-net-a
serve_on app-b --network excalibase-net-b
[ -z "$ISOLATED" ] || serve_on app-c --network excalibase-net-c
serve_on db-a --network excalibase-tenants
d network connect excalibase-net-a db-a
d run -d --name documentdb-a --network container:db-a "$IMG" sleep 100000 >/dev/null
d run -d --name control "$IMG" sleep 100000 >/dev/null
# The edge joins the project's network when a route goes public: its published ports must still land.
d network connect excalibase-net-a edge

ip_on() { d inspect -f "{{(index .NetworkSettings.Networks \"$2\").IPAddress}}" "$1"; }
GW=$(d network inspect excalibase-net-a -f '{{(index .IPAM.Config 0).Gateway}}')
TARGETS="metadata=169.254.169.254=80 private=10.77.0.5=80 lan=192.168.77.5=80 extra-deny=$DENIED=80
host-address=$ETH=2222 host-gateway=$GW=2222 other-published=$ETH=8443 edge-published=$ETH=443
other-project=$(ip_on app-b excalibase-net-b)=8080 tenant-db=$(ip_on tenant-db excalibase-tenants)=8080
public=$PUBLIC=80 own-peer=$(ip_on peer-a excalibase-net-a)=8080"
probe() { d exec "$1" python -c "$PROBE" $TARGETS; }
result() { echo "$1" | awk -v want="$2" '$1 == want { print $2 }'; }

# control: on a bridge nothing guards, what the app must not reach answers, so its refusal means something.
CONTROL=$(probe control)
for target in metadata private lan extra-deny host-address public; do
  [ "$(result "$CONTROL" "$target")" = OPEN ] && ok "control: $target answers from an unguarded bridge" \
    || ko "control: $target does not answer from an unguarded bridge ($(result "$CONTROL" "$target")): the checks below prove nothing"
done

check_from() {
  from=$1
  got=$(probe "$from")
  for target in metadata private lan extra-deny host-address host-gateway other-published other-project; do
    [ "$(result "$got" "$target")" = dropped ] && ok "$from: $target dropped" || ko "$from: $target $(result "$got" "$target")"
  done
  for target in public edge-published; do
    [ "$(result "$got" "$target")" = OPEN ] && ok "$from: $target open" || ko "$from: $target $(result "$got" "$target")"
  done
}
check_from app-a
[ "$(result "$(probe app-a)" own-peer)" = OPEN ] && ok "app-a: its own project answers" || ko "app-a cannot reach its own project"
[ "$(result "$(probe app-a)" tenant-db)" = dropped ] && ok "app-a: another project's database dropped" || ko "app-a reached a tenant directly"
# Joining the project network moves a database's default route onto the project bridge.
d exec db-a ip route show default | grep -q "via $GW" && ok "db-a: its default route is on the project bridge" || ko "db-a's default route: $(d exec db-a ip route show default)"
check_from db-a
check_from documentdb-a
FROM_B=$(probe app-b)
[ "$(result "$FROM_B" edge-published)" = OPEN ] && ok "app-b, with the edge not on its network: edge-published open" || ko "app-b: edge-published $(result "$FROM_B" edge-published)"

# EXC-965: a function runtime's network, on its own bridge under the function wildcard, reaches off the host only on
# the TCP ports the engine proxy wrote for it; before a line names it, its first instruction reaches no port at all.
fn_bridge_name() { printf 'exnetz%s' "$(printf '%s|%s' "$1" "$2" | sha256sum | cut -c1-9)"; }
FN_NET=excalibase-net-fn-0123456789ab
FN_BRIDGE=$(fn_bridge_name "$FN_NET" 80)
d exec -d up-inet python -c "$SERVE" 8080
d network create --driver bridge -o "com.docker.network.bridge.name=$FN_BRIDGE" $LABELS --label excalibase.component=function-runtime \
  --label excalibase.egress-ports=80 "$FN_NET" >/dev/null
fn_probe() { d run --rm --network "$FN_NET" "$IMG" python -c "$PROBE" allowed="$PUBLIC"=80 other-port="$PUBLIC"=8080 metadata=169.254.169.254=80 private=10.77.0.5=80; }
write_functions() { printf '%s' "$1" | docker exec -i "$M" sh -c 'cat >/var/lib/excalibase-bridges/functions.n && mv /var/lib/excalibase-bridges/functions.n /var/lib/excalibase-bridges/functions'; }
expect_fn() {
  got=$(fn_probe)
  for pair in $1; do
    [ "$(result "$got" "${pair%%:*}")" = "${pair#*:}" ] && ok "function bridge ($2): ${pair%%:*} ${pair#*:}" || ko "function bridge ($2): ${pair%%:*} $(result "$got" "${pair%%:*}"), want ${pair#*:}"
  done
}
[ "$(result "$(d exec app-a python -c "$PROBE" other-port="$PUBLIC"=8080)" other-port)" = OPEN ] && ok "control: the other port answers from a project bridge" \
  || ko "control: $PUBLIC:8080 does not answer from a project bridge: the checks below prove nothing"
expect_fn "allowed:dropped other-port:dropped metadata:dropped" "no line yet"
write_functions "$FN_BRIDGE 80
"
firewall "" >/dev/null
firewall check || ko "the check fails with a functions file"
expect_fn "allowed:OPEN other-port:dropped metadata:dropped private:dropped" "its port written"
# Removed with its network: the proxy drops the line, and the next pass closes the bridge again.
write_functions ""
firewall "" >/dev/null
expect_fn "allowed:dropped other-port:dropped" "its line gone"
write_functions "$FN_BRIDGE 80
"
firewall "" >/dev/null

# EXC-683 (reopened): the tenants' databases share one bridge, and a tenant of one project must not reach another's.
# The engine proxy names the platform's own containers on that bridge in the members file; nothing else passes.
TENANT_PORT=5432
serve_tenant() { d run -d --name "$1" --network excalibase-tenants "$IMG" python -c "$SERVE" "$TENANT_PORT" >/dev/null; }
serve_tenant tf-tenant-a
serve_tenant tf-tenant-b
d run -d --name tf-platform --network excalibase-tenants "$IMG" python -c "$SERVE" "$TENANT_PORT" >/dev/null
d run -d --name tf-watcher --network excalibase-tenants "$IMG" python -c "$SERVE" "$TENANT_PORT" >/dev/null
write_members() {
  for name in "$@"; do echo "excalibase-tenants $(ip_on "$name" excalibase-tenants)"; done | docker exec -i "$M" sh -c 'cat >/var/lib/excalibase-bridges/members.n && mv /var/lib/excalibase-bridges/members.n /var/lib/excalibase-bridges/members'
}
publish_members() { write_members "$@"; firewall "" >/dev/null; }
reaches() { d exec "$1" python -c "$PROBE" t="$(ip_on "$2" excalibase-tenants)=$TENANT_PORT" | awk '{ print $2 }'; }
expect_reach() {
  got=$(reaches "$1" "$2")
  [ "$got" = "$3" ] && ok "$1 -> $2: $3" || ko "$1 -> $2: $got, want $3"
}
publish_members tf-platform
firewall check || ko "the check fails with a members file"
expect_reach tf-tenant-a tf-tenant-b dropped
expect_reach tf-tenant-b tf-tenant-a dropped
expect_reach tf-tenant-a tf-watcher dropped
expect_reach tf-platform tf-tenant-a OPEN
expect_reach tf-platform tf-tenant-b OPEN
# A tenant starts no connection to the platform: nothing needs it, and the API of provisioning is not for it.
expect_reach tf-tenant-a tf-platform dropped
# A watcher the proxy names (EXC-612) is let through to its database at the next pass, and no longer once it is gone.
expect_reach tf-watcher tf-tenant-a dropped
publish_members tf-platform tf-watcher
expect_reach tf-watcher tf-tenant-a OPEN
expect_reach tf-tenant-b tf-watcher dropped
publish_members tf-platform
expect_reach tf-watcher tf-tenant-a dropped
[ "$(d exec tf-tenant-a python -c "$PROBE" public="$PUBLIC"=80 | awk '{ print $2 }')" = OPEN ] && ok "a tenant still reaches the public internet" || ko "a tenant lost the public internet"
# The running guard looks at the members file every few seconds, not only at its long interval: a watcher
# that starts is let through to its database at once, while a tenant stays dropped.
on_machine "HOST_FIREWALL_NETWORKS=excalibase-tenants,excalibase-edge HOST_FIREWALL_TENANT_NETWORKS=excalibase-tenants \
  HOST_FIREWALL_PROJECT_BRIDGES=exnet+ HOST_FIREWALL_FUNCTION_BRIDGES=exnetz+ HOST_FIREWALL_EDGE_NETWORK=excalibase-edge HOST_FIREWALL_RESOLV_CONF=/tmp/resolv \
  APP_EGRESS_EXTRA_DENY_CIDRS=$DENIED/32 HOST_FIREWALL_INTERVAL=600 HOST_FIREWALL_TICK=1 nohup sh /host-firewall.sh >/tmp/fw-tick.log 2>&1 & echo \$! >/tmp/fw-tick.pid"
python3 -c 'import time;time.sleep(4)' 2>/dev/null || sleep 4
write_members tf-platform tf-watcher
python3 -c 'import time;time.sleep(5)' 2>/dev/null || sleep 5
expect_reach tf-watcher tf-tenant-a OPEN
expect_reach tf-tenant-b tf-tenant-a dropped
on_machine 'kill $(cat /tmp/fw-tick.pid) 2>/dev/null; :'
publish_members tf-platform
# The passes match by address, so a tenant must not be able to forge one: provisioning creates databases without
# NET_RAW (raw sockets and ARP spoofing need it). A container with Docker's defaults can open one, one without cannot.
RAW='import socket
try:
    socket.socket(socket.AF_INET, socket.SOCK_RAW, socket.IPPROTO_RAW); print("raw-socket allowed")
except PermissionError:
    print("raw-socket refused")'
d run -d --name tf-default-caps --network excalibase-tenants "$IMG" sleep 100000 >/dev/null
d run -d --name tf-no-net-raw --cap-drop NET_RAW --network excalibase-tenants "$IMG" sleep 100000 >/dev/null
[ "$(d exec tf-default-caps python -c "$RAW")" = "raw-socket allowed" ] && ok "control: Docker's default capabilities allow a raw socket" || ko "control: no raw socket with default capabilities"
[ "$(d exec tf-no-net-raw python -c "$RAW")" = "raw-socket refused" ] && ok "a container without NET_RAW cannot forge a source address" || ko "a container without NET_RAW opened a raw socket"
# Same-bridge frames reach iptables only with bridge-nf-call-iptables on: with it off the fence does not hold,
# so the firewall must not call itself healthy.
BRNF=/proc/sys/net/bridge/bridge-nf-call-iptables
HOST_BRNF=$(cat $BRNF 2>/dev/null || echo none)
on_machine "echo 0 >$BRNF"
# The control: the very rules that dropped it above do not see the frames, so the tenants answer each other.
expect_reach tf-tenant-a tf-tenant-b OPEN
if firewall check >/dev/null 2>&1; then ko "the check passes with bridge-nf-call-iptables off"; else ok "the check fails with bridge-nf-call-iptables off"; fi
if firewall "" >/dev/null 2>&1; then ko "the firewall reports ready with bridge-nf-call-iptables off"; else ok "the firewall refuses to be ready with bridge-nf-call-iptables off"; fi
on_machine "echo 1 >$BRNF"
firewall "" >/dev/null
firewall check || ko "the check fails once bridge-nf-call-iptables is back"
[ "$(cat $BRNF 2>/dev/null || echo none)" = "$HOST_BRNF" ] || ko "the test changed this host's bridge-nf-call-iptables"

# APP_EGRESS=none on Docker 28+: nothing to guard, and no route anyway.
if [ -n "$ISOLATED" ]; then
  NONE=$(d exec app-c python -c "$PROBE" metadata=169.254.169.254=80 public="$PUBLIC"=80 host=$ETH=2222)
  case "$NONE" in
    *"metadata unreachable"*"public unreachable"*"host unreachable"*) ok "APP_EGRESS=none: no route to anything" ;;
    *) ko "APP_EGRESS=none: $NONE" ;;
  esac
else
  ok "this engine has no isolated gateway: nothing to check for APP_EGRESS=none"
fi
EDGE_ON_PROJECT=$(ip_on edge excalibase-net-a)
THROUGH=$(d exec app-a python -c "$PROBE" edge-direct="$EDGE_ON_PROJECT"=443 edge-other-port="$EDGE_ON_PROJECT"=8443)
[ "$(result "$THROUGH" edge-direct)" = OPEN ] && ok "app-a: the edge, on its own network, answers" || ko "app-a to the edge on its network: $THROUGH"

# The health check notices, the next pass puts it back: the case a reload leaves open for up to INTERVAL.
on_machine 'iptables -D DOCKER-USER -i exnet+ -j EXCALIBASE-APP'
if firewall check >/dev/null 2>&1; then ko "the check passes with the wildcard gone"; else ok "the check fails with the wildcard gone"; fi
firewall "" >/dev/null
firewall check || ko "the rerun did not restore the wildcard"
ok "a rerun restores it"

# EXC-687 review: what a reload does. A connection opened while the rules were gone stops when they return.
ECHO='import socket
listener=socket.socket();listener.setsockopt(socket.SOL_SOCKET,socket.SO_REUSEADDR,1);listener.bind(("0.0.0.0",81));listener.listen(5)
while True:
    conn,_=listener.accept()
    while True:
        data=conn.recv(100)
        if not data: break
        conn.send(data)'
d exec -d up-meta python -c "$ECHO"
on_machine 'iptables -D DOCKER-USER -i exnet+ -j EXCALIBASE-APP; iptables -D FORWARD -i exnet+ -j EXCALIBASE-APP'
d exec -d app-a python -c 'import socket,time
held=socket.socket();held.settimeout(3)
out=open("/tmp/held","a")
try:
    held.connect(("169.254.169.254",81))
except OSError as error:
    print("no connection",error,file=out,flush=True);raise SystemExit
for tick in range(20):
    try:
        held.send(b"x");print("reply",held.recv(10),file=out,flush=True)
    except OSError as error:
        print("cut",error,file=out,flush=True)
    time.sleep(1)'
wait_seconds() { python3 -c "import time;time.sleep($1)" 2>/dev/null || sleep "$1"; }
wait_seconds 3
case "$(d exec app-a cat /tmp/held 2>&1)" in
  *reply*) ok "control: with the rules gone a connection to metadata opens and answers" ;;
  *) ko "control: no connection opened in the window: $(d exec app-a cat /tmp/held 2>&1)" ;;
esac
firewall "" >/dev/null
d exec app-a sh -c ": >/tmp/held"
wait_seconds 6
case "$(d exec app-a tail -2 /tmp/held 2>&1)" in
  *reply*) ko "the held connection outlived the rules: $(d exec app-a tail -2 /tmp/held)" ;;
  *cut*) ok "a connection opened in the reload window stops when the rules return" ;;
  *) ko "the held connection: $(d exec app-a cat /tmp/held 2>&1)" ;;
esac

on_machine "HOST_FIREWALL_NETWORKS=excalibase-tenants,excalibase-edge HOST_FIREWALL_TENANT_NETWORKS=excalibase-tenants \
  HOST_FIREWALL_PROJECT_BRIDGES=exnet+ HOST_FIREWALL_FUNCTION_BRIDGES=exnetz+ HOST_FIREWALL_EDGE_NETWORK=excalibase-edge HOST_FIREWALL_RESOLV_CONF=/tmp/resolv \
  APP_EGRESS_EXTRA_DENY_CIDRS=$DENIED/32 HOST_FIREWALL_INTERVAL=2 nohup sh /host-firewall.sh >/tmp/fw.log 2>&1 & echo \$! >/tmp/fw.pid"
guard_alive() { on_machine 'kill -0 $(cat /tmp/fw.pid) 2>/dev/null'; }
wait_seconds 3

# Restarting nftables.service flushes everything, Docker's chains too: ours come back without them.
on_machine 'apk add -q nftables >/dev/null 2>&1; nft flush ruleset'
wait_seconds 6
guard_alive && ok "the guard survives a flushed ruleset" || ko "the guard died on a flushed ruleset: $(on_machine 'tail -3 /tmp/fw.log')"
if firewall check >/dev/null 2>&1; then ko "the check passes with Docker's chains gone"; else ok "the check fails with Docker's chains gone, so nothing held starts"; fi
AFTER=$(probe app-a)
for target in metadata private lan extra-deny host-address host-gateway other-project tenant-db; do
  [ "$(result "$AFTER" "$target")" = dropped ] && ok "after a flush: $target dropped" || ko "after a flush: $target $(result "$AFTER" "$target")"
done
on_machine "iptables -S INPUT | grep -q 'exnet+ -j EXCALIBASE-HOST'" && ok "after a flush: the host's chain is hooked again" || ko "the INPUT wildcard stayed off"
# Docker's own forwarding is gone with the flush, so nothing reaches out; what matters is that the bridge's grant is
# back and nothing else of it passes.
expect_fn "other-port:dropped metadata:dropped" "after a flush"
on_machine "iptables -S EXCALIBASE-FN | grep -q -- '-i $FN_BRIDGE -p tcp -m tcp --dport 80 -j RETURN'" && ok "after a flush: the function bridge's port is back" \
  || ko "after a flush: $(on_machine 'iptables -S EXCALIBASE-FN')"
on_machine 'kill $(cat /tmp/fw.pid) 2>/dev/null; :'

[ "$failed" = 0 ] || { echo "project-bridge-fence: FAILED" >&2; exit 1; }
echo "project-bridge-fence: ok"
