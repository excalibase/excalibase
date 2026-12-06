# Sourced by boot-smoke.sh: what a smoke run may remove from the host when it ends or is stopped.
# The host firewall's chains and jumps are the host's, not the compose project's. A run that starts on a
# firewall without them makes an empty marker chain, and only a firewall carrying that marker is ever
# cleared: by the run that made it, or by the next run when that one died. Chains without the marker
# belong to something else and are never touched.
# Needs from boot-smoke.sh: DOCKER FW_IMAGE, and smoke_teardown and drains_teardown for a stopped run.

FW_MARKER=EXCALIBASE-SMOKE

fw_run() { $DOCKER run --rm --user 0 --net=host --cap-add NET_ADMIN --entrypoint sh "$FW_IMAGE" -c "$1" 2>/dev/null; }
# The listing is read whole before it is matched: with pipefail, a grep that stops at its first match
# breaks the engine's pipe and the pipeline fails as if nothing was there.
fw_listing() { fw_run 'iptables -w -S && ip6tables -w -S'; }
# A firewall that cannot be read counts as holding chains, and as not marked: it is left alone.
fw_chains_present() { local out; out=$(fw_listing) || return 0; grep -q 'EXCALIBASE-' <<< "$out"; }
fw_marked() { local out; out=$(fw_listing) || return 1; grep -qx -- "-N $FW_MARKER" <<< "$out"; }
# Every jump first, then every chain flushed, then every chain deleted: a chain another one jumps to
# cannot be deleted before that one is empty.
fw_remove() {
  fw_run 'for ipt in iptables ip6tables; do
    for hook in INPUT FORWARD DOCKER-USER; do
      $ipt -w -S $hook | grep -- "-j EXCALIBASE-" | sed "s/^-A/-D/" | while read -r rule; do $ipt -w $rule; done
    done
    chains=$($ipt -w -S | sed -n "s/^-N \(EXCALIBASE-[A-Z]*\)$/\1/p")
    for chain in $chains; do $ipt -w -F $chain; done
    for chain in $chains; do $ipt -w -X $chain; done
  done' >/dev/null
  if fw_chains_present; then
    echo "info: host firewall chains are still here after their removal: $(fw_listing | grep -- '-N EXCALIBASE-' | sort -u | tr '\n' ' ')"
  fi
}
# fw_claim: at the start, decides whether this run owns the chains (FW_OWNED).
fw_claim() {
  FW_OWNED=
  if fw_marked; then
    echo "info: a smoke that did not finish left its host firewall chains: removed"
    fw_remove
    fw_run "iptables -w -N $FW_MARKER"
    FW_OWNED=1
  elif fw_chains_present; then
    echo "info: host firewall chains were here before this run: they stay"
  elif fw_run "iptables -w -N $FW_MARKER"; then
    FW_OWNED=1
  fi
}
# fw_release: at the end, removes the chains of a run that owns them, the marker with them.
fw_release() { [ -z "${FW_OWNED:-}" ] || fw_remove; }

# A run that is stopped (its deadline, an interrupt, a cancelled job) takes down what it made, unless KEEP is set.
smoke_stopped() {
  trap '' USR1 INT TERM
  echo "FAIL boot-smoke $1"
  [ -n "${KEEP:-}" ] || { smoke_teardown; drains_teardown; }
  exit 1
}
smoke_traps() {
  trap 'smoke_stopped "passed its ${BOOT_SMOKE_DEADLINE}s deadline"' USR1
  trap 'smoke_stopped "was interrupted"' INT TERM
}
