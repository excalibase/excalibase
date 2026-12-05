package dbguard

import (
	"net/netip"
	"slices"
)

// builtinProtected are ranges no ban may name beside what the operator adds:
// the addresses of our own pods, nodes and services, which reach a database as
// private or carrier-grade NAT addresses.
var builtinProtected = mustPrefixes([]string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7"}) //NOSONAR protected range, fixed by design

// Skip says why a candidate was not banned.
type Skip string

const (
	// SkipProtected: our edge, a Cloudflare address, or a range the operator protects.
	SkipProtected Skip = "protected"
	// SkipUnreachable: not an address a client can reach a public port from.
	SkipUnreachable Skip = "unreachable"
	// SkipNotEnforced: the owner's allow-list wins, or the install is host-only.
	SkipNotEnforced   Skip = "not-enforced"
	SkipNotPublic     Skip = "not-public"
	SkipAlreadyBanned Skip = "already-banned"
	SkipBusy          Skip = "busy"
	SkipListFull      Skip = "list-full"
)

// protectedBy names the rule that spares an address, or "" when none does.
func (d *Detector) protectedBy(address netip.Addr) Skip {
	if slices.Contains(d.edge, address) || slices.Contains(d.ownNodes, address) {
		return SkipProtected
	}
	for _, group := range [][]netip.Prefix{cloudflareRanges, d.settings.Protected} {
		for _, prefix := range group {
			if prefix.Contains(address) {
				return SkipProtected
			}
		}
	}
	for _, prefix := range builtinProtected {
		if prefix.Contains(address) {
			return SkipUnreachable
		}
	}
	return ""
}
