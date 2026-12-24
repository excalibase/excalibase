#!/usr/bin/env sh
# EXC-683: host-firewall.sh against recording iptables, a bridges file as the
# engine proxy writes it, and a fake /sys/class/net.
#
#   sh deploy/single-host/tests/host-firewall.sh
set -eu

DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
WORK=$(mktemp -d)
guard_pid=
trap '[ -z "$guard_pid" ] || kill "$guard_pid" 2>/dev/null || true; rm -rf "$WORK"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

# A fake iptables keeping its rules in a file per family. "absent" answers no
# DOCKER-USER chain, as on a host whose engine is not on this backend.
fake() {
  cat >"$WORK/bin/$1" <<EOF
#!/bin/sh
rules="$WORK/$2.rules"
touch "\$rules"
echo "\$*" >>"$WORK/$2.calls"
[ ! -r "$WORK/hook" ] || . "$WORK/hook"
[ "${3:-}" = broken ] && exit 4
shift # -w
op=\$1; shift
# Refuses a rule as iptables refuses a bad address, once it has parsed the call.
if [ "\$op" = -A ] && [ -r "$WORK/refuse" ] && echo "\$*" | grep -qF -- "\$(cat "$WORK/refuse")"; then exit 2; fi
# iptables-nft 1.8.10 answers no to -C on a -p icmpv6 rule that is there, once enough of a chain is written.
if [ "\$op" = -C ] && [ -e "$WORK/blind-icmpv6" ] && echo "\$*" | grep -qF -- '-p icmpv6'; then exit 1; fi
if [ "${3:-}" = absent ] && [ "\$op" = -S ] && [ "\$1" = DOCKER-USER ]; then exit 1; fi
case \$op in
  -C) grep -qxF -- "\$*" "\$rules" ;;
  -A) echo "\$*" >>"\$rules" ;;
  -I) chain=\$1; shift 2; { echo "\$chain \$*"; cat "\$rules"; } >"\$rules.n"; mv "\$rules.n" "\$rules" ;;
  -D)
    case "\$*" in
      *" "[0-9]|*" "[0-9][0-9]) chain=\${*% *}; n=\${*##* }; awk -v chain="\$chain " -v n="\$n" 'index(\$0, chain) == 1 && ++seen == n { next } { print }' "\$rules" >"\$rules.n" ;;
      *) awk -v rule="\$*" '!done && \$0 == rule { done = 1; next } { print }' "\$rules" >"\$rules.n" ;;
    esac
    mv "\$rules.n" "\$rules" ;;
  -F) grep -v "^\$1 " "\$rules" >"\$rules.n" || true; mv "\$rules.n" "\$rules" ;;
  -S) echo "-N \$1"; grep "^\$1 " "\$rules" | sed 's/^/-A /' || true ;;
  -N) if grep -qxF -- "\$1" "$WORK/$2.chains" 2>/dev/null; then exit 1; fi; echo "\$1" >>"$WORK/$2.chains" ;;
esac
EOF
  chmod +x "$WORK/bin/$1"
  # iptables-restore --noflush: a chain declared is emptied and refilled in one step, or, refused, left as it was.
  cat >"$WORK/bin/$1-restore" <<EOF
#!/bin/sh
rules="$WORK/$2.rules"
echo "restore \$*" >>"$WORK/$2.calls"
input=\$(cat)
[ ! -r "$WORK/restore-hook" ] || . "$WORK/restore-hook"
if [ -r "$WORK/refuse" ] && echo "\$input" | grep -qF -- "\$(cat "$WORK/refuse")"; then exit 2; fi
chain=\$(echo "\$input" | sed -n 's/^:\([^ ]*\) .*/\1/p')
grep -v "^\$chain " "\$rules" >"\$rules.n" || true
echo "\$input" | sed -n 's/^-A //p' >>"\$rules.n"
mv "\$rules.n" "\$rules"
EOF
  chmod +x "$WORK/bin/$1-restore"
}

reset() {
  rm -rf "$WORK/brnf" "$WORK/bin" "$WORK/sys" "$WORK"/*.rules "$WORK"/*.calls "$WORK"/*.chains "$WORK/refuse" "$WORK/blind-icmpv6" "$WORK/hook" "$WORK/restore-hook"
  mkdir -p "$WORK/brnf" "$WORK/bin" "$WORK/sys/br-3f1c9a2b7d4e" "$WORK/sys/br-aa11bb22cc33" "$WORK/sys/br-77aa88bb99cc"
  # br_netfilter on: frames between two containers of one bridge reach iptables.
  echo 1 >"$WORK/brnf/bridge-nf-call-iptables"
  echo 1 >"$WORK/brnf/bridge-nf-call-ip6tables"
  # What the engine proxy names: the platform's own containers on the tenants' bridge, one address a line.
  printf 'excalibase-tenants 172.19.0.5\nexcalibase-tenants 172.19.0.6\nexcalibase-tenants fd00:19::5\nexcalibase-platform 172.20.0.9\n' >"$WORK/members"
  fake iptables-nft v4
  fake ip6tables-nft v6
  # Docker installs FORWARD -> DOCKER-USER; the guard checks it is still there.
  # A host rule accepting all input and Docker's own DOCKER-USER return come before ours.
  printf 'FORWARD -j DOCKER-USER\nINPUT -j ACCEPT\nDOCKER-USER -j RETURN\n' >"$WORK/v4.rules"
  cp "$WORK/v4.rules" "$WORK/v6.rules"
  # v1.6 networks keep their br-<id> names; drains is off (its profile).
  cat >"$WORK/bridges" <<EOF
excalibase-tenants br-3f1c9a2b7d4e 172.19.0.0/16,fd00:19::/64
excalibase-platform br-aa11bb22cc33 172.20.0.0/16
excalibase-edge br-77aa88bb99cc 10.203.250.0/28
excalibase-drains absent
EOF
  # The resolvers Docker forwards to: the stub on loopback and a zoned link-local are never forwarded.
  printf '# generated\nnameserver 127.0.0.53\nnameserver 192.168.1.1\nnameserver 2001:db8::53\nnameserver fe80::1%%eth0\noptions edns0\n' >"$WORK/resolv.conf"
}

run() {
  HOST_FIREWALL_CHECK_AGAIN=${HOST_FIREWALL_CHECK_AGAIN:-0} PATH="$WORK/bin:$PATH" HOST_FIREWALL_ONCE=1 HOST_FIREWALL_WAIT=0 HOST_FIREWALL_SYSFS="$WORK/sys" HOST_FIREWALL_BRIDGE_NF="$WORK/brnf" \
    HOST_FIREWALL_BRIDGES_FILE="$WORK/bridges" HOST_FIREWALL_MEMBERS_FILE="$WORK/members" HOST_FIREWALL_RESOLV_CONF="$WORK/resolv.conf" \
    HOST_FIREWALL_NETWORKS=excalibase-tenants,excalibase-platform,excalibase-edge,excalibase-drains \
    HOST_FIREWALL_TENANT_NETWORKS=excalibase-tenants sh "$DIR/../host-firewall.sh" "$@" >"$WORK/out" 2>&1
}

# Waits until it is gone: one still writing would put old rules over the next step's.
guard_stop() { kill "$guard_pid"; wait "$guard_pid" 2>/dev/null || true; }
has() { grep -qxF -- "$2" "$WORK/$1.rules" || fail "$1 lacks: $2
$(cat "$WORK/$1.rules")"; }
lacks() { ! grep -qxF -- "$2" "$WORK/$1.rules" || fail "$1 has: $2"; }

# 1. Every resolved bridge, by its real (br-<id>) name, is guarded on INPUT.
reset
run || fail "a first run failed: $(cat "$WORK/out")"
for family in v4 v6; do
  for iface in br-3f1c9a2b7d4e br-aa11bb22cc33 br-77aa88bb99cc; do
    has $family "INPUT -i $iface -j EXCALIBASE-HOST"
  done
  has $family "EXCALIBASE-HOST -m conntrack --ctstate ESTABLISHED --ctdir REPLY -j RETURN"
  has $family "EXCALIBASE-HOST -p udp --dport 53 -j RETURN"
  has $family "EXCALIBASE-HOST -j DROP"
  lacks $family "INPUT -i exb-+ -j EXCALIBASE-HOST"
done
before() { [ "$(grep -nxF -- "$2" "$WORK/$1.rules" | head -1 | cut -d: -f1)" -lt "$(grep -nxF -- "$3" "$WORK/$1.rules" | head -1 | cut -d: -f1)" ] || fail "$1: '$2' is not before '$3'"; }
before v4 "INPUT -i br-3f1c9a2b7d4e -j EXCALIBASE-HOST" "INPUT -j ACCEPT"
before v4 "DOCKER-USER -i br-3f1c9a2b7d4e -j EXCALIBASE-TENANT" "DOCKER-USER -j RETURN"
# IPv6 neighbour discovery to the host keeps working.
has v6 "EXCALIBASE-HOST -p icmpv6 -j RETURN"
lacks v4 "EXCALIBASE-HOST -p icmpv6 -j RETURN"

# 2. Forwarded traffic from the tenant bridge alone: no metadata, no private
#    ranges, except the platform networks' own subnets; first in DOCKER-USER.
has v4 "DOCKER-USER -i br-3f1c9a2b7d4e -j EXCALIBASE-TENANT"
has v6 "DOCKER-USER -i br-3f1c9a2b7d4e -j EXCALIBASE-TENANT"
lacks v4 "DOCKER-USER -i br-aa11bb22cc33 -j EXCALIBASE-TENANT"
tenant4=$(grep '^EXCALIBASE-TENANT' "$WORK/v4.rules")
expected4="EXCALIBASE-TENANT -m conntrack --ctstate ESTABLISHED --ctdir REPLY -j RETURN
EXCALIBASE-TENANT -m conntrack --ctstate RELATED -j RETURN
EXCALIBASE-TENANT -s 172.19.0.5/32 -d 172.19.0.0/16 -j RETURN
EXCALIBASE-TENANT -s 172.19.0.6/32 -d 172.19.0.0/16 -j RETURN
EXCALIBASE-TENANT -d 172.19.0.0/16 -j DROP
EXCALIBASE-TENANT -d 172.20.0.0/16 -j RETURN
EXCALIBASE-TENANT -d 10.203.250.0/28 -j RETURN
EXCALIBASE-TENANT -d 192.168.1.1/32 -p udp --dport 53 -j RETURN
EXCALIBASE-TENANT -d 192.168.1.1/32 -p tcp --dport 53 -j RETURN
EXCALIBASE-TENANT -d 169.254.0.0/16 -j DROP
EXCALIBASE-TENANT -d 10.0.0.0/8 -j DROP
EXCALIBASE-TENANT -d 172.16.0.0/12 -j DROP
EXCALIBASE-TENANT -d 192.168.0.0/16 -j DROP
EXCALIBASE-TENANT -d 100.64.0.0/10 -j DROP
EXCALIBASE-TENANT -d 127.0.0.0/8 -j DROP
EXCALIBASE-TENANT -d 0.0.0.0/8 -j DROP
EXCALIBASE-TENANT -d 224.0.0.0/4 -j DROP
EXCALIBASE-TENANT -d 240.0.0.0/4 -j DROP
EXCALIBASE-TENANT -d 168.63.129.16/32 -j DROP
EXCALIBASE-TENANT -d 192.0.0.0/24 -j DROP"
[ "$tenant4" = "$expected4" ] || fail "IPv4 tenant chain:
$tenant4"
tenant6=$(grep '^EXCALIBASE-TENANT' "$WORK/v6.rules")
expected6="EXCALIBASE-TENANT -m conntrack --ctstate ESTABLISHED --ctdir REPLY -j RETURN
EXCALIBASE-TENANT -m conntrack --ctstate RELATED -j RETURN
EXCALIBASE-TENANT -d ff02::/16 -j RETURN
EXCALIBASE-TENANT -s fd00:19::5/128 -d fd00:19::/64 -j RETURN
EXCALIBASE-TENANT -s fd00:19::/64 -d fd00:19::5/128 -p icmpv6 -j RETURN
EXCALIBASE-TENANT -d fd00:19::/64 -j DROP
EXCALIBASE-TENANT -d 2001:db8::53/128 -p udp --dport 53 -j RETURN
EXCALIBASE-TENANT -d 2001:db8::53/128 -p tcp --dport 53 -j RETURN
EXCALIBASE-TENANT -d fe80::/10 -j DROP
EXCALIBASE-TENANT -d fc00::/7 -j DROP
EXCALIBASE-TENANT -d 64:ff9b::/96 -j DROP
EXCALIBASE-TENANT -d 64:ff9b:1::/48 -j DROP
EXCALIBASE-TENANT -d 2002::/16 -j DROP
EXCALIBASE-TENANT -d ff00::/8 -j DROP"
[ "$tenant6" = "$expected6" ] || fail "IPv6 tenant chain:
$tenant6"
grep -q 'br-3f1c9a2b7d4e' "$WORK/out" && grep -q 'are dropped' "$WORK/out" || fail "the guard does not say what it guards: $(cat "$WORK/out")"

# DNS is let through to the host's resolvers alone, never to any address on :53.
! grep -q '^EXCALIBASE-TENANT -p udp --dport 53' "$WORK/v4.rules" || fail "DNS to any address is let through"
# A resolver change (DHCP) is picked up by a rerun.
sed -i 's/192.168.1.1/10.0.0.2/' "$WORK/resolv.conf"
run || fail "after a resolver change: $(cat "$WORK/out")"
has v4 "EXCALIBASE-TENANT -d 10.0.0.2/32 -p udp --dport 53 -j RETURN"
lacks v4 "EXCALIBASE-TENANT -d 192.168.1.1/32 -p udp --dport 53 -j RETURN"
sed -i 's/10.0.0.2/192.168.1.1/' "$WORK/resolv.conf"
run

# 3. The health check passes with the rules, fails without any one of them.
run check || fail "check failed with every rule in place: $(cat "$WORK/out")"
grep -vxF "DOCKER-USER -i br-3f1c9a2b7d4e -j EXCALIBASE-TENANT" "$WORK/v4.rules" >"$WORK/v4.n"; mv "$WORK/v4.n" "$WORK/v4.rules"
if run check; then fail "check passed without the tenant jump"; fi
run || fail "rerun: $(cat "$WORK/out")"
grep -vxF "EXCALIBASE-TENANT -d 169.254.0.0/16 -j DROP" "$WORK/v4.rules" >"$WORK/v4.n"; mv "$WORK/v4.n" "$WORK/v4.rules"
if run check; then fail "check passed without the metadata drop"; fi

# 4. A rerun rebuilds rather than appends, and does not add a jump twice.
reset; run; run
[ "$(grep -c '^EXCALIBASE-HOST -j DROP$' "$WORK/v4.rules")" = 1 ] || fail "the host chain was appended to"
[ "$(grep -c '^INPUT -i br-3f1c9a2b7d4e -j EXCALIBASE-HOST$' "$WORK/v4.rules")" = 1 ] || fail "a jump was added twice"
[ "$(grep -c '^DOCKER-USER -i br-3f1c9a2b7d4e -j EXCALIBASE-TENANT$' "$WORK/v4.rules")" = 1 ] || fail "a tenant jump was added twice"

# 5. A network re-created under a new bridge: the old jump goes, the new one comes.
mv "$WORK/sys/br-3f1c9a2b7d4e" "$WORK/sys/br-0123456789ab"
sed -i 's/br-3f1c9a2b7d4e/br-0123456789ab/' "$WORK/bridges"
run || fail "after a re-created network: $(cat "$WORK/out")"
has v4 "INPUT -i br-0123456789ab -j EXCALIBASE-HOST"
has v4 "DOCKER-USER -i br-0123456789ab -j EXCALIBASE-TENANT"
lacks v4 "INPUT -i br-3f1c9a2b7d4e -j EXCALIBASE-HOST"
lacks v4 "DOCKER-USER -i br-3f1c9a2b7d4e -j EXCALIBASE-TENANT"

# 6. Fails loudly, guarding nothing it cannot name: a network the proxy did
#    not resolve, a bridge not on this host, a missing tenant network, no file.
for broken in unresolved missing-bridge absent-tenant no-file no-resolv; do
  reset
  case $broken in
    unresolved) sed -i '/^excalibase-platform /d' "$WORK/bridges"; want=excalibase-platform ;;
    missing-bridge) rmdir "$WORK/sys/br-aa11bb22cc33"; want=br-aa11bb22cc33 ;;
    absent-tenant) sed -i 's/^excalibase-tenants .*/excalibase-tenants absent/' "$WORK/bridges"; want=excalibase-tenants ;;
    no-file) rm "$WORK/bridges"; want=bridges ;;
    no-resolv) rm "$WORK/resolv.conf"; want=resolv.conf ;;
  esac
  if run; then fail "$broken: the guard reported success"; fi
  grep -q "$want" "$WORK/out" || fail "$broken: the error does not name $want: $(cat "$WORK/out")"
  if run check; then fail "$broken: check passed"; fi
done

# 7. Docker's DOCKER-USER chain on neither backend (nftables firewall backend): refuse.
reset
fake iptables-nft v4 absent
if run; then fail "ran without DOCKER-USER"; fi
grep -q 'DOCKER-USER' "$WORK/out" || fail "the missing DOCKER-USER is not said: $(cat "$WORK/out")"
# ... unless the legacy backend holds it.
fake iptables-legacy v4
run || fail "the legacy backend was not used: $(cat "$WORK/out")"
has v4 "DOCKER-USER -i br-3f1c9a2b7d4e -j EXCALIBASE-TENANT"

# 8. No IPv6 filter: refused while the tenant network has an IPv6 subnet,
#    IPv4 alone (and said) when it has none.
reset
fake ip6tables-nft v6 absent
if run; then fail "ran with the tenants' IPv6 subnet unguarded"; fi
reset
fake ip6tables-nft v6 absent
sed -i 's#,fd00:19::/64##' "$WORK/bridges"
run || fail "IPv4-only: $(cat "$WORK/out")"
grep -q 'IPv6 guarded through FORWARD alone' "$WORK/out" || fail "the IPv6 chain's absence is not said"
reset
fake ip6tables-nft v6 broken
sed -i 's#,fd00:19::/64##' "$WORK/bridges"
run || fail "no IPv6 filter at all: $(cat "$WORK/out")"
grep -q 'IPv4 guarded only' "$WORK/out" || fail "the IPv6 gap is not said"

# 9. A failing iptables (no NET_ADMIN) stops the guard rather than run open.
reset
fake iptables-nft v4 broken
if run; then fail "the guard reported success without its rules"; fi

# 10. The platform's own traffic: nothing guards the platform's internal
#     networks' forwarding, and no rule refuses traffic between platform subnets.
reset
run
! grep -q '^DOCKER-USER -i br-aa11bb22cc33\|^DOCKER-USER -i br-77aa88bb99cc' "$WORK/v4.rules" || fail "a platform network's forwarding is filtered"
# EXC-1217: newer kernels refuse to mount an entry under /proc/1/net, so this container, alone in the
# host's network namespace, copies the tables the other services read into a volume.
mkdir -p "$WORK/proc-net" "$WORK/host-net"
printf 'dev-table\n' >"$WORK/proc-net/dev"
printf 'fib-table\n' >"$WORK/proc-net/fib_trie"
printf 'v6-table\n' >"$WORK/proc-net/if_inet6"
copy() { HOST_NET_PROC="$WORK/proc-net" HOST_NET_DIR="$WORK/host-net" "$@"; }
copied() { [ "$(cat "$WORK/host-net/$1" 2>/dev/null)" = "$2" ] || fail "$3: $1 is '$(cat "$WORK/host-net/$1" 2>&1)', want '$2'"; }
reset
copy run || fail "with the tables to copy: $(cat "$WORK/out")"
copied dev dev-table "guard on"; copied fib_trie fib-table "guard on"; copied if_inet6 v6-table "guard on"
[ "$(ls "$WORK/host-net" | tr '\n' ' ')" = "dev fib_trie if_inet6 " ] || fail "left beside the tables: $(ls "$WORK/host-net")"
[ "$(stat -c %a "$WORK/host-net/fib_trie")" = 644 ] || fail "the tables are not readable by the services' user"
# A host without IPv6 has no if_inet6: the file is there and empty, so the reader starts.
rm "$WORK/proc-net/if_inet6"
reset
copy run || fail "no IPv6: $(cat "$WORK/out")"
[ -f "$WORK/host-net/if_inet6" ] && [ ! -s "$WORK/host-net/if_inet6" ] || fail "no IPv6: if_inet6 is not an empty file"
# A table that cannot be read keeps the last good copy, is said, and stops nothing.
rm "$WORK/proc-net/fib_trie"
reset
copy run || fail "an unreadable table stopped the guard: $(cat "$WORK/out")"
copied fib_trie fib-table "unreadable table"
grep -q 'cannot read .*fib_trie' "$WORK/out" || fail "an unreadable table was not said: $(cat "$WORK/out")"
printf 'fib-table-2\n' >"$WORK/proc-net/fib_trie"
rm -rf "$WORK/host-net"; mkdir "$WORK/host-net"
reset
copy env HOST_FIREWALL=off PATH="$WORK/bin:$PATH" HOST_FIREWALL_ONCE=1 sh "$DIR/../host-firewall.sh" >"$WORK/out" 2>&1 || fail "off: $(cat "$WORK/out")"
copied fib_trie fib-table-2 "guard off"

# 11. Off on purpose (HOST_FIREWALL=off, or rootless Podman at uid 0): healthy
#     with no rule, so the services it gates start; never off by default.
for off in HOST_FIREWALL=off ENGINE_SOCKET_UID=0; do
  reset
  rm "$WORK/bridges"
  env "$off" PATH="$WORK/bin:$PATH" HOST_FIREWALL_ONCE=1 sh "$DIR/../host-firewall.sh" >"$WORK/out" 2>&1 || fail "$off: $(cat "$WORK/out")"
  env "$off" PATH="$WORK/bin:$PATH" sh "$DIR/../host-firewall.sh" check >/dev/null 2>&1 || fail "$off: check failed"
  [ ! -e "$WORK/v4.calls" ] || fail "$off: iptables was called"
  grep -q 'off' "$WORK/out" || fail "$off: does not say it is off"
done
reset
rm "$WORK/bridges"
if HOST_FIREWALL=on run check; then fail "a value other than off turned it off"; fi

# EXC-687: project bridges. One wildcard rule, in place before any such bridge
# exists, so a new one is fenced with no reconcile and needs no bridges-file line.
fenced() {
  HOST_FIREWALL_PROJECT_BRIDGES=exnet+ HOST_FIREWALL_EDGE_NETWORK=excalibase-edge \
    APP_EGRESS_EXTRA_DENY_CIDRS=${1-} run ${2-}
}
reset
fenced "203.0.113.0/24" || fail "a fenced run failed: $(cat "$WORK/out")"
for family in v4 v6; do
  has $family "INPUT -i exnet+ -j EXCALIBASE-HOST"
  has $family "DOCKER-USER -i exnet+ -j EXCALIBASE-APP"
  before $family "DOCKER-USER -i exnet+ -j EXCALIBASE-APP" "DOCKER-USER -j RETURN"
done
before v4 "INPUT -i exnet+ -j EXCALIBASE-HOST" "INPUT -j ACCEPT"
app4=$(grep '^EXCALIBASE-APP' "$WORK/v4.rules")
expected4="EXCALIBASE-APP -m conntrack --ctstate ESTABLISHED --ctdir REPLY -j RETURN
EXCALIBASE-APP -m conntrack --ctstate RELATED -j RETURN
EXCALIBASE-APP -o exnet+ -m conntrack --ctstate DNAT -j DROP
EXCALIBASE-APP -o exnet+ -m physdev --physdev-is-bridged -j RETURN
EXCALIBASE-APP -o exnet+ -j DROP
EXCALIBASE-APP -m conntrack --ctorigdst 203.0.113.0/24 -j DROP
EXCALIBASE-APP -d 192.168.1.1/32 -p udp --dport 53 -j RETURN
EXCALIBASE-APP -d 192.168.1.1/32 -p tcp --dport 53 -j RETURN
EXCALIBASE-APP -d 10.203.250.0/28 -p tcp --dport 80 -m conntrack --ctstate DNAT -j RETURN
EXCALIBASE-APP -d 10.203.250.0/28 -p tcp --dport 443 -m conntrack --ctstate DNAT -j RETURN"
for range in 169.254.0.0/16 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 100.64.0.0/10 127.0.0.0/8 0.0.0.0/8 224.0.0.0/4 240.0.0.0/4 168.63.129.16/32 192.0.0.0/24; do
  expected4="$expected4
EXCALIBASE-APP -d $range -j DROP"
done
# EXC-965: on by default under the project wildcard, so an env without the setting still holds function bridges to ports.
expected4="$expected4
EXCALIBASE-APP -i exnetz+ -j EXCALIBASE-FN"
[ "$app4" = "$expected4" ] || fail "IPv4 app chain:
$app4"
app6=$(grep '^EXCALIBASE-APP' "$WORK/v6.rules")
expected6="EXCALIBASE-APP -m conntrack --ctstate ESTABLISHED --ctdir REPLY -j RETURN
EXCALIBASE-APP -m conntrack --ctstate RELATED -j RETURN
EXCALIBASE-APP -o exnet+ -m conntrack --ctstate DNAT -j DROP
EXCALIBASE-APP -o exnet+ -m physdev --physdev-is-bridged -j RETURN
EXCALIBASE-APP -o exnet+ -j DROP
EXCALIBASE-APP -d 2001:db8::53/128 -p udp --dport 53 -j RETURN
EXCALIBASE-APP -d 2001:db8::53/128 -p tcp --dport 53 -j RETURN
EXCALIBASE-APP -d fe80::/10 -j DROP
EXCALIBASE-APP -d fc00::/7 -j DROP
EXCALIBASE-APP -d 64:ff9b::/96 -j DROP
EXCALIBASE-APP -d 64:ff9b:1::/48 -j DROP
EXCALIBASE-APP -d 2002::/16 -j DROP
EXCALIBASE-APP -d ff00::/8 -j DROP
EXCALIBASE-APP -i exnetz+ -j EXCALIBASE-FN"
[ "$app6" = "$expected6" ] || fail "IPv6 app chain:
$app6"
# The rules alone answer for it: the health check holds, and fails once one is gone.
fenced "203.0.113.0/24" check || fail "check after a fenced run: $(cat "$WORK/out")"
grep -vxF "DOCKER-USER -i exnet+ -j EXCALIBASE-APP" "$WORK/v4.rules" >"$WORK/v4.n"; mv "$WORK/v4.n" "$WORK/v4.rules"
! fenced "203.0.113.0/24" check || fail "check passed with the project bridges' jump gone"
# A list that is not CIDRs fails loudly, unhealthy, with no rule written from it.
reset
! fenced "203.0.113.0/24 -j ACCEPT" || fail "a bad deny list was accepted"
grep -q 'APP_EGRESS_EXTRA_DENY_CIDRS' "$WORK/out" || fail "the bad list is not named: $(cat "$WORK/out")"
! grep -q 'ACCEPT$' "$WORK/v4.calls" 2>/dev/null || fail "a bad entry reached iptables"
# A rule iptables refuses mid-refill (an address past the character check): the chain stays
# closed, with no way through for apps already running behind the old jump.
reset
fenced "" || fail "fenced: $(cat "$WORK/out")"
echo 300.1.1.1 >"$WORK/refuse"
! fenced "300.1.1.1/8" || fail "a refused rule passed"
head_rule=$(grep -m1 '^EXCALIBASE-APP' "$WORK/v4.rules")
[ "$head_rule" = "EXCALIBASE-APP -j DROP" ] || fail "the chain was left open after a refused rule: $(grep '^EXCALIBASE-APP' "$WORK/v4.rules")"
has v4 "DOCKER-USER -i exnet+ -j EXCALIBASE-APP"
# A good refill takes the closed rule away again, and leaves the chain's own last DROP alone.
reset
fenced "" || fail "fenced: $(cat "$WORK/out")"
[ "$(grep -c '^EXCALIBASE-APP -j DROP$' "$WORK/v4.rules")" = 0 ] || fail "the closed rule stayed: $(grep '^EXCALIBASE-APP' "$WORK/v4.rules")"
[ "$(grep -c '^EXCALIBASE-HOST -j DROP$' "$WORK/v4.rules")" = 1 ] || fail "the host chain: $(grep '^EXCALIBASE-HOST' "$WORK/v4.rules")"
# The operator's list is IPv4, as provisioning's parser reads it.
reset
! fenced "2001:db8:1::/48" || fail "an IPv6 deny entry passed, which provisioning refuses at boot"
# EXC-687 review: what a reload or a stop must not leave open.
# A rule on top of a jump passes everything it was meant to stop: the check sees it, a rerun fixes it.
reset
fenced "" || fail "fenced: $(cat "$WORK/out")"
for jump in "INPUT -i exnet+ -j EXCALIBASE-HOST" "DOCKER-USER -i exnet+ -j EXCALIBASE-APP"; do
  chain=${jump%% *}
  { echo "$chain -j ACCEPT"; cat "$WORK/v4.rules"; } >"$WORK/v4.n"; mv "$WORK/v4.n" "$WORK/v4.rules"
  ! fenced "" check || fail "check passed with an ACCEPT above $jump"
  fenced "" || fail "rerun: $(cat "$WORK/out")"
  fenced "" check || fail "check after the rerun: $(cat "$WORK/out")"
  before v4 "$jump" "$chain -j ACCEPT"
  awk -v rule="$chain -j ACCEPT" '!done && $0 == rule { done = 1; next } { print }' "$WORK/v4.rules" >"$WORK/v4.n"; mv "$WORK/v4.n" "$WORK/v4.rules"
done
# The forward hook needs nothing of Docker's, so a flushed ruleset cannot take it away.
reset
fenced "" || fail "fenced: $(cat "$WORK/out")"
has v4 "FORWARD -i exnet+ -j EXCALIBASE-APP"
has v4 "FORWARD -i br-3f1c9a2b7d4e -j EXCALIBASE-TENANT"
# The firewall never loads br_netfilter: physdev is written only while it is already there, and the tenant fence
# (EXC-683) refuses to be ready without it, since frames between two tenants of one bridge reach iptables only then.
bridged="EXCALIBASE-APP -o exnet+ -m physdev --physdev-is-bridged -j RETURN"
reset
fenced "" || fail "fenced: $(cat "$WORK/out")"
for family in v4 v6; do has $family "$bridged"; done
for gone in rmdir-brnf iptables ip6tables; do
  reset
  fenced "" || fail "fenced: $(cat "$WORK/out")"
  case $gone in
    rmdir-brnf) rm -r "$WORK/brnf" ;;
    iptables) echo 0 >"$WORK/brnf/bridge-nf-call-iptables" ;;
    ip6tables) echo 0 >"$WORK/brnf/bridge-nf-call-ip6tables" ;;
  esac
  ! fenced "" check || fail "check passed with bridge-nf off ($gone)"
  ! fenced "" || fail "the firewall ran with bridge-nf off ($gone)"
  grep -q 'bridge-nf-call' "$WORK/out" || fail "it does not say what is off ($gone): $(cat "$WORK/out")"
done
# IPv6 is asked for wherever the host filters it, tenants' IPv6 subnet or not: a container has a link-local address
# on an IPv4-only network too, and Postgres listens on it.
reset
printf 'excalibase-tenants br-3f1c9a2b7d4e 172.19.0.0/16\nexcalibase-platform br-aa11bb22cc33 172.20.0.0/16\nexcalibase-edge br-77aa88bb99cc 10.203.250.0/28\nexcalibase-drains absent\n' >"$WORK/bridges"
echo 0 >"$WORK/brnf/bridge-nf-call-ip6tables"
! fenced "" || fail "IPv4-only tenants on a host that filters IPv6 ran with bridge-nf-call-ip6tables off"
grep -q 'bridge-nf-call-ip6tables' "$WORK/out" || fail "it does not say what is off: $(cat "$WORK/out")"
# Not ready, but not idle: the rest of the rules are in, the tenant chain too.
has v4 "EXCALIBASE-HOST -j DROP"
has v4 "EXCALIBASE-TENANT -d 172.19.0.0/16 -j DROP"
# A host with no ip6tables at all asks for the IPv4 setting alone.
rm "$WORK/bin/ip6tables-nft" "$WORK/bin/ip6tables-nft-restore"
fenced "" || fail "no IPv6 filter on the host: $(cat "$WORK/out")"
reset
fenced "" || fail "fenced: $(cat "$WORK/out")"
fenced "" check || fail "check: $(cat "$WORK/out")"

# The members file: what the proxy names is let through, a change is picked up by the next pass and noticed by the check.
printf 'excalibase-tenants 172.19.0.7\n' >"$WORK/members"
! fenced "" check || fail "check passed with a member the rules do not name"
# The rules follow the files within a second or two, so a look that lands in between looks once more before it says
# unhealthy: two such looks in a row had tenants refused with every rule soon in place. Rules that stay wrong are said.
cp "$WORK/v4.rules" "$WORK/v4.before" && cp "$WORK/v6.rules" "$WORK/v6.before"
(sleep 1; fenced "" "" >/dev/null 2>&1) &
follow=$!
HOST_FIREWALL_CHECK_AGAIN=4 fenced "" check || fail "check did not wait for rules that were on their way: $(cat "$WORK/out")"
wait "$follow" || fail "the pass behind the check failed"
cp "$WORK/v4.before" "$WORK/v4.rules" && cp "$WORK/v6.before" "$WORK/v6.rules"
! HOST_FIREWALL_CHECK_AGAIN=1 fenced "" check || fail "check passed with rules that stayed behind the files"
fenced "" || fail "after a member change: $(cat "$WORK/out")"
has v4 "EXCALIBASE-TENANT -s 172.19.0.7/32 -d 172.19.0.0/16 -j RETURN"
lacks v4 "EXCALIBASE-TENANT -s 172.19.0.5/32 -d 172.19.0.0/16 -j RETURN"
lacks v6 "EXCALIBASE-TENANT -s fd00:19::5/128 -d fd00:19::/64 -j RETURN"
has v4 "EXCALIBASE-TENANT -d 172.19.0.0/16 -j DROP"
# The chain is replaced in one transaction, never emptied first: no call of ours is a bare DROP at the top of it.
! grep -qx -- '-I EXCALIBASE-TENANT 1 -j DROP' "$WORK/v4.calls" || fail "the tenant chain was closed to be refilled"
grep -q '^restore' "$WORK/v4.calls" || fail "the tenant chain was not restored in one step"
# A restore iptables refuses leaves the chain as it was.
printf 'excalibase-tenants 172.19.0.8\n' >"$WORK/members"
printf 'EXCALIBASE-TENANT -s 172.19.0.8/32' >"$WORK/refuse"
! fenced "" || fail "a refused restore was reported as done"
has v4 "EXCALIBASE-TENANT -s 172.19.0.7/32 -d 172.19.0.0/16 -j RETURN"
lacks v4 "EXCALIBASE-TENANT -s 172.19.0.8/32 -d 172.19.0.0/16 -j RETURN"
rm "$WORK/refuse"
# An empty file names nobody: every tenant is dropped on its own bridge, platform included.
: >"$WORK/members"
fenced "" || fail "an empty members file: $(cat "$WORK/out")"
! grep -q 'EXCALIBASE-TENANT -s ' "$WORK/v4.rules" || fail "a member stayed after the file emptied"
has v4 "EXCALIBASE-TENANT -d 172.19.0.0/16 -j DROP"
# No file, or anything but an address in it, is never guessed at.
rm "$WORK/members"
! fenced "" || fail "ran without a members file"
grep -q 'members' "$WORK/out" || fail "it does not name the missing file: $(cat "$WORK/out")"
for bad in '172.19.0.7 -j ACCEPT' '172.19.0.7;reboot' 'name' '172.19.0.7/16'; do
  printf 'excalibase-tenants %s\n' "$bad" >"$WORK/members"
  ! fenced "" || fail "a members line '$bad' reached iptables"
done
reset
# The check notices any rule of the app chain gone, and an extra one.
reset
fenced "203.0.113.0/24" || fail "fenced: $(cat "$WORK/out")"
grep -vxF "EXCALIBASE-APP -d 169.254.0.0/16 -j DROP" "$WORK/v4.rules" >"$WORK/v4.n"; mv "$WORK/v4.n" "$WORK/v4.rules"
! fenced "203.0.113.0/24" check || fail "check passed with the metadata rule gone"
fenced "203.0.113.0/24" || fail "rerun: $(cat "$WORK/out")"
echo "EXCALIBASE-APP -d 203.0.113.9/32 -j RETURN" >>"$WORK/v4.rules"
! fenced "203.0.113.0/24" check || fail "check passed with a rule too many in the app chain"
# With nothing to name the bridges yet the wildcard still goes in, its chains closed.
reset
mv "$WORK/bridges" "$WORK/bridges.away"
! HOST_FIREWALL_WAIT=0 fenced "" || fail "a first run with no bridges file passed"
has v4 "INPUT -i exnet+ -j EXCALIBASE-HOST"
has v4 "DOCKER-USER -i exnet+ -j EXCALIBASE-APP"
[ "$(grep -m1 '^EXCALIBASE-APP' "$WORK/v4.rules")" = "EXCALIBASE-APP -j DROP" ] || fail "the wildcard points at an open chain: $(grep '^EXCALIBASE-APP' "$WORK/v4.rules")"
# A refused rule on a first start: the jumps are already in, to closed chains.
reset
echo 300.1.1.1 >"$WORK/refuse"
! fenced "300.1.1.1/8" || fail "a refused rule passed"
has v4 "INPUT -i exnet+ -j EXCALIBASE-HOST"
has v4 "DOCKER-USER -i exnet+ -j EXCALIBASE-APP"
[ "$(grep -m1 '^EXCALIBASE-APP' "$WORK/v4.rules")" = "EXCALIBASE-APP -j DROP" ] || fail "a refused rule on a first start left it open: $(grep '^EXCALIBASE-APP' "$WORK/v4.rules")"
# Docker's chain gone from under a guard that ran (nft flush ruleset): the hooks of our own go back, and it stays unhealthy.
reset
fenced "" || fail "fenced: $(cat "$WORK/out")"
: >"$WORK/v4.rules"; : >"$WORK/v6.rules"; rm -f "$WORK/v4.chains" "$WORK/v6.chains"
fake iptables-nft v4 absent
fake ip6tables-nft v6 absent
! fenced "" || fail "a run with no DOCKER-USER chain anywhere passed"
for family in v4 v6; do
  has $family "INPUT -i exnet+ -j EXCALIBASE-HOST"
  has $family "FORWARD -i exnet+ -j EXCALIBASE-APP"
done
# An unchanged chain is left alone: refilling closes it, which running apps would feel.
reset
fenced "" || fail "fenced: $(cat "$WORK/out")"
: >"$WORK/v4.calls"
grep -vxF "INPUT -i exnet+ -j EXCALIBASE-HOST" "$WORK/v4.rules" >"$WORK/v4.n"; mv "$WORK/v4.n" "$WORK/v4.rules"
fenced "" || fail "rerun: $(cat "$WORK/out")"
! grep -q -- '-F \|-I EXCALIBASE-APP 1 -j DROP' "$WORK/v4.calls" || fail "a rerun with only a jump gone closed the chains: $(cat "$WORK/v4.calls")"
# The loop stays up through a failed restore, and says so.
reset
fenced "" || fail "fenced: $(cat "$WORK/out")"
PATH="$WORK/bin:$PATH" HOST_FIREWALL_INTERVAL=1 HOST_FIREWALL_SYSFS="$WORK/sys" HOST_FIREWALL_BRIDGE_NF="$WORK/brnf" HOST_FIREWALL_BRIDGES_FILE="$WORK/bridges" \
  HOST_FIREWALL_RESOLV_CONF="$WORK/resolv.conf" HOST_FIREWALL_NETWORKS=excalibase-tenants,excalibase-platform,excalibase-edge,excalibase-drains \
  HOST_FIREWALL_TENANT_NETWORKS=excalibase-tenants HOST_FIREWALL_PROJECT_BRIDGES=exnet+ HOST_FIREWALL_EDGE_NETWORK=excalibase-edge HOST_FIREWALL_WAIT=0 \
  sh "$DIR/../host-firewall.sh" >"$WORK/out" 2>&1 &
guard_pid=$!
tries=0
until grep -q 'are dropped' "$WORK/out"; do
  tries=$((tries + 1))
  [ "$tries" -lt 300 ] || fail "the guard did not come up: $(cat "$WORK/out")"
  sleep 0.1
done
rm "$WORK/bridges"
grep -vE '^(INPUT|FORWARD|DOCKER-USER) -i exnet\+' "$WORK/v4.rules" >"$WORK/v4.n"; mv "$WORK/v4.n" "$WORK/v4.rules"
sleep 8
kill -0 "$guard_pid" 2>/dev/null || fail "the guard died on a failed restore: $(cat "$WORK/out")"
guard_stop
has v4 "INPUT -i exnet+ -j EXCALIBASE-HOST"
has v4 "DOCKER-USER -i exnet+ -j EXCALIBASE-APP"
has v4 "INPUT -i br-3f1c9a2b7d4e -j EXCALIBASE-HOST"
# The -C blind spot of the image's iptables is no reason to close the chain or fail the check.
reset
touch "$WORK/blind-icmpv6"
fenced "" || fail "the rules do not hold where -C cannot see the ICMPv6 rule: $(cat "$WORK/out")"
fenced "" check || fail "the check fails where -C cannot see the ICMPv6 rule: $(cat "$WORK/out")"
grep -vxF "EXCALIBASE-HOST -p icmpv6 -j RETURN" "$WORK/v6.rules" >"$WORK/v6.n"; mv "$WORK/v6.n" "$WORK/v6.rules"
echo "EXCALIBASE-HOST -p tcp --dport 22 -j RETURN" >>"$WORK/v6.rules"
! fenced "" check || fail "the check passed with the ICMPv6 rule swapped for another"
# Docker before 29 takes a call to a published port from another bridge through docker-proxy, on INPUT.
reset
fenced "" || fail "fenced: $(cat "$WORK/out")"
for port in 80 443; do
  has v4 "EXCALIBASE-HOST -i exnet+ -p tcp --dport $port -j RETURN"
  before v4 "EXCALIBASE-HOST -i exnet+ -p tcp --dport $port -j RETURN" "EXCALIBASE-HOST -j DROP"
  lacks v6 "EXCALIBASE-HOST -i exnet+ -p tcp --dport $port -j RETURN"
done
# Without the setting nothing is added: chart-free callers keep what they had.
reset
run || fail "a run without project bridges: $(cat "$WORK/out")"
lacks v4 "DOCKER-USER -i exnet+ -j EXCALIBASE-APP"
# Turning it off removes the jumps.
reset
fenced "" || fail "fenced: $(cat "$WORK/out")"
run || fail "unfenced rerun: $(cat "$WORK/out")"
lacks v4 "INPUT -i exnet+ -j EXCALIBASE-HOST"
lacks v4 "DOCKER-USER -i exnet+ -j EXCALIBASE-APP"

# 12. EXC-905: the logs' way out to a bucket (hostlogs-s3). Its bridge forwards to the bucket's public address
#     and port and DNS alone; metadata, private and LAN ranges drop. Absent (hostlogs, or no logs at all), nothing changes.
logs_run() { # logs_run ENDPOINT [check]
  endpoint=$1; shift
  PATH="$WORK/bin:$PATH" HOST_FIREWALL_ONCE=1 HOST_FIREWALL_WAIT=0 HOST_FIREWALL_SYSFS="$WORK/sys" HOST_FIREWALL_BRIDGE_NF="$WORK/brnf" \
    HOST_FIREWALL_BRIDGES_FILE="$WORK/bridges" HOST_FIREWALL_RESOLV_CONF="$WORK/resolv.conf" \
    HOST_FIREWALL_NETWORKS=excalibase-tenants,excalibase-platform,excalibase-edge,excalibase-drains,excalibase-logs-out \
    HOST_FIREWALL_TENANT_NETWORKS=excalibase-tenants HOST_FIREWALL_LOGS_NETWORK=excalibase-logs-out \
    HOST_FIREWALL_LOGS_ENDPOINT="$endpoint" sh "$DIR/../host-firewall.sh" "$@" >"$WORK/out" 2>&1
}
reset
mkdir "$WORK/sys/br-1091090a0b0c"
echo "excalibase-logs-out br-1091090a0b0c 172.31.0.0/16" >>"$WORK/bridges"
logs_run https://acct.r2.cloudflarestorage.com || fail "a run with the logs network: $(cat "$WORK/out")"
for family in v4 v6; do
  has $family "INPUT -i br-1091090a0b0c -j EXCALIBASE-HOST"
  has $family "DOCKER-USER -i br-1091090a0b0c -j EXCALIBASE-LOGS"
  has $family "FORWARD -i br-1091090a0b0c -j EXCALIBASE-LOGS"
  lacks $family "DOCKER-USER -i br-1091090a0b0c -j EXCALIBASE-TENANT"
  has $family "EXCALIBASE-LOGS -p tcp --dport 443 -j RETURN"
  has $family "EXCALIBASE-LOGS -j DROP"
done
has v4 "EXCALIBASE-LOGS -d 192.168.1.1/32 -p udp --dport 53 -j RETURN"
for range in 169.254.0.0/16 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 100.64.0.0/10 168.63.129.16/32; do has v4 "EXCALIBASE-LOGS -d $range -j DROP"; done
for range in fc00::/7 fe80::/10; do has v6 "EXCALIBASE-LOGS -d $range -j DROP"; done
# The port is the endpoint's, and the deny list comes before it.
before v4 "EXCALIBASE-LOGS -d 169.254.0.0/16 -j DROP" "EXCALIBASE-LOGS -p tcp --dport 443 -j RETURN"
logs_run http://store.example:9000 || fail "an endpoint with a port: $(cat "$WORK/out")"
has v4 "EXCALIBASE-LOGS -p tcp --dport 9000 -j RETURN"
lacks v4 "EXCALIBASE-LOGS -p tcp --dport 443 -j RETURN"
logs_run http://store.example || fail "http without a port: $(cat "$WORK/out")"
has v4 "EXCALIBASE-LOGS -p tcp --dport 80 -j RETURN"
logs_run http://store.example check || fail "check failed with the logs chain in place: $(cat "$WORK/out")"
sed -i '/^EXCALIBASE-LOGS -j DROP$/d' "$WORK/v4.rules"
if logs_run http://store.example check; then fail "check passed with the logs chain open"; fi
# A jump left from a run with the logs network goes when the network is gone.
reset
mkdir "$WORK/sys/br-1091090a0b0c"
echo "excalibase-logs-out br-1091090a0b0c 172.31.0.0/16" >>"$WORK/bridges"
logs_run https://a.example || fail "logs network, first run"
has v4 "DOCKER-USER -i br-1091090a0b0c -j EXCALIBASE-LOGS"
sed -i 's/^excalibase-logs-out .*/excalibase-logs-out absent/' "$WORK/bridges"
logs_run https://a.example || fail "logs network gone: $(cat "$WORK/out")"
lacks v4 "DOCKER-USER -i br-1091090a0b0c -j EXCALIBASE-LOGS"
lacks v4 "INPUT -i br-1091090a0b0c -j EXCALIBASE-HOST"
# The network absent (a hostlogs install): the guard starts and writes no logs chain.
reset
echo "excalibase-logs-out absent" >>"$WORK/bridges"
logs_run https://acct.r2.cloudflarestorage.com || fail "no logs network: $(cat "$WORK/out")"
! grep -q -- '-j EXCALIBASE-LOGS' "$WORK/v4.rules" || fail "a logs jump with no logs network"
logs_run https://acct.r2.cloudflarestorage.com check || fail "check with no logs network: $(cat "$WORK/out")"

# EXC-677: a closed network (the registry's) is guarded on INPUT like the rest, but the tenants' bridge may
# not forward to its subnet: were Docker's own isolation flushed, the private-range DROP still stands.
closed_run() {
  closed=$1; shift
  PATH="$WORK/bin:$PATH" HOST_FIREWALL_ONCE=1 HOST_FIREWALL_WAIT=0 HOST_FIREWALL_SYSFS="$WORK/sys" HOST_FIREWALL_BRIDGE_NF="$WORK/brnf" \
    HOST_FIREWALL_BRIDGES_FILE="$WORK/bridges" HOST_FIREWALL_MEMBERS_FILE="$WORK/members" HOST_FIREWALL_RESOLV_CONF="$WORK/resolv.conf" \
    HOST_FIREWALL_NETWORKS=excalibase-tenants,excalibase-platform,excalibase-edge,excalibase-drains,excalibase-registry \
    HOST_FIREWALL_CLOSED_NETWORKS="$closed" \
    HOST_FIREWALL_TENANT_NETWORKS=excalibase-tenants sh "$DIR/../host-firewall.sh" "$@" >"$WORK/out" 2>&1
}
closed_reset() {
  reset
  mkdir "$WORK/sys/br-0e9157a11b2c"
  echo 'excalibase-registry br-0e9157a11b2c 172.28.0.0/16,fd00:28::/64' >>"$WORK/bridges"
}
closed_reset
closed_run excalibase-registry || fail "a closed network: $(cat "$WORK/out")"
for family in v4 v6; do has $family "INPUT -i br-0e9157a11b2c -j EXCALIBASE-HOST"; done
lacks v4 "EXCALIBASE-TENANT -d 172.28.0.0/16 -j RETURN"
lacks v6 "EXCALIBASE-TENANT -d fd00:28::/64 -j RETURN"
has v4 "EXCALIBASE-TENANT -d 172.20.0.0/16 -j RETURN"
has v4 "EXCALIBASE-TENANT -d 172.16.0.0/12 -j DROP"
closed_run excalibase-registry check || fail "check with a closed network: $(cat "$WORK/out")"
# The control: the same network, not closed, is one tenants may forward to.
closed_reset
closed_run "" || fail "the registry network, not closed: $(cat "$WORK/out")"
has v4 "EXCALIBASE-TENANT -d 172.28.0.0/16 -j RETURN"
# A closed network the guard does not hold a bridge of is a typo, not a network to leave open.
closed_reset
if closed_run excalibase-regsitry; then fail "a closed network that is not guarded was accepted"; fi
grep -q 'excalibase-regsitry' "$WORK/out" || fail "the refusal does not name the network: $(cat "$WORK/out")"
# Absent (the registry is not installed): nothing to close, nothing fails.
reset
echo 'excalibase-registry absent' >>"$WORK/bridges"
closed_run excalibase-registry || fail "an absent closed network: $(cat "$WORK/out")"

# EXC-965: function runtimes' bridges are under the project wildcard, and beyond what every project bridge may reach
# they reach off the host only on the TCP ports the engine proxy wrote for each; one with no line reaches no port.
fn_run() {
  HOST_FIREWALL_PROJECT_BRIDGES=exnet+ HOST_FIREWALL_FUNCTION_BRIDGES=exnetz+ HOST_FIREWALL_FUNCTIONS_FILE="$WORK/functions" \
    HOST_FIREWALL_EDGE_NETWORK=excalibase-edge run "$@"
}
fn_chain() { grep '^EXCALIBASE-FN' "$WORK/$1.rules" || true; }
reset
printf 'exnetza1b2c3d4e 443,8443\nexnetz0f9e8d7c6 80\n' >"$WORK/functions"
fn_run || fail "function bridges: $(cat "$WORK/out")"
for family in v4 v6; do
  # Last in the app chain: DNS, the edge and the deny list come first, so this holds only the public internet to ports.
  [ "$(grep '^EXCALIBASE-APP' "$WORK/$family.rules" | tail -1)" = "EXCALIBASE-APP -i exnetz+ -j EXCALIBASE-FN" ] ||
    fail "$family: the function jump is not last in the app chain: $(grep '^EXCALIBASE-APP' "$WORK/$family.rules")"
  [ "$(fn_chain $family)" = "EXCALIBASE-FN -i exnetza1b2c3d4e -p tcp --dport 443 -j RETURN
EXCALIBASE-FN -i exnetza1b2c3d4e -p tcp --dport 8443 -j RETURN
EXCALIBASE-FN -i exnetz0f9e8d7c6 -p tcp --dport 80 -j RETURN
EXCALIBASE-FN -j DROP" ] || fail "$family function chain: $(fn_chain $family)"
done
fn_run check || fail "check with function bridges: $(cat "$WORK/out")"
# Without the setting the default holds function bridges closed: no functions file, no port.
reset
rm -f "$WORK/functions"
fenced "" || fail "fenced: $(cat "$WORK/out")"
[ "$(fn_chain v4)" = "EXCALIBASE-FN -j DROP" ] || fail "the default let function bridges out: $(fn_chain v4)"
# Only an explicit off writes nothing of it, and does not even read a functions file.
reset
echo 'not a line of ports' >"$WORK/functions"
HOST_FIREWALL_FUNCTION_BRIDGES=off HOST_FIREWALL_PROJECT_BRIDGES=exnet+ HOST_FIREWALL_EDGE_NETWORK=excalibase-edge run ||
  fail "function bridges off: $(cat "$WORK/out")"
! grep -q 'EXCALIBASE-FN' "$WORK/v4.rules" || fail "a function chain with function bridges off"
# A runtime removed with its network: the proxy drops its line, the check sees the chain stale, the next pass removes its ports.
reset
printf 'exnetza1b2c3d4e 443,8443\nexnetz0f9e8d7c6 80\n' >"$WORK/functions"
fn_run || fail "function bridges: $(cat "$WORK/out")"
printf 'exnetz0f9e8d7c6 80\n' >"$WORK/functions"
if fn_run check; then fail "check passed with a removed runtime's ports still let through"; fi
: >"$WORK/v4.calls"
fn_run || fail "a runtime removed: $(cat "$WORK/out")"
! grep -qxF -- '-w -I EXCALIBASE-FN 1 -j DROP' "$WORK/v4.calls" || fail "the function chain was closed to be refilled: running runtimes lost their ports"
[ "$(fn_chain v4)" = "EXCALIBASE-FN -i exnetz0f9e8d7c6 -p tcp --dport 80 -j RETURN
EXCALIBASE-FN -j DROP" ] || fail "after a removal: $(fn_chain v4)"
# A firewall reload that flushed the chain, or took the jump away: the check fails and a pass puts both back.
sed -i '/^EXCALIBASE-FN /d' "$WORK/v4.rules"
if fn_run check; then fail "check passed with the function chain flushed"; fi
fn_run || fail "put back: $(cat "$WORK/out")"
grep -vxF "EXCALIBASE-APP -i exnetz+ -j EXCALIBASE-FN" "$WORK/v6.rules" >"$WORK/v6.n"; mv "$WORK/v6.n" "$WORK/v6.rules"
if fn_run check; then fail "check passed with the function jump gone"; fi
fn_run && fn_run check || fail "the jump was not put back: $(cat "$WORK/out")"
# No file (the proxy has not written one, or the install has no function runtimes): no function bridge reaches any
# port, and the firewall is still ready.
rm "$WORK/functions"
fn_run || fail "no functions file: $(cat "$WORK/out")"
[ "$(fn_chain v4)" = "EXCALIBASE-FN -j DROP" ] || fail "no file let ports through: $(fn_chain v4)"
fn_run check || fail "check with no functions file: $(cat "$WORK/out")"
# Anything but a function bridge and its ports is never guessed at: not ready, and nothing written from it.
for bad in 'exnetza1b2c3d4e 443 -j' 'exnetza1b2c3d4e 443,-j' 'exnetza1b2c3d4e 443,,80' 'exnet0a1b2c3d4e 443' 'exnetza1b2c3d4e 0' \
  'exnetza1b2c3d4e 65536' 'exnetza1b2c3d4e 0443' 'exnetza1b2c3d4e 99999999999999999999' 'exnetza1b2c3d4e' 'exnetz;reboot 443' 'exnetza1b2c3d4e99 443'; do
  reset
  printf '%s\n' "$bad" >"$WORK/functions"
  if fn_run; then fail "a bad functions file was accepted: $bad"; fi
  ! grep -q -- '--dport' "$WORK/v4.calls" 2>/dev/null || ! grep -q 'EXCALIBASE-FN -i' "$WORK/v4.rules" || fail "a bad line reached iptables: $bad"
done

# EXC-683: the loop's own pace. A container the platform recreated is let through within seconds, not at the next
# full look (INTERVAL, here far away).
guard_start() {
  PATH="$WORK/bin:$PATH" HOST_FIREWALL_INTERVAL=600 HOST_FIREWALL_WAIT=0 HOST_FIREWALL_SYSFS="$WORK/sys" HOST_FIREWALL_BRIDGE_NF="$WORK/brnf" \
    HOST_FIREWALL_BRIDGES_FILE="$WORK/bridges" HOST_FIREWALL_MEMBERS_FILE="$WORK/members" HOST_FIREWALL_FUNCTIONS_FILE="$WORK/functions" \
    HOST_FIREWALL_RESOLV_CONF="$WORK/resolv.conf" HOST_FIREWALL_NETWORKS=excalibase-tenants,excalibase-platform,excalibase-edge,excalibase-drains \
    HOST_FIREWALL_TENANT_NETWORKS=excalibase-tenants HOST_FIREWALL_PROJECT_BRIDGES=exnet+ HOST_FIREWALL_EDGE_NETWORK=excalibase-edge \
    sh "$DIR/../host-firewall.sh" >"$WORK/out" 2>&1 &
  guard_pid=$!
  within 30 grep -q 'are dropped' "$WORK/out" || fail "the guard did not come up: $(cat "$WORK/out")"
}
# within <seconds> <command>: it succeeds by then.
within() {
  tries=$(($1 * 10)); shift
  until "$@"; do
    tries=$((tries - 1))
    [ "$tries" -gt 0 ] || return 1
    sleep 0.1
  done
}
write_members() { printf '%s\n' "$@" >"$WORK/members.n"; mv "$WORK/members.n" "$WORK/members"; }
passes() { grep -qxF "EXCALIBASE-TENANT -s $1/32 -d 172.19.0.0/16 -j RETURN" "$WORK/v4.rules"; }
shut() { ! passes "$1"; }

# A refused pass is tried again at once.
reset
rm -f "$WORK/functions"
guard_start
echo 172.19.0.9 >"$WORK/refuse"
write_members 'excalibase-tenants 172.19.0.9'
within 30 grep -q 'not in place' "$WORK/out" || fail "a refused rule was not said: $(cat "$WORK/out")"
rm "$WORK/refuse"
within 30 passes 172.19.0.9 || fail "a failed pass was not tried again: $(cat "$WORK/out")"
guard_stop

# The members file changes while a pass runs and is back as it was before the next look: what that pass wrote
# must not stand. flicker <the file for the pass> <the file before and after>.
flicker() {
  echo "$1" >"$WORK/during"; echo "$2" >"$WORK/after"
  reset
  : >"$WORK/functions"
  write_members "$2"
  guard_start
  # The first call of the pass swaps the file, and the last chain it refills puts it back.
  echo "[ ! -e $WORK/during ] || { cp $WORK/during $WORK/m.n; rm $WORK/during; mv $WORK/m.n $WORK/members; }" >"$WORK/hook"
  echo "[ -e $WORK/during ] || ! [ -e $WORK/after ] || case \"\$rules \$input\" in *v6.rules*:EXCALIBASE-FN*) mv $WORK/after $WORK/members ;; esac" >"$WORK/restore-hook"
  # What starts the pass: a function runtime's line, as when provisioning is recreated.
  echo 'exnetza1b2c3d4e 443' >"$WORK/functions"
  within 30 test ! -e "$WORK/after" || fail "the pass did not run: $(cat "$WORK/out")"
}
# The platform's container is recreated at the same address: gone for a moment, then back.
flicker 'excalibase-tenants 172.19.0.6' 'excalibase-tenants 172.19.0.5'
within 30 passes 172.19.0.5 || fail "a recreated platform container stayed shut out: $(cat "$WORK/out")"
within 30 shut 172.19.0.6 || fail "the old address stayed"
guard_stop
# An address that was a member for a moment, and may be a tenant's next, does not keep its pass.
flicker 'excalibase-tenants 172.19.0.5
excalibase-tenants 172.19.0.7' 'excalibase-tenants 172.19.0.5'
within 30 shut 172.19.0.7 || fail "an address no longer a member kept its way to every tenant: $(cat "$WORK/out")"
guard_stop

echo "host-firewall: ok"
