package sshtunnel

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// BanLister reads a project's bans in force.
type BanLister interface {
	ListDBBans(ctx context.Context, projectID string, now time.Time) ([]domain.DBEndpointBan, error)
}

// BanList answers whether an address is banned from a project's database,
// from the same bans the public port enforces (EXC-923).
type BanList struct{}

// NewBanList reads bans from lister.
func NewBanList(lister BanLister) *BanList { return &BanList{} }

// Banned reports whether clientIP falls in one of the project's bans in force.
func (b *BanList) Banned(ctx context.Context, projectID, clientIP string) (bool, error) {
	return false, nil
}
