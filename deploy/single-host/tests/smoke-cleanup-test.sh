#!/bin/bash
# smoke-cleanup.sh against a stand-in engine that runs the firewall commands on recording iptables:
# a smoke run removes the host firewall chains it owns and never anyone else's.
#
#   sh deploy/single-host/tests/smoke-cleanup-test.sh
[ -n "${BASH_VERSION:-}" ] || exec bash "$0" "$@"
set -uo pipefail

DIR=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
failed=0
fail() { echo "FAIL: $*" >&2; failed=1; }

mkdir "$WORK/bin"
# iptables keeping its rules in a file per family, as -S prints them.
cat > "$WORK/bin/iptables" <<FAKE
#!/bin/sh
rules="$WORK/\$(basename "\$0").rules"
touch "\$rules"
[ "\$1" != -w ] || shift
op=\$1; shift
without() { grep -v "\$@" "\$rules" > "\$rules.next"; mv "\$rules.next" "\$rules"; }
case \$op in
  -S) [ \$# -eq 0 ] || { grep -- "^-A \$1 " "\$rules"; exit 0; }
      # Like the real one, it dies with its reader.
      [ ! -e "$WORK/long" ] || exec cat "\$rules" "$WORK/long"
      exec cat "\$rules" ;;
  -N) ! grep -qx -- "-N \$1" "\$rules" || exit 1; echo "-N \$1" >> "\$rules" ;;
  -F) without -- "^-A \$1 " ;;
  -X) [ ! -e "$WORK/stuck" ] || exit 1
      ! grep -q -- "^-A \$1 " "\$rules" || exit 1
      ! grep -q -- "-j \$1\\\$" "\$rules" || exit 1
      without -x -- "-N \$1" ;;
  -D) without -xF -- "-A \$*" ;;
  *) exit 2 ;;
esac
exit 0
FAKE
cp "$WORK/bin/iptables" "$WORK/bin/ip6tables"
# The engine: "run ... sh <image> -c <script>" runs the script against those; "down" cannot run anything.
cat > "$WORK/bin/engine" <<FAKE
#!/bin/sh
echo "\$*" >> "$WORK/engine.calls"
[ ! -e "$WORK/down" ] || exit 125
for script; do :; done
PATH="$WORK/bin:\$PATH" sh -c "\$script"
FAKE
chmod +x "$WORK/bin/"*

DOCKER=$WORK/bin/engine
FW_IMAGE=provisioning:test
# shellcheck disable=SC1091
. "$DIR/smoke-cleanup.sh"

# fresh [family...]: empty tables, a rule and a chain that are not Excalibase's in each.
fresh() {
  rm -f "$WORK"/*.rules "$WORK/long" "$WORK/down" "$WORK/stuck" "$WORK/engine.calls"
  for family in iptables ip6tables; do
    printf '%s\n' '-N DOCKER-USER' '-A INPUT -i lo -j ACCEPT' '-A FORWARD -j DOCKER-USER' > "$WORK/$family.rules"
  done
  FW_OWNED=
}
# install: the chains and jumps a platform's host firewall writes, one chain jumping to the next listed.
install() {
  for family in iptables ip6tables; do
    printf '%s\n' '-N EXCALIBASE-HOST' '-N EXCALIBASE-TENANT' '-N EXCALIBASE-LOGS' \
      '-A INPUT -i br-tenants -j EXCALIBASE-HOST' '-A DOCKER-USER -i br-tenants -j EXCALIBASE-TENANT' \
      '-A EXCALIBASE-HOST -p udp --dport 53 -j RETURN' '-A EXCALIBASE-HOST -j DROP' \
      '-A EXCALIBASE-TENANT -d 10.0.0.0/8 -j DROP' '-A EXCALIBASE-LOGS -i br-logs -j EXCALIBASE-HOST' >> "$WORK/$family.rules"
  done
}
# long_listing: a listing far larger than a pipe holds, after the chains' own lines.
long_listing() { for i in $(seq 40000); do echo "-A DOCKER-USER -s 10.9.$((i % 250)).$((i % 199)) -j RETURN"; done > "$WORK/long"; }
ours() { cat "$WORK/iptables.rules" "$WORK/ip6tables.rules" | grep -c 'EXCALIBASE-'; }
snapshot() { cat "$WORK/iptables.rules" "$WORK/ip6tables.rules"; }
untouched() { [ "$(grep -v EXCALIBASE- "$WORK/iptables.rules")" = "$(printf '%s\n' '-N DOCKER-USER' '-A INPUT -i lo -j ACCEPT' '-A FORWARD -j DOCKER-USER')" ]; }

# The probe: present is read from the whole listing, however long, and a probe that cannot run says present.
fresh
fw_chains_present && fail "an empty firewall reads as holding chains"
fresh; install; long_listing
fw_chains_present || fail "chains in a long listing read as absent"
fresh; touch "$WORK/down"
fw_chains_present || fail "a probe that cannot run reads as no chains"

# A clean start: the run marks the firewall as its own, and takes everything away at the end.
fresh
fw_claim >/dev/null
[ "$FW_OWNED" = 1 ] || fail "a run on a clean firewall does not own it"
grep -qx -- '-N EXCALIBASE-SMOKE' "$WORK/iptables.rules" || fail "no marker chain on a clean start"
install
fw_release
[ "$(ours)" = 0 ] || fail "an owning run left: $(snapshot | grep EXCALIBASE-)"
untouched || fail "the teardown changed rules that are not Excalibase's: $(cat "$WORK/iptables.rules")"

# Chains someone else made: never claimed, never removed, no marker added.
fresh; install; long_listing
before=$(snapshot)
out=$(fw_claim; echo "owned='$FW_OWNED'")
case "$out" in *"owned=''"*) ;; *) fail "a run claimed chains that were there before it: $out" ;; esac
case "$out" in *"they stay"*) ;; *) fail "the run does not say the chains stay: $out" ;; esac
fw_claim >/dev/null; fw_release
[ "$(snapshot)" = "$before" ] || fail "chains that were there before the run were changed"

# A firewall that cannot be read: nothing claimed, nothing removed.
fresh; install; touch "$WORK/down"
before=$(snapshot)
fw_claim >/dev/null; fw_release
[ -z "$FW_OWNED" ] && [ "$(snapshot)" = "$before" ] || fail "an unreadable firewall was claimed or changed"

# A smoke that died left its chains and its marker: the next run removes them and owns the firewall.
fresh; install; echo '-N EXCALIBASE-SMOKE' >> "$WORK/iptables.rules"; long_listing
out=$(fw_claim; echo "owned='$FW_OWNED'")
case "$out" in *"owned='1'"*) ;; *) fail "a dead smoke's chains were not taken over: $out" ;; esac
fw_claim >/dev/null
[ "$(ours)" = 1 ] && grep -qx -- '-N EXCALIBASE-SMOKE' "$WORK/iptables.rules" || fail "after a dead smoke: $(snapshot | grep EXCALIBASE-)"
install; fw_release
[ "$(ours)" = 0 ] || fail "the run after a dead smoke left: $(snapshot | grep EXCALIBASE-)"

# A chain that will not go is said, not passed over.
fresh; fw_claim >/dev/null; install; touch "$WORK/stuck"
out=$(fw_release 2>&1)
case "$out" in *"still"*EXCALIBASE-*) ;; *) fail "chains left by a failed removal are not reported: '$out'" ;; esac

# A stopped run takes down what it made, unless KEEP is set.
stopped() {
  KEEP=$1 DIR=$DIR bash -c '
    set -uo pipefail
    . "$DIR/smoke-cleanup.sh"
    BOOT_SMOKE_DEADLINE=7
    smoke_teardown() { echo "teardown ran"; }
    drains_teardown() { echo "drains teardown ran"; }
    smoke_traps
    kill -'"$2"' $$
    echo "the run went on"' 2>&1
  echo "exit $?"
}
for signal in TERM INT USR1; do
  out=$(stopped "" "$signal")
  case "$out" in *"FAIL boot-smoke"*"teardown ran"*"drains teardown ran"*"exit 1") ;; *) fail "$signal without KEEP: $out" ;; esac
  case "$out" in *"went on"*) fail "the run went on after $signal" ;; esac
  out=$(stopped 1 "$signal")
  case "$out" in *"teardown ran"*|*"went on"*) fail "$signal with KEEP: $out" ;; *"FAIL boot-smoke"*"exit 1") ;; *) fail "$signal with KEEP: $out" ;; esac
done
case "$(stopped "" USR1)" in *"7s deadline"*) ;; *) fail "the deadline is not named" ;; esac

[ "$failed" = 0 ] && echo "smoke-cleanup: ok"
exit "$failed"
