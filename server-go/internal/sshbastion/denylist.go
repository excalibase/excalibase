package sshbastion

import (
	"context"
	"net/netip"
	"sync"
	"time"
)

const (
	defaultDenyPullInterval     = 10 * time.Second
	defaultDenySnapshotInterval = 5 * time.Minute
	denyPullTimeout             = 10 * time.Second
	ipv6HostBits                = 64
)

// denyCopy is the bastion's pulled copy of the banned source networks. Host
// entries (an IPv4 /32, an IPv6 /128 or /64) are looked up directly; anything
// wider is scanned, and only an administrator's ban is ever wider.
type denyCopy struct {
	mu           sync.RWMutex
	hosts        map[netip.Prefix]time.Time
	ranges       map[netip.Prefix]time.Time
	cursor       string
	lastSnapshot time.Time
	snapshotted  bool
}

func newDenyCopy() *denyCopy {
	return &denyCopy{hosts: map[netip.Prefix]time.Time{}, ranges: map[netip.Prefix]time.Time{}}
}

// isHostEntry is an entry looked up directly rather than scanned.
func isHostEntry(prefix netip.Prefix) bool {
	return prefix.Bits() == prefix.Addr().BitLen() || (prefix.Addr().Is6() && prefix.Bits() == ipv6HostBits)
}

// denied reports whether addr falls in a ban still in force.
func (s *Server) denied(addr netip.Addr) bool {
	addr = addr.Unmap()
	now := s.now()
	s.deny.mu.RLock()
	defer s.deny.mu.RUnlock()
	if inForce(s.deny.hosts, netip.PrefixFrom(addr, addr.BitLen()), now) {
		return true
	}
	if addr.Is6() && inForce(s.deny.hosts, ipv6Network(addr), now) {
		return true
	}
	for prefix, until := range s.deny.ranges {
		if prefix.Contains(addr) && now.Before(until) {
			return true
		}
	}
	return false
}

// ipv6Network is the /64 one IPv6 host holds.
func ipv6Network(addr netip.Addr) netip.Prefix {
	return netip.PrefixFrom(addr, ipv6HostBits).Masked()
}

// inForce reports a ban on prefix that has not lapsed.
func inForce(table map[netip.Prefix]time.Time, prefix netip.Prefix, now time.Time) bool {
	until, found := table[prefix]
	return found && now.Before(until)
}

// applyDenyPage applies one pull: a snapshot replaces the copy, changes are
// applied in order, and lapsed entries are dropped last, so a change that
// carries a past expiry lifts its ban. A malformed entry is skipped, counted
// and returned, so it is logged once the copy is unlocked.
func (s *Server) applyDenyPage(page DenyPage) (skipped []string) {
	now := s.now()
	s.deny.mu.Lock()
	defer s.deny.mu.Unlock()
	if page.Snapshot {
		s.deny.hosts, s.deny.ranges = map[netip.Prefix]time.Time{}, map[netip.Prefix]time.Time{}
		s.deny.lastSnapshot, s.deny.snapshotted = now, true
	}
	for _, entry := range page.Entries {
		prefix, err := netip.ParsePrefix(entry.CIDR)
		if err != nil || prefix.Masked() != prefix || prefix.Addr().Zone() != "" {
			s.malformedDeny.Add(1)
			skipped = append(skipped, entry.CIDR)
			continue
		}
		table := s.deny.ranges
		if isHostEntry(prefix) {
			table = s.deny.hosts
		}
		table[prefix] = entry.ExpiresAt
	}
	dropLapsed(s.deny.hosts, now)
	dropLapsed(s.deny.ranges, now)
	s.deny.cursor = page.Cursor
	return skipped
}

func dropLapsed(table map[netip.Prefix]time.Time, now time.Time) {
	for prefix, until := range table {
		if !now.Before(until) {
			delete(table, prefix)
		}
	}
}

// nextDenyCursor is the cursor to pull from: none, for a full snapshot, on the
// first pull and whenever the last snapshot is a snapshot interval old.
func (s *Server) nextDenyCursor() string {
	s.deny.mu.RLock()
	defer s.deny.mu.RUnlock()
	if !s.deny.snapshotted || s.now().Sub(s.deny.lastSnapshot) >= s.bans.denySnapshotInterval {
		return ""
	}
	return s.deny.cursor
}

// pullDenyList makes one pull. A failed pull keeps the copy and the cursor,
// and is counted.
func (s *Server) pullDenyList(ctx context.Context) error {
	pullCtx, cancel := context.WithTimeout(ctx, denyPullTimeout)
	defer cancel()
	page, err := s.denySource.DenyAfter(pullCtx, s.nextDenyCursor())
	if err != nil {
		s.failedDenyPulls.Add(1)
		return err
	}
	if skipped := s.applyDenyPage(page); len(skipped) > 0 {
		s.logger.Warn("deny-list entry skipped: not a masked network", "count", len(skipped), "first", logField(skipped[0]))
	}
	return nil
}

// runDenyPull pulls at once and then every interval until ctx ends.
func (s *Server) runDenyPull(ctx context.Context) {
	ticker := time.NewTicker(s.bans.denyPullInterval)
	defer ticker.Stop()
	for {
		if err := s.pullDenyList(ctx); err != nil && ctx.Err() == nil {
			s.logger.Warn("deny-list pull failed; keeping the last copy", "error", logField(err.Error()))
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}
