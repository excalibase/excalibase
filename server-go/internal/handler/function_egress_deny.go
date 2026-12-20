package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"time"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

const egressLookupTimeout = 3 * time.Second

// errEgressHostIsOurs refuses an allowlist entry that points at the install's own servers.
var errEgressHostIsOurs = errors.New("an allowlisted host points at an address of this platform, which functions cannot reach")

// egressDenyList is the install's own ranges plus the resolver the save-time check uses (nil: the system's).
type egressDenyList struct {
	cidrs  []string
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
}

// SetRuntimeExtraDeny names the install's own off-cluster ranges (nodes, load balancers). They go into
// every runtime's network fence, and an allowlist that names them is refused at save.
func (h *FunctionHandler) SetRuntimeExtraDeny(cidrs []string) {
	h.egressDeny.cidrs = append([]string(nil), cidrs...)
}

// SetEgressLookup replaces the resolver the save-time check uses (tests).
func (h *FunctionHandler) SetEgressLookup(lookup func(ctx context.Context, host string) ([]netip.Addr, error)) {
	h.egressDeny.lookup = lookup
}

func lookupIPv4(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
}

// refuseInstallHosts is the second line only, so a customer gets a clear message at save: an IP literal
// inside the install's ranges, or a name that resolves into them now. DNS can change after this answer
// (and a wildcard cannot be resolved at all), so the real control is the network fence, which denies the
// same ranges whatever a name resolves to. A name that does not resolve is not refused here.
func (h *FunctionHandler) refuseInstallHosts(ctx context.Context, hosts []string) error {
	prefixes := h.runtimeExtraDenyPrefixes()
	if len(prefixes) == 0 {
		return nil
	}
	lookup := h.egressDeny.lookup
	if lookup == nil {
		lookup = lookupIPv4
	}
	for _, destination := range edgefn.EgressDestinations(hosts) {
		for _, addr := range destinationAddrs(ctx, lookup, destination) {
			if inPrefixes(prefixes, addr) {
				log.Printf("WARN: egress allowlist entry %q is inside the install's deny list", destination.Host)
				return fmt.Errorf("%w (port %d)", errEgressHostIsOurs, destination.Port)
			}
		}
	}
	return nil
}

// destinationAddrs is the address an entry names, or what its name resolves to now. A wildcard, and a name
// that does not resolve, give none.
func destinationAddrs(ctx context.Context, lookup func(context.Context, string) ([]netip.Addr, error), destination edgefn.EgressDestination) []netip.Addr {
	if destination.Addr.IsValid() {
		return []netip.Addr{destination.Addr}
	}
	if destination.Wildcard {
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, egressLookupTimeout)
	defer cancel()
	found, err := lookup(lookupCtx, destination.Host)
	if err != nil {
		return nil
	}
	return found
}

func (h *FunctionHandler) runtimeExtraDenyPrefixes() []netip.Prefix {
	prefixes := make([]netip.Prefix, 0, len(h.egressDeny.cidrs))
	for _, cidr := range h.egressDeny.cidrs {
		if prefix, err := netip.ParsePrefix(cidr); err == nil {
			prefixes = append(prefixes, prefix)
		}
	}
	return prefixes
}

func inPrefixes(prefixes []netip.Prefix, addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}
