package storage

import (
	"context"
	"net/netip"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// DBIPv6AddressStore holds each public database's own IPv6 address (EXC-925).
// An address is held by one project at a time, and a released one sits in
// quarantine before it is handed out again, as a released port does: a client
// still dialling it must not reach a stranger's database.
type DBIPv6AddressStore interface {
	// AllocateDatabaseIPv6 returns the project's address, taking a free one
	// from ipv6Range the first time.
	AllocateDatabaseIPv6(ctx context.Context, projectID string, ipv6Range domain.DBIPv6Range, quarantine time.Duration) (netip.Addr, error)
	// GetDatabaseIPv6 is the project's address; held is false when it has none.
	GetDatabaseIPv6(ctx context.Context, projectID string) (address netip.Addr, held bool, err error)
	// ReleaseDatabaseIPv6 frees the address into quarantine; none held is a no-op.
	ReleaseDatabaseIPv6(ctx context.Context, projectID string, releasedAt time.Time) error
}
