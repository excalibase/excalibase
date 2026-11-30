package clientaddr

import "net/netip"

// Network is the part of an address a budget should count: an IPv4 address as it is, an
// IPv6 address as its /64, since one host holds the whole range and could otherwise
// rotate through it for a fresh budget each time. Anything that does not parse is
// returned unchanged, so it still keys on itself.
func Network(address string) string {
	addr, err := netip.ParseAddr(address)
	if err != nil || addr.Is4() || addr.Is4In6() {
		return address
	}
	prefix, err := addr.Prefix(64)
	if err != nil {
		return address
	}
	return prefix.String()
}
