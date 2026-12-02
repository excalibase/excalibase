package domain

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// Each public database gets an IPv6 address of its own (EXC-925): a /128 from
// the part of the node's /64 that MetalLB may announce. The IPv4 address stays
// shared, one port per database; the IPv6 address is the database's alone.

// ErrInvalidDBIPv6Range marks a configured prefix, pool or node address that
// cannot be used as given.
var ErrInvalidDBIPv6Range = errors.New("invalid database IPv6 range")

// ErrDBIPv6Exhausted is a pool with no free address left.
var ErrDBIPv6Exhausted = errors.New("no free IPv6 address is left for databases; widen the pool or wait for the quarantine")

// DBIPv6ClosedSourceRange keeps a database's IPv6 Service closed when its
// allow-list names only IPv4 sources: RFC 6666's discard-only prefix, which no
// client sends from. An empty list would admit every IPv6 address.
const DBIPv6ClosedSourceRange = "100::/64"

const (
	dbIPv6PrefixBits = 64
	// enumerateBits bounds the pools scanned whole (65536 addresses); a bigger one is drawn from.
	enumerateBits = 16
	randomDraws   = 64
	// reservedAnycastFloor starts the 128 interface ids RFC 2526 reserves for anycast.
	reservedAnycastFloor = ^uint64(0) - 127
)

// DBIPv6Range is the configured /64, the pool inside it and the node's own
// addresses, which are never handed to a database.
type DBIPv6Range struct {
	prefix netip.Prefix
	pool   netip.Prefix
	skip   map[netip.Addr]bool
}

// ParseDBIPv6Range validates the configuration; anything but a global /64 is refused.
func ParseDBIPv6Range(prefix, pool string, nodeAddresses []string) (DBIPv6Range, error) {
	parsedPrefix, err := parseIPv6Prefix(prefix)
	if err != nil {
		return DBIPv6Range{}, err
	}
	if parsedPrefix.Bits() != dbIPv6PrefixBits || !parsedPrefix.Addr().IsGlobalUnicast() {
		return DBIPv6Range{}, fmt.Errorf("%w: %q must be the node's global /64", ErrInvalidDBIPv6Range, prefix)
	}
	parsedPool, err := parseIPv6Prefix(pool)
	if err != nil {
		return DBIPv6Range{}, err
	}
	if parsedPool.Bits() < dbIPv6PrefixBits || !parsedPrefix.Contains(parsedPool.Addr()) {
		return DBIPv6Range{}, fmt.Errorf("%w: pool %q is not inside %s", ErrInvalidDBIPv6Range, pool, parsedPrefix)
	}
	skip, err := nodeSkips(parsedPrefix, nodeAddresses)
	if err != nil {
		return DBIPv6Range{}, err
	}
	return DBIPv6Range{prefix: parsedPrefix, pool: parsedPool, skip: skip}, nil
}

func parseIPv6Prefix(text string) (netip.Prefix, error) {
	parsed, err := netip.ParsePrefix(strings.TrimSpace(text))
	if err != nil || !parsed.Addr().Is6() || parsed.Addr().Is4In6() || parsed.Addr().Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("%w: %q is not an IPv6 CIDR", ErrInvalidDBIPv6Range, text)
	}
	if parsed.Masked() != parsed {
		return netip.Prefix{}, fmt.Errorf("%w: %q has host bits set", ErrInvalidDBIPv6Range, text)
	}
	return parsed, nil
}

// nodeSkips is the node's own addresses plus ::0 and ::1 of the /64, which a
// router or the node itself answers for.
func nodeSkips(prefix netip.Prefix, nodeAddresses []string) (map[netip.Addr]bool, error) {
	base := prefix.Addr()
	skip := map[netip.Addr]bool{base: true, base.Next(): true}
	for _, raw := range nodeAddresses {
		addr, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err != nil || !prefix.Contains(addr) {
			return nil, fmt.Errorf("%w: node address %q is not inside %s", ErrInvalidDBIPv6Range, raw, prefix)
		}
		skip[addr] = true
	}
	return skip, nil
}

// Configured reports whether a range was set at all.
func (r DBIPv6Range) Configured() bool { return r.pool.IsValid() }

// Pool is the pool's CIDR, as MetalLB announces it.
func (r DBIPv6Range) Pool() netip.Prefix { return r.pool }

// Contains reports whether addr may be handed to a database.
func (r DBIPv6Range) Contains(addr netip.Addr) bool {
	return r.pool.IsValid() && r.pool.Contains(addr) && !r.skip[addr] && interfaceID(addr) < reservedAnycastFloor
}

// Pick chooses a free address at random, so the order databases were created
// in cannot be read off their addresses. random returns a uniform uint64.
func (r DBIPv6Range) Pick(used map[netip.Addr]bool, random func() uint64) (netip.Addr, error) {
	if !r.Configured() {
		return netip.Addr{}, fmt.Errorf("%w: no pool is configured", ErrInvalidDBIPv6Range)
	}
	hostBits := 128 - r.pool.Bits()
	if hostBits <= enumerateBits {
		return r.pickFromAll(used, uint64(1)<<hostBits, random)
	}
	return r.pickByDrawing(used, hostBits, random)
}

func (r DBIPv6Range) pickFromAll(used map[netip.Addr]bool, size uint64, random func() uint64) (netip.Addr, error) {
	free := make([]netip.Addr, 0, size)
	for offset := uint64(0); offset < size; offset++ {
		candidate := r.at(offset)
		if r.Contains(candidate) && !used[candidate] {
			free = append(free, candidate)
		}
	}
	if len(free) == 0 {
		return netip.Addr{}, ErrDBIPv6Exhausted
	}
	return free[random()%uint64(len(free))], nil
}

func (r DBIPv6Range) pickByDrawing(used map[netip.Addr]bool, hostBits int, random func() uint64) (netip.Addr, error) {
	mask := ^uint64(0)
	if hostBits < 64 {
		mask = uint64(1)<<hostBits - 1
	}
	for range randomDraws {
		candidate := r.at(random() & mask)
		if r.Contains(candidate) && !used[candidate] {
			return candidate, nil
		}
	}
	return netip.Addr{}, ErrDBIPv6Exhausted
}

// at is the pool's base address plus offset, inside the low 64 bits.
func (r DBIPv6Range) at(offset uint64) netip.Addr {
	bytes := r.pool.Addr().As16()
	low := binary.BigEndian.Uint64(bytes[8:]) | offset
	binary.BigEndian.PutUint64(bytes[8:], low)
	return netip.AddrFrom16(bytes)
}

func interfaceID(addr netip.Addr) uint64 {
	bytes := addr.As16()
	return binary.BigEndian.Uint64(bytes[8:])
}

// DBIPv6ServiceSourceRanges is what a database's IPv6 Service admits, given the
// ranges its IPv4 Service carries: nothing listed admits every address on both
// families, as before; a list keeps only its IPv6 entries, and a list with
// none keeps IPv6 closed rather than open to everyone.
func DBIPv6ServiceSourceRanges(ranges []string, enforced bool) []string {
	if !enforced || len(ranges) == 0 {
		return nil
	}
	ipv6 := make([]string, 0, len(ranges))
	for _, source := range ranges {
		if prefix, err := netip.ParsePrefix(source); err == nil && prefix.Addr().Is6() {
			ipv6 = append(ipv6, source)
		}
	}
	if len(ipv6) == 0 {
		return []string{DBIPv6ClosedSourceRange}
	}
	return ipv6
}
