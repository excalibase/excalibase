# Sourced by boot-smoke.sh: what a smoke run may remove from the host when it ends.
# The host firewall's chains and jumps are the host's, not the compose project's: a run removes them
# only when it owns them. Needs from boot-smoke.sh: DOCKER FW_IMAGE.

fw_run() { $DOCKER run --rm --user 0 --net=host --cap-add NET_ADMIN --entrypoint sh "$FW_IMAGE" -c "$1" 2>/dev/null; }
fw_chains_present() { fw_run 'iptables -w -S; ip6tables -w -S' | grep -q 'EXCALIBASE-'; }
fw_remove() {
  fw_run 'for ipt in iptables ip6tables; do
    for hook in INPUT FORWARD DOCKER-USER; do
      $ipt -w -S $hook | grep -- "-j EXCALIBASE-" | sed "s/^-A/-D/" | while read -r rule; do $ipt -w $rule; done
    done
    for chain in $($ipt -w -S | sed -n "s/^-N \(EXCALIBASE-[A-Z]*\)$/\1/p"); do $ipt -w -F $chain; $ipt -w -X $chain; done
  done' >/dev/null
}
# fw_claim: at the start, decides whether this run owns the chains (FW_OWNED).
fw_claim() {
  if fw_chains_present; then FW_OWNED=; echo "info: host firewall chains were here before this run: they stay"; else FW_OWNED=1; fi
}
# fw_release: at the end, removes the chains of a run that owns them.
fw_release() { [ -z "${FW_OWNED:-}" ] || fw_remove; }
