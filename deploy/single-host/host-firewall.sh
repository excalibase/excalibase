#!/bin/sh
# EXC-683: the platform's networks are bridges with an address on the host, so a
# container on one (a tenant database runs its users' SQL) could open a
# connection to any host service listening on every address, and from the
# tenant network, forwarded, to the cloud's metadata service or the LAN.
#
# The engine proxy writes each platform network's real bridge (br-<id> for a
# network an older release made, whatever compose now says) to a file; this:
#  - drops new connections from every platform bridge to the host (DNS excepted);
#  - drops what one tenant sends to another on the tenants' shared bridge: only the platform's own
#    containers, which the engine proxy names in a members file beside the bridges file, pass to a
#    tenant, and a tenant starts no connection to one (EXC-683). Same-bridge frames reach iptables only with net.bridge.bridge-nf-call-iptables
#    on (br_netfilter), so without it the firewall is not ready: the fence would hold nothing;
#  - drops forwarded traffic from the tenant bridges to 169.254.0.0/16, the
#    private ranges and their IPv6 equivalents, except the platform networks'
#    own subnets and DNS to the host's resolvers, first in DOCKER-USER, before
#    Docker's accept rules;
#  - guards project bridges (exnet<hash>, named by provisioning, EXC-687) by a
#    wildcard the kernel matches on names, so a bridge made later is covered from
#    its first packet: nothing here has to learn of it. Their forwarded traffic
#    drops to the same ranges and APP_EGRESS_EXTRA_DENY_CIDRS; a project's own
#    bridge passes, and the firewall drops one project's to another's;
#  - hooks the tenant and project chains on FORWARD as well as DOCKER-USER: Docker keeps
#    DOCKER-USER first across its own restart, and FORWARD needs nothing of Docker's when a
#    flushed ruleset (restarting nftables.service) takes its chains away;
#  - holds function runtimes' bridges (exnetz<hash>, under the project wildcard, EXC-965) to the TCP ports
#    of their allowlists, as the engine proxy writes them in a functions file beside the bridges file; a
#    function bridge with no line there reaches no port off the host, so a rule not yet in fails closed;
#  - lets through only replies of an established connection, so one opened while the rules
#    were gone stops when they return;
#  - re-checks every INTERVAL seconds and puts back whatever was removed, staying up and
#    unhealthy while it cannot. Jumps go in first, to closed chains.
# It fails loudly, never guessing an interface: a network it cannot name, a
# bridge not on this host, or a Docker without DOCKER-USER stops it, and
# `host-firewall.sh check` (the health check) fails until every rule is in place.
#
# Runs in the host's network namespace with NET_ADMIN. provisioning and the edge
# start only once it is healthy; off on purpose (HOST_FIREWALL=off, or rootless
# Podman, whose bridges live in the user's own namespace) it is healthy with no rule.
set -eu

# The host's own network tables, for the services that have none of their own (EXC-1217): the log
# forwarder refuses the host's addresses, and host monitoring counts its traffic. Newer kernels refuse to
# mount an entry under /proc/1/net, so this container, in the host's network namespace, copies them
# into a volume, at start and on every tick below.
HOST_NET_DIR=${HOST_NET_DIR:-}
HOST_NET_PROC=${HOST_NET_PROC:-/proc/net}
TICK=${HOST_FIREWALL_TICK:-1}
copy_host_tables() {
  [ -n "$HOST_NET_DIR" ] || return 0
  for table in dev fib_trie if_inet6; do
    # A host without IPv6 has no if_inet6: an empty table, so that its reader starts.
    source="$HOST_NET_PROC/$table"
    [ "$table" != if_inet6 ] || [ -e "$source" ] || source=/dev/null
    # Written beside and renamed: a reader never sees half a table.
    if (umask 022; cat "$source" >"$HOST_NET_DIR/.$table") 2>/dev/null; then
      mv -f "$HOST_NET_DIR/.$table" "$HOST_NET_DIR/$table"
    else
      rm -f "$HOST_NET_DIR/.$table"
      echo "host-firewall: cannot read $HOST_NET_PROC/$table; its last copy stays" >&2
    fi
  done
}
[ "${1:-}" = check ] || copy_host_tables

if [ "${HOST_FIREWALL:-}" = off ] || [ "${ENGINE_SOCKET_UID:-}" = 0 ]; then
  [ "${1:-}" = check ] && exit 0
  echo "host-firewall: off (HOST_FIREWALL=off or rootless Podman): no rule set, the host is guarded elsewhere"
  [ "${HOST_FIREWALL_ONCE:-}" = 1 ] && exit 0
  trap 'exit 0' TERM INT
  while :; do
    sleep "$TICK" &
    wait $! || true
    copy_host_tables
  done
fi

HOST_CHAIN=EXCALIBASE-HOST
TENANT_CHAIN=EXCALIBASE-TENANT
APP_CHAIN=EXCALIBASE-APP
LOGS_CHAIN=EXCALIBASE-LOGS
FN_CHAIN=EXCALIBASE-FN
# EXC-905: the network of the logs' way out to an S3 bucket, present only with the hostlogs-s3 profile. Its
# containers may forward to the bucket's public address and port alone, and to DNS; absent, nothing is guarded.
LOGS_NETWORK=${HOST_FIREWALL_LOGS_NETWORK:-}
LOGS_ENDPOINT=${HOST_FIREWALL_LOGS_ENDPOINT:-}
# The wildcard on project bridges, and the network whose published web ports apps may reach.
PROJECT_BRIDGES=${HOST_FIREWALL_PROJECT_BRIDGES:-}
# The wildcard on function runtimes' bridges, under the project one: on with it unless set to off, so an env that
# predates the setting still holds them to their ports.
case "${HOST_FIREWALL_FUNCTION_BRIDGES:-}" in
  off) FUNCTION_BRIDGES= ;;
  "") FUNCTION_BRIDGES=${PROJECT_BRIDGES:+${PROJECT_BRIDGES%+}z+} ;;
  *) FUNCTION_BRIDGES=$HOST_FIREWALL_FUNCTION_BRIDGES ;;
esac
# The host ports the edge publishes.
EDGE_PORTS=${HOST_FIREWALL_EDGE_PORTS:-80 443}
EDGE_NETWORK=${HOST_FIREWALL_EDGE_NETWORK:-}
NETWORKS=${HOST_FIREWALL_NETWORKS:?the platform networks to guard}
# Networks among them the tenants' bridge may not forward to (EXC-677, the registry's): guarded on INPUT,
# but their subnets get no pass ahead of the private-range drops.
CLOSED=${HOST_FIREWALL_CLOSED_NETWORKS:-}
TENANTS=${HOST_FIREWALL_TENANT_NETWORKS:?the tenant networks}
BRIDGES_FILE=${HOST_FIREWALL_BRIDGES_FILE:-/var/lib/excalibase-bridges/networks}
# The platform's containers on the tenant networks, as the engine proxy writes them beside the bridges file.
MEMBERS_FILE=${HOST_FIREWALL_MEMBERS_FILE:-$(dirname -- "$BRIDGES_FILE")/members}
FUNCTIONS_FILE=${HOST_FIREWALL_FUNCTIONS_FILE:-$(dirname -- "$BRIDGES_FILE")/functions}
SYSFS=${HOST_FIREWALL_SYSFS:-/sys/class/net}
# The host's resolv.conf Docker reads: tenants' lookups are forwarded to its resolvers.
RESOLV_CONF=${HOST_FIREWALL_RESOLV_CONF:-/etc/host-resolv.conf}
INTERVAL=${HOST_FIREWALL_INTERVAL:-30}
# How soon a pass that failed is tried again.
RETRY=${HOST_FIREWALL_RETRY:-3}
# How long the health check waits before its second look, well within its timeout in compose.yaml.
CHECK_AGAIN=${HOST_FIREWALL_CHECK_AGAIN:-5}
BRIDGE_NF=${HOST_FIREWALL_BRIDGE_NF:-/proc/sys/net/bridge}
# How long a first start waits for the engine proxy to name the bridges.
WAIT=${HOST_FIREWALL_WAIT:-120}
# As the Kubernetes policies deny, plus Azure's host endpoint (public, but answers
# its own VMs) and the protocol range holding Oracle's old metadata address.
DENY4="169.254.0.0/16 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 100.64.0.0/10 127.0.0.0/8 0.0.0.0/8 224.0.0.0/4 240.0.0.0/4 168.63.129.16/32 192.0.0.0/24"
# And the translation prefixes, which reach those IPv4 ranges through a NAT64 or 6to4 upstream.
DENY6="fe80::/10 fc00::/7 64:ff9b::/96 64:ff9b:1::/48 2002::/16 ff00::/8"

IFACES= TENANT_IFACES= LOGS_IFACES= OWN4= OWN6= EDGE4= EDGE6= DNS4= DNS6= EXTRA4= PLANNED= KNOWN4= KNOWN6=
SHARED4='' SHARED6='' MEMBERS4='' MEMBERS6='' FN_PORTS='' READ=''

say() { echo "host-firewall: $*"; }
err() { echo "host-firewall: ERROR: $*" >&2; return 1; }
words() { echo "$1" | tr ',' ' '; }
listed() { case " $2 " in *" $1 "*) return 0 ;; esac; return 1; }

# resolvers: DNS4 and DNS6, the resolv.conf's nameservers a container's lookup
# is forwarded to. Loopback ones Docker reaches from the host, and a zoned
# link-local one is not routable from a bridge: neither is let through.
resolvers() {
  DNS4= DNS6=
  [ -r "$RESOLV_CONF" ] || { err "no resolv.conf at $RESOLV_CONF (HOST_RESOLV_CONF)"; return 1; }
  for server in $(awk '$1 == "nameserver" { print $2 }' "$RESOLV_CONF"); do
    case $server in
      127.*|::1|*%*) ;;
      *:*) DNS6="$DNS6 $server/128" ;;
      *.*.*.*) DNS4="$DNS4 $server/32" ;;
    esac
  done
}

# extra_denied: EXTRA4, the operator's own ranges. Each becomes words of a
# rule, so anything but a CIDR stops the guard rather than reach iptables.
extra_denied() {
  EXTRA4=
  [ -n "$PROJECT_BRIDGES" ] || return 0
  for cidr in $(words "${APP_EGRESS_EXTRA_DENY_CIDRS:-}"); do
    case $cidr in
      *[!0-9a-fA-F:./]* | */*/* | /* | */) err "APP_EGRESS_EXTRA_DENY_CIDRS: $cidr is not a CIDR"; return 1 ;;
      *:*) err "APP_EGRESS_EXTRA_DENY_CIDRS: $cidr is IPv6, and the list is IPv4 alone, as provisioning reads it"; return 1 ;;
      *.*/*) EXTRA4="$EXTRA4 $cidr" ;;
      *) err "APP_EGRESS_EXTRA_DENY_CIDRS: $cidr is not a CIDR"; return 1 ;;
    esac
  done
}

# plan: read what to guard, or keep the last plan that could be read: a reload while the
# bridges file is away still puts back what was there.
plan() {
  kept="$IFACES|$TENANT_IFACES|$LOGS_IFACES|$OWN4|$OWN6|$EDGE4|$EDGE6|$DNS4|$DNS6|$EXTRA4|$SHARED4|$SHARED6|$MEMBERS4|$MEMBERS6|$FN_PORTS"
  if read_plan; then
    PLANNED=1
    return 0
  fi
  IFS='|' read -r IFACES TENANT_IFACES LOGS_IFACES OWN4 OWN6 EDGE4 EDGE6 DNS4 DNS6 EXTRA4 SHARED4 SHARED6 MEMBERS4 MEMBERS6 FN_PORTS <<KEPT
$kept
KEPT
  return 1
}

# read_plan: the bridges file into IFACES, TENANT_IFACES, OWN4, OWN6, EDGE4 and EDGE6, the resolvers and the deny list.
read_plan() {
  members_text=$(cat "$MEMBERS_FILE" 2>/dev/null || true)
  functions_text=$(cat "$FUNCTIONS_FILE" 2>/dev/null || true)
  READ="$members_text|$functions_text"
  IFACES= TENANT_IFACES= LOGS_IFACES= OWN4= OWN6= EDGE4= EDGE6=
  SHARED4='' SHARED6='' MEMBERS4='' MEMBERS6=''
  resolvers || return 1
  extra_denied || return 1
  [ -r "$BRIDGES_FILE" ] || { err "no bridges file $BRIDGES_FILE: the engine proxy has not named the bridges"; return 1; }
  for network in $(words "$CLOSED"); do
    listed "$network" "$(words "$NETWORKS")" || { err "closed network $network is not among the guarded networks $NETWORKS"; return 1; }
  done
  for network in $(words "$NETWORKS"); do
    line=$(grep "^$network " "$BRIDGES_FILE" || true)
    [ -n "$line" ] || { err "network $network is not resolved in $BRIDGES_FILE (see the engine proxy's log)"; return 1; }
    set -- $line
    if [ "$2" = absent ]; then
      if listed "$network" "$(words "$TENANTS")"; then err "tenant network $network does not exist"; return 1; fi
      continue
    fi
    [ $# = 3 ] && [ -e "$SYSFS/$2" ] || { err "bridge $2 of network $network is not on this host"; return 1; }
    IFACES="$IFACES $2"
    listed "$network" "$(words "$TENANTS")" && TENANT_IFACES="$TENANT_IFACES $2"
    [ -n "$LOGS_NETWORK" ] && [ "$network" = "$LOGS_NETWORK" ] && LOGS_IFACES="$LOGS_IFACES $2"
    listed "$network" "$(words "$CLOSED")" && continue
    for subnet in $(words "$3"); do
      case $subnet in *:*) OWN6="$OWN6 $subnet" ;; *) OWN4="$OWN4 $subnet" ;; esac
      if listed "$network" "$(words "$TENANTS")"; then
        case $subnet in *:*) SHARED6="$SHARED6 $subnet" ;; *) SHARED4="$SHARED4 $subnet" ;; esac
      fi
      if [ "$network" = "$EDGE_NETWORK" ]; then
        case $subnet in *:*) EDGE6="$EDGE6 $subnet" ;; *) EDGE4="$EDGE4 $subnet" ;; esac
      fi
    done
  done
  [ -n "$TENANT_IFACES" ] || { err "no tenant network among $NETWORKS"; return 1; }
  read_members || return 1
  read_functions || return 1
}

# functions_fenced: function bridges are held to ports; the jump to their chain is in the project bridges' chain.
functions_fenced() { [ -n "$PROJECT_BRIDGES" ] && [ -n "$FUNCTION_BRIDGES" ]; }

# read_functions: FN_PORTS, "<bridge>:<port>" for each port the engine proxy wrote for a function bridge. No file
# grants none, so every function bridge stays closed; a line that is not a function bridge and its ports is never
# guessed at.
read_functions() {
  FN_PORTS=''
  functions_fenced || return 0
  while read -r bridge ports extra; do
    [ -n "$bridge" ] || continue
    [ -z "$extra" ] || { err "functions file: more than a bridge and its ports on a line"; return 1; }
    case "$bridge" in
      *[!0-9a-z]*) err "functions file: $bridge is not an interface name"; return 1 ;;
      "${FUNCTION_BRIDGES%+}"?*) [ ${#bridge} -le 15 ] || { err "functions file: $bridge is longer than an interface name"; return 1; } ;;
      *) err "functions file: $bridge is not under $FUNCTION_BRIDGES"; return 1 ;;
    esac
    case "$ports" in
      "" | *[!0-9,]* | ,* | *, | *,,*) err "functions file: $bridge: '$ports' are not ports"; return 1 ;;
    esac
    for port in $(words "$ports"); do
      case $port in 0* | ??????*) err "functions file: $bridge: $port is not a port"; return 1 ;; esac
      [ "$port" -le 65535 ] || { err "functions file: $bridge: $port is not a port"; return 1; }
      FN_PORTS="$FN_PORTS $bridge:$port"
    done
  done <<FUNCTIONS
$functions_text
FUNCTIONS
}

# read_members: MEMBERS4 and MEMBERS6, the platform containers' addresses on the tenant networks. A file
# that is not there, or has anything but an address in it, is never guessed at: nothing passes.
read_members() {
  [ -r "$MEMBERS_FILE" ] || { err "no members file $MEMBERS_FILE: the engine proxy has not named the platform's containers"; return 1; }
  while read -r network address extra; do
    [ -n "$network" ] || continue
    listed "$network" "$(words "$TENANTS")" || continue
    [ -z "$extra" ] || { err "members file: more than an address on a line"; return 1; }
    case "$address" in
      "" | *[!0-9a-fA-F:.]*) err "members file: $address is not an address"; return 1 ;;
      *:*) MEMBERS6="$MEMBERS6 $address/128" ;;
      *[!0-9.]*) err "members file: $address is not an address"; return 1 ;;
      *.*.*.*) MEMBERS4="$MEMBERS4 $address/32" ;;
      *) err "members file: $address is not an address"; return 1 ;;
    esac
  done <<MEMBERS
$members_text
MEMBERS
}

# bridge_filtering: the kernel hands frames between two containers of one bridge to iptables only while
# br_netfilter is on for the family. Without it the tenant fence holds nothing, so say not ready; the rest of the
# rules are still put in. IPv6 is asked for wherever the host filters it: a container has a link-local address
# on an IPv4-only network too, and Postgres listens on it.
bridge_filtering() {
  setting=bridge-nf-call-iptables
  [ -z "$IPT6$SHARED6" ] || setting="$setting bridge-nf-call-ip6tables"
  for name in $setting; do
    [ "$(cat "$BRIDGE_NF/$name" 2>/dev/null || echo off)" = 1 ] && continue
    err "net.bridge.$name is not 1, so traffic between tenants of one bridge never meets the firewall: load br_netfilter and set it to 1 (docs/deployment/docker-local.md, tenant databases); the fence cannot hold without it"
    return 1
  done
}

# backend <iptables|ip6tables>: the one holding Docker's DOCKER-USER chain.
backend() {
  for candidate in "$1-nft" "$1-legacy"; do
    if command -v "$candidate" >/dev/null 2>&1 && "$candidate" -w -S DOCKER-USER >/dev/null 2>&1; then
      echo "$candidate"
      return 0
    fi
  done
  return 1
}

# any_backend <iptables|ip6tables> <known>: one that works at all, the one last used first.
any_backend() {
  for candidate in "$2" "$1-nft" "$1-legacy"; do
    if [ -n "$candidate" ] && command -v "$candidate" >/dev/null 2>&1 && "$candidate" -w -S INPUT >/dev/null 2>&1; then
      echo "$candidate"
      return 0
    fi
  done
  return 1
}

# backends: IPT4, and IPT6 unless the host has no IPv6 filter at all. Without DOCKER-USER
# they still name what the hooks of our own go in; the failure says why.
backends() {
  IPT4=$(backend iptables) || {
    IPT4=$(any_backend iptables "$KNOWN4") || IPT4=
    IPT6=$(any_backend ip6tables "$KNOWN6") || IPT6=
    err "Docker's DOCKER-USER chain is in neither iptables backend (an engine on its nftables firewall backend, or a flushed ruleset?): if it is the former, run init.sh --no-host-firewall and guard the host yourself"
    return 1
  }
  if ! IPT6=$(backend ip6tables); then
    IPT6=$(any_backend ip6tables "$KNOWN6") || IPT6=
    if [ -n "$OWN6" ]; then
      err "the platform networks have IPv6 subnets ($OWN6) but ip6tables has no DOCKER-USER chain"
      return 1
    fi
  fi
}

# replies <chain>: what answers a connection from outside passes. The container's own side
# of a connection does not: one opened while the rules were gone meets them when they return.
replies() {
  echo "$1 -m conntrack --ctstate ESTABLISHED --ctdir REPLY -j RETURN"
  echo "$1 -m conntrack --ctstate RELATED -j RETURN"
}

# host_rules <family>: the host chain's rules, one per line.
host_rules() {
  replies "$HOST_CHAIN"
  if [ "$1" = 6 ]; then
    # ICMPv6 carries neighbour discovery: without it IPv6 over the bridge stops.
    # No narrower type match: iptables-nft 1.8.10 cannot -C one, so it could not be verified.
    echo "$HOST_CHAIN -p icmpv6 -j RETURN"
  fi
  echo "$HOST_CHAIN -p udp --dport 53 -j RETURN"
  echo "$HOST_CHAIN -p tcp --dport 53 -j RETURN"
  # Docker before 29 serves a call to a published port from another bridge by docker-proxy, on INPUT.
  if [ -n "$PROJECT_BRIDGES" ] && { [ "$1" = 6 ] && [ -n "$EDGE6" ] || [ "$1" != 6 ] && [ -n "$EDGE4" ]; }; then
    for port in $EDGE_PORTS; do echo "$HOST_CHAIN -i $PROJECT_BRIDGES -p tcp --dport $port -j RETURN"; done
  fi
  echo "$HOST_CHAIN -j DROP"
}

# tenant_rules <family>: the tenants' own bridge passes only to and from the platform's containers
# (EXC-683); one tenant database reaching another drops. The platform's other subnets pass, then DNS to
# the host's resolvers (the engine forwards lookups from the container), then metadata and private ranges drop.
tenant_rules() {
  if [ "$1" = 6 ]; then own=$OWN6 deny=$DENY6 dns=$DNS6 shared=$SHARED6 members=$MEMBERS6
  else own=$OWN4 deny=$DENY4 dns=$DNS4 shared=$SHARED4 members=$MEMBERS4; fi
  replies "$TENANT_CHAIN"
  # Neighbour discovery between two containers of a bridge is link-local multicast, which the deny list would drop.
  [ "$1" != 6 ] || [ -z "$shared" ] || echo "$TENANT_CHAIN -d ff02::/16 -j RETURN"
  for subnet in $shared; do
    for member in $members; do
      echo "$TENANT_CHAIN -s $member -d $subnet -j RETURN"
      # A tenant's neighbour advertisement answers a member's solicitation, which conntrack does not track.
      [ "$1" != 6 ] || echo "$TENANT_CHAIN -s $subnet -d $member -p icmpv6 -j RETURN"
    done
    echo "$TENANT_CHAIN -d $subnet -j DROP"
  done
  for subnet in $own; do
    listed "$subnet" "$shared" || echo "$TENANT_CHAIN -d $subnet -j RETURN"
  done
  for server in $dns; do
    echo "$TENANT_CHAIN -d $server -p udp --dport 53 -j RETURN"
    echo "$TENANT_CHAIN -d $server -p tcp --dport 53 -j RETURN"
  done
  for range in $deny; do echo "$TENANT_CHAIN -d $range -j DROP"; done
}

# logs_port: the port of the bucket's endpoint (https 443, http 80 unless it names one).
logs_port() {
  case $LOGS_ENDPOINT in
    *://*:[0-9]*) echo "${LOGS_ENDPOINT##*:}" ;;
    http://*) echo 80 ;;
    *) echo 443 ;;
  esac
}

# logs_rules <family>: what the logs' way out may forward to: DNS to the host's resolvers, then
# the bucket's port on a public address; metadata, private and LAN ranges drop.
logs_rules() {
  if [ "$1" = 6 ]; then deny=$DENY6 dns=$DNS6; else deny=$DENY4 dns=$DNS4; fi
  replies "$LOGS_CHAIN"
  for server in $dns; do
    echo "$LOGS_CHAIN -d $server -p udp --dport 53 -j RETURN"
    echo "$LOGS_CHAIN -d $server -p tcp --dport 53 -j RETURN"
  done
  for range in $deny; do echo "$LOGS_CHAIN -d $range -j DROP"; done
  echo "$LOGS_CHAIN -p tcp --dport $(logs_port) -j RETURN"
  echo "$LOGS_CHAIN -j DROP"
}

# app_rules <family>: what a project bridge may forward to. Its own bridge passes; any
# other project's bridge drops here, by our rule rather than Docker's isolation chains, which
# a flushed ruleset removes, and a published port, which Docker lets cross bridges, drops too. The deny
# list reads the address the app asked for, so it also holds through a published port.
# What the edge publishes on 80 and 443 stays reachable, as from anywhere on the internet:
# an app calling a public hostname on this host; any other published port drops as private.
app_rules() {
  extra=
  if [ "$1" = 6 ]; then deny=$DENY6 dns=$DNS6 edge=$EDGE6; else deny=$DENY4 dns=$DNS4 extra=$EXTRA4 edge=$EDGE4; fi
  replies "$APP_CHAIN"
  echo "$APP_CHAIN -o $PROJECT_BRIDGES -m conntrack --ctstate DNAT -j DROP"
  # Same-bridge traffic reaches FORWARD only once br_netfilter is loaded, and naming physdev would load it
  # (breaking other bridges on the host), so the pass is written only while it is there; every pass re-reads this.
  [ ! -e "$BRIDGE_NF" ] || echo "$APP_CHAIN -o $PROJECT_BRIDGES -m physdev --physdev-is-bridged -j RETURN"
  echo "$APP_CHAIN -o $PROJECT_BRIDGES -j DROP"
  for cidr in $extra; do echo "$APP_CHAIN -m conntrack --ctorigdst $cidr -j DROP"; done
  for server in $dns; do
    echo "$APP_CHAIN -d $server -p udp --dport 53 -j RETURN"
    echo "$APP_CHAIN -d $server -p tcp --dport 53 -j RETURN"
  done
  for subnet in $edge; do
    echo "$APP_CHAIN -d $subnet -p tcp --dport 80 -m conntrack --ctstate DNAT -j RETURN"
    echo "$APP_CHAIN -d $subnet -p tcp --dport 443 -m conntrack --ctstate DNAT -j RETURN"
  done
  for range in $deny; do echo "$APP_CHAIN -d $range -j DROP"; done
  # Last: what is left is the public internet, where a function bridge goes only to its ports.
  ! functions_fenced || echo "$APP_CHAIN -i $FUNCTION_BRIDGES -j $FN_CHAIN"
}

# fn_rules: each function bridge's TCP ports, and nothing else for any function bridge.
fn_rules() {
  for grant in $FN_PORTS; do echo "$FN_CHAIN -i ${grant%%:*} -p tcp --dport ${grant##*:} -j RETURN"; done
  echo "$FN_CHAIN -j DROP"
}

# has_user_chain <ipt>: Docker's chain is there.
has_user_chain() { "$1" -w -S DOCKER-USER >/dev/null 2>&1; }

# jumps <ipt>: "<chain> -i <bridge> -j <our chain>", one per guarded bridge, and the project bridges' wildcard.
jumps() {
  for iface in $IFACES; do echo "INPUT -i $iface -j $HOST_CHAIN"; done
  [ -z "$PROJECT_BRIDGES" ] || echo "INPUT -i $PROJECT_BRIDGES -j $HOST_CHAIN"
  for chain in FORWARD DOCKER-USER; do
    [ "$chain" = FORWARD ] || has_user_chain "$1" || continue
    for iface in $TENANT_IFACES; do echo "$chain -i $iface -j $TENANT_CHAIN"; done
    for iface in $LOGS_IFACES; do echo "$chain -i $iface -j $LOGS_CHAIN"; done
    [ -z "$PROJECT_BRIDGES" ] || echo "$chain -i $PROJECT_BRIDGES -j $APP_CHAIN"
  done
}

# chain_holds <ipt> <chain> <rules>: exactly these rules are there, so it need not be closed to refill.
chain_holds() {
  listed=$("$1" -w -S "$2" 2>/dev/null) || return 1
  [ "$(echo "$listed" | grep -c '^-A ' || true)" = "$(echo "$3" | grep -c .)" ] || return 1
  echo "$3" | while read -r rule; do
    case "$rule" in
      # iptables-nft 1.8.10 can answer no to -C here with the rule in place: read the listing instead.
      *" -p icmpv6 -j RETURN")
        # shellcheck disable=SC2295
        echo "$listed" | grep -qE -- "^-A ${rule% -p icmpv6 -j RETURN} -p (ipv6-icmp|icmpv6|58) -j RETURN\$" || exit 1 ;;
      *)
        # shellcheck disable=SC2086
        "$1" -w -C $rule 2>/dev/null || exit 1 ;;
    esac
  done
}

# fill <ipt> <chain> <rules>: the chain holds exactly these rules. It is closed for as long
# as it is being filled, from before the first rule goes, and stays closed if iptables refuses
# one: a jump to a half-filled chain would let through whatever the missing DROPs were for.
fill() {
  chain_holds "$@" && return 0
  "$1" -w -I "$2" 1 -j DROP || return 1
  stale=$("$1" -w -S "$2" | grep -c '^-A ')
  while [ "$stale" -gt 1 ]; do
    "$1" -w -D "$2" 2 || return 1
    stale=$((stale - 1))
  done
  echo "$3" | while read -r rule; do
    # shellcheck disable=SC2086
    "$1" -w -A $rule || exit 1
  done || return 1
  "$1" -w -D "$2" 1
}

# swap <ipt> <chain> <rules>: the chain holds exactly these rules, replaced in one transaction, so nothing that
# passes is dropped while a member comes or goes. The chain exists (closed made it); a refusal changes nothing.
swap() {
  chain_holds "$@" && return 0
  { echo "*filter"; echo ":$2 - [0:0]"; echo "$3" | sed 's/^/-A /'; echo "COMMIT"; } | "$1-restore" -w --noflush
}

# closed <ipt> <chain>: a chain that did not exist exists, dropping everything.
closed() {
  if "$1" -w -N "$2" 2>/dev/null; then "$1" -w -A "$2" -j DROP; fi
}

# leading <ipt> <chain>: the rules on top that accept nothing: ours, and Docker's jump to its user chain.
leading() {
  "$1" -w -S "$2" | sed -n 's/^-A //p' | awk -v forward="FORWARD -j DOCKER-USER" \
    -v ours=" -j ($HOST_CHAIN|$TENANT_CHAIN|$APP_CHAIN|$LOGS_CHAIN)\$" '$0 != forward && $0 !~ ours { exit } { print }'
}

# placed <ipt> <chain> <rule> <leading rules>: nothing can accept the bridge's traffic before the rule
# sees it. FORWARD has a second way: Docker's jump on top, to a user chain holding it first.
placed() {
  if [ "$2" = FORWARD ] && echo "$4" | grep -qxF "FORWARD -j DOCKER-USER"; then
    # shellcheck disable=SC2086
    "$1" -w -C FORWARD $3 2>/dev/null
    return
  fi
  echo "$4" | grep -qxF -- "$2 $3"
}

# place <ipt> <jumps>: every jump in place, moved up if something got above it; others of ours go.
place() {
  for chain in INPUT FORWARD DOCKER-USER; do
    held=$("$1" -w -S "$chain" 2>/dev/null) || continue
    echo "$held" | grep -E "^-A $chain -i [^ ]+ -j ($HOST_CHAIN|$TENANT_CHAIN|$APP_CHAIN|$LOGS_CHAIN)\$" | cut -c4- | while read -r jump; do
      # shellcheck disable=SC2086
      echo "$2" | grep -qxF -- "$jump" || "$1" -w -D $jump || exit 1
    done || return 1
  done
  echo "$2" | while read -r chain rule; do
    [ -n "$chain" ] || continue
    placed "$1" "$chain" "$rule" "$(leading "$1" "$chain")" && continue
    # shellcheck disable=SC2086
    "$1" -w -D "$chain" $rule 2>/dev/null || true
    # shellcheck disable=SC2086
    "$1" -w -I "$chain" 1 $rule || exit 1
  done
}

# apply <ipt> <family>: closed chains, the jumps to them, and then what they hold, so a
# failure at any step leaves every bridge guarded by a chain dropping everything.
apply() {
  ipt=$1
  closed "$ipt" "$HOST_CHAIN" || return 1
  closed "$ipt" "$TENANT_CHAIN" || return 1
  [ -z "$PROJECT_BRIDGES" ] || closed "$ipt" "$APP_CHAIN" || return 1
  ! functions_fenced || closed "$ipt" "$FN_CHAIN" || return 1
  [ -z "$LOGS_NETWORK" ] || closed "$ipt" "$LOGS_CHAIN" || return 1
  place "$ipt" "$(jumps "$ipt")" || return 1
  fill "$ipt" "$HOST_CHAIN" "$(host_rules "$2")" || return 1
  swap "$ipt" "$TENANT_CHAIN" "$(tenant_rules "$2")" || return 1
  [ -z "$PROJECT_BRIDGES" ] || fill "$ipt" "$APP_CHAIN" "$(app_rules "$2")" || return 1
  ! functions_fenced || swap "$ipt" "$FN_CHAIN" "$(fn_rules)" || return 1
  [ -z "$LOGS_NETWORK" ] || fill "$ipt" "$LOGS_CHAIN" "$(logs_rules "$2")" || return 1
}

# hooks_only <ipt>: with nothing read yet, the project bridges' wildcard to closed chains; chains that exist keep their rules.
hooks_only() {
  [ -n "$PROJECT_BRIDGES" ] || return 0
  closed "$1" "$HOST_CHAIN" || return 1
  closed "$1" "$APP_CHAIN" || return 1
  { echo "INPUT -i $PROJECT_BRIDGES -j $HOST_CHAIN"; echo "FORWARD -i $PROJECT_BRIDGES -j $APP_CHAIN"
    has_user_chain "$1" && echo "DOCKER-USER -i $PROJECT_BRIDGES -j $APP_CHAIN"; } | while read -r chain rule; do
    # shellcheck disable=SC2086
    "$1" -w -C "$chain" $rule 2>/dev/null || "$1" -w -I "$chain" 1 $rule || exit 1
  done
}

# verify <ipt> <family>: every rule is there, each jump before anything that could accept, and Docker
# still sends forwarded traffic to DOCKER-USER (IPv6 goes without, where the engine has no such chain).
verify() {
  if has_user_chain "$1"; then
    "$1" -w -C FORWARD -j DOCKER-USER 2>/dev/null || { err "$1: FORWARD does not jump to DOCKER-USER"; return 1; }
  fi
  for chain_rules in "$HOST_CHAIN:$(host_rules "$2")" "$TENANT_CHAIN:$(tenant_rules "$2")"; do
    chain_holds "$1" "${chain_rules%%:*}" "${chain_rules#*:}" || { err "$1: ${chain_rules%%:*} is not as written"; return 1; }
  done
  if [ -n "$PROJECT_BRIDGES" ]; then
    chain_holds "$1" "$APP_CHAIN" "$(app_rules "$2")" || { err "$1: $APP_CHAIN is not as written"; return 1; }
  fi
  if functions_fenced; then
    chain_holds "$1" "$FN_CHAIN" "$(fn_rules)" || { err "$1: $FN_CHAIN is not as written"; return 1; }
  fi
  if [ -n "$LOGS_NETWORK" ]; then
    chain_holds "$1" "$LOGS_CHAIN" "$(logs_rules "$2")" || { err "$1: $LOGS_CHAIN is not as written"; return 1; }
  fi
  jumps "$1" | while read -r chain rule; do
    placed "$1" "$chain" "$rule" "$(leading "$1" "$chain")" || { err "$1: $chain $rule is missing, or below a rule that accepts"; exit 1; }
  done
}

families() {
  echo "$IPT4 4"
  [ -z "$IPT6" ] || echo "$IPT6 6"
}

# guard: everything that can go in, whatever else failed, and fails if anything did not.
guard() {
  ok=1
  plan || ok=
  backends || ok=
  bridge_filtering || ok=
  if [ -z "$IPT4" ]; then
    err "no iptables backend works here"
    return 1
  fi
  families | while read -r ipt family; do
    if [ -n "$PLANNED" ]; then apply "$ipt" "$family" || exit 1; else hooks_only "$ipt" || exit 1; fi
  done || ok=
  KNOWN4=$IPT4 KNOWN6=$IPT6
  [ -n "$ok" ]
}

check() {
  plan && backends && bridge_filtering || return 1
  families | while read -r ipt family; do verify "$ipt" "$family" || exit 1; done
}

if [ "${1:-}" = check ]; then
  # The files change with every database that comes or goes, and the rules follow them moments later. A look in
  # between is not a hole: it looks once more, and says unhealthy only of rules that stay behind.
  if check >/dev/null 2>&1; then exit 0; fi
  sleep "$CHECK_AGAIN"
  check
  exit
fi

# In place from the start: a restart with nothing to read yet must not leave project bridges open.
guard >/dev/null 2>&1 || true

waited=0
until (plan >/dev/null 2>&1); do
  if [ "$waited" -ge "$WAIT" ]; then
    plan || exit 1
  fi
  sleep 2
  waited=$((waited + 2))
done
guard || { err "the rules are not in place"; exit 1; }
check || { err "the rules did not hold"; exit 1; }
say "new connections from$IFACES${PROJECT_BRIDGES:+ $PROJECT_BRIDGES} to this host are dropped (DNS excepted); from$TENANT_IFACES${PROJECT_BRIDGES:+ $PROJECT_BRIDGES}, metadata and private ranges are dropped too"
if [ -z "$IPT6" ]; then say "no IPv6 filter here; IPv4 guarded only"
elif ! has_user_chain "$IPT6"; then say "no IPv6 DOCKER-USER chain here; IPv6 guarded through FORWARD alone"; fi
[ "${HOST_FIREWALL_ONCE:-}" = 1 ] && exit 0

trap 'exit 0' TERM INT
# A project's watcher starts at any time, and until the members file names it nothing passes to its database; a
# function runtime too, and until the functions file names it it reaches no port: look at those files every TICK
# seconds, and at everything else every INTERVAL.
# seen is what the rules in place were written from: the files as the pass read them, not as they were when it began.
# They change under a running pass, and one back as it was by the next look would otherwise leave the wrong rules
# in place until INTERVAL: the platform shut out, or an address no longer its own let through.
waited=0 failures=0
seen=$READ
while :; do
  sleep "$TICK" &
  wait $! || true
  waited=$((waited + TICK))
  copy_host_tables
  now="$(cat "$MEMBERS_FILE" 2>/dev/null || true)|$(cat "$FUNCTIONS_FILE" 2>/dev/null || true)"
  [ "$now" != "$seen" ] || [ "$waited" -ge "$INTERVAL" ] || { [ "$failures" -gt 0 ] && [ "$waited" -ge "$RETRY" ]; } || continue
  waited=0
  # One failure in ten is said, or a lasting one would fill the log.
  if [ $((failures % 10)) = 0 ]; then exec 3>&2; else exec 3>/dev/null; fi
  # A rule removed (a firewall reload) or a network re-created: rebuild. What cannot be
  # read or written leaves the rest in place and the health check failing, and it tries
  # again: this process is what puts the rules back, so nothing here may end it.
  if check >/dev/null 2>&1; then
    failures=0
  elif guard 2>&3 && check 2>&3; then
    failures=0
    say "rules restored for$IFACES; the platform on the tenants' bridge:$MEMBERS4$MEMBERS6"
  else
    err "the rules are not in place" 2>&3 || true
    failures=$((failures + 1))
  fi
  seen=$READ
  # A first failure is most often the files changing under it: at once again, then every RETRY.
  [ "$failures" != 1 ] || seen=
done
