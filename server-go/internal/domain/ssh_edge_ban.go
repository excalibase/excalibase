package domain

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"
)

// The SSH bastion's port is shared by every tunnel, so its bans after failed
// logins name a source address, not a project (EXC-966). The thresholds are
// the ones the owner approved for EXC-923: 10 failures in 5 minutes, a first
// ban of 15 minutes doubling to 24 hours, a record kept 14 days.

// ErrInvalidSSHEdgeRules marks rules no guard may run with.
var ErrInvalidSSHEdgeRules = errors.New("invalid ssh edge ban rules")

// ipv6HostBits is what one IPv6 host holds: its whole /64.
const ipv6HostBits = 64

// internalSourceRanges reach us only from inside: our pods, nodes and
// services, or carrier-grade NAT. No ban may name them.
var internalSourceRanges = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),     //NOSONAR private range, fixed by design
	netip.MustParsePrefix("172.16.0.0/12"),  //NOSONAR private range, fixed by design
	netip.MustParsePrefix("192.168.0.0/16"), //NOSONAR private range, fixed by design
	netip.MustParsePrefix("100.64.0.0/10"),  //NOSONAR carrier-grade NAT, fixed by design
	netip.MustParsePrefix("fc00::/7"),
}

// InternalSourceRanges returns a copy of the private and carrier-grade NAT
// ranges, which are never a real client of a public port.
func InternalSourceRanges() []netip.Prefix { return slices.Clone(internalSourceRanges) }

// IsInternalSource reports an address no ban may name: a private or
// carrier-grade NAT address, loopback, link-local, multicast or unspecified.
func IsInternalSource(addr netip.Addr) bool {
	addr = addr.Unmap()
	if unreachableSource(addr) != "" {
		return true
	}
	return slices.ContainsFunc(internalSourceRanges, func(prefix netip.Prefix) bool { return prefix.Contains(addr) })
}

// SSHEdgeBanRules decide when an address is banned from the bastion's port.
type SSHEdgeBanRules struct {
	// Threshold failed logins within Window ban the address.
	Threshold int
	Window    time.Duration
	// FirstBan doubles on each repeat while the last ban is still kept, up to MaxBan.
	FirstBan time.Duration
	MaxBan   time.Duration
	// Keep is how long an ended ban is remembered for doubling.
	Keep time.Duration
	// A successful login within ExemptWithin with a key at least ExemptKeyAge
	// old exempts its address until failures exceed ExemptMultiplier times Threshold.
	ExemptKeyAge     time.Duration
	ExemptWithin     time.Duration
	ExemptMultiplier int
	// An address carrying more than GuardPercent of the logins within
	// ExemptWithin, from at least GuardMinUsers users, is never banned: it is a
	// shared proxy or a node, and banning it would cut everyone behind it.
	GuardPercent  int
	GuardMinUsers int
	// NeverBan are the operator's ranges (SSH_BASTION_NEVER_BAN).
	NeverBan []netip.Prefix
}

// DefaultSSHEdgeBanRules are the approved numbers.
func DefaultSSHEdgeBanRules() SSHEdgeBanRules {
	return SSHEdgeBanRules{
		Threshold: 10, Window: 5 * time.Minute, FirstBan: 15 * time.Minute, MaxBan: 24 * time.Hour, Keep: 14 * 24 * time.Hour,
		ExemptKeyAge: 7 * 24 * time.Hour, ExemptWithin: 24 * time.Hour, ExemptMultiplier: 10,
		GuardPercent: 25, GuardMinUsers: 3,
	}
}

// Validate refuses rules that would ban on nothing or never end a ban.
func (r SSHEdgeBanRules) Validate() error {
	switch {
	case r.Threshold < 1, r.ExemptMultiplier < 1, r.GuardMinUsers < 1:
		return fmt.Errorf("%w: threshold, exemption multiplier and guard users must be at least 1", ErrInvalidSSHEdgeRules)
	case r.Window <= 0, r.FirstBan <= 0, r.MaxBan < r.FirstBan, r.Keep <= 0, r.ExemptKeyAge <= 0, r.ExemptWithin <= 0:
		return fmt.Errorf("%w: every duration must be positive and the cap at least the first ban", ErrInvalidSSHEdgeRules)
	case r.GuardPercent < 1 || r.GuardPercent > 100:
		return fmt.Errorf("%w: the guard share is a percentage from 1 to 100", ErrInvalidSSHEdgeRules)
	}
	return nil
}

// SSHEdgeFacts are what an address is judged on.
type SSHEdgeFacts struct {
	// Failures within the window.
	Failures int64
	// QualifyingLogin: a login within ExemptWithin with a key at least ExemptKeyAge old.
	QualifyingLogin bool
	// NetworkLogins and NetworkUsers are the logins from this address within
	// ExemptWithin and their distinct users; TotalLogins are all logins then.
	NetworkLogins int64
	NetworkUsers  int
	TotalLogins   int64
}

// SSHEdgeSkip says why an address is not banned; SSHEdgeBan means it is.
type SSHEdgeSkip string

const (
	SSHEdgeBan                SSHEdgeSkip = ""
	SSHEdgeSkipBelowThreshold SSHEdgeSkip = "below_threshold"
	SSHEdgeSkipNeverBan       SSHEdgeSkip = "never_ban"
	SSHEdgeSkipGuard          SSHEdgeSkip = "guard"
	SSHEdgeSkipExempt         SSHEdgeSkip = "exempt"
)

// Judge decides one address. The order matters: the never-ban list and the
// guard spare an address whatever its failures; the exemption only up to its
// ceiling.
func (r SSHEdgeBanRules) Judge(network netip.Prefix, facts SSHEdgeFacts) SSHEdgeSkip {
	switch {
	case facts.Failures < int64(r.Threshold):
		return SSHEdgeSkipBelowThreshold
	case r.neverBans(network):
		return SSHEdgeSkipNeverBan
	case r.guards(facts):
		return SSHEdgeSkipGuard
	case facts.QualifyingLogin && facts.Failures <= int64(r.Threshold)*int64(r.ExemptMultiplier):
		return SSHEdgeSkipExempt
	}
	return SSHEdgeBan
}

func (r SSHEdgeBanRules) neverBans(network netip.Prefix) bool {
	addr := network.Addr()
	if IsInternalSource(addr) {
		return true
	}
	return slices.ContainsFunc(r.NeverBan, func(prefix netip.Prefix) bool { return prefix.Overlaps(network) })
}

func (r SSHEdgeBanRules) guards(facts SSHEdgeFacts) bool {
	return facts.TotalLogins > 0 && facts.NetworkUsers >= r.GuardMinUsers &&
		facts.NetworkLogins*100 > facts.TotalLogins*int64(r.GuardPercent)
}

// QualifyingKeyAge reports a key old enough at login to exempt its address.
func (r SSHEdgeBanRules) QualifyingKeyAge(keyCreated, login time.Time) bool {
	return login.Sub(keyCreated) >= r.ExemptKeyAge
}

// SSHEdgePreviousBan is the last ban recorded for an address.
type SSHEdgePreviousBan struct {
	Length    time.Duration
	ExpiresAt time.Time
}

// NextBan is the length of a new ban: the first ban, or double the last one
// while it is still kept, never past the cap.
func (r SSHEdgeBanRules) NextBan(previous *SSHEdgePreviousBan, now time.Time) time.Duration {
	if previous == nil || !now.Before(previous.ExpiresAt.Add(r.Keep)) {
		return r.FirstBan
	}
	return min(max(previous.Length*2, r.FirstBan), r.MaxBan)
}

// SSHEdgeNetwork is what a ban and a failure count key on: an IPv4 address
// as itself, an IPv6 address as its /64.
func SSHEdgeNetwork(raw string) (netip.Prefix, error) {
	addr, err := netip.ParseAddr(raw)
	if err != nil || addr.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("%w: %q is not a client address", ErrInvalidDBBan, raw)
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return netip.PrefixFrom(addr, addr.BitLen()), nil
	}
	return addr.Prefix(ipv6HostBits)
}
