package sshtunnel

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// BanLister reads a project's bans in force.
type BanLister interface {
	ListDBBans(ctx context.Context, projectID string, now time.Time) ([]domain.DBEndpointBan, error)
}

// BanList answers whether an address is banned from a project's database,
// from the same bans the public port enforces (EXC-923). A tunnel reaches the
// database from inside the cluster, past the port's own filter, so the bans
// are applied here instead.
type BanList struct {
	lister BanLister
	now    func() time.Time
}

// NewBanList reads bans from lister.
func NewBanList(lister BanLister) *BanList { return &BanList{lister: lister, now: time.Now} }

// Banned reports whether clientIP falls in one of the project's bans in force.
// A read that fails, or an address that does not parse, is an error.
func (b *BanList) Banned(ctx context.Context, projectID, clientIP string) (bool, error) {
	addr, err := netip.ParseAddr(clientIP)
	if err != nil {
		return false, fmt.Errorf("ssh bans: client address: %w", err)
	}
	addr = addr.Unmap()
	now := b.now()
	bans, err := b.lister.ListDBBans(ctx, projectID, now)
	if err != nil {
		return false, fmt.Errorf("ssh bans: %w", err)
	}
	for _, ban := range bans {
		prefix, err := netip.ParsePrefix(ban.CIDR)
		if err == nil && ban.Active(now) && prefix.Contains(addr) {
			return true, nil
		}
	}
	return false, nil
}
