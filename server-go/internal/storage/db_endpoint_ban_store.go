package storage

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// DBBanStore keeps each project's blocked addresses (EXC-923).
type DBBanStore interface {
	// ListDBBans returns the project's bans that are still in force at now.
	ListDBBans(ctx context.Context, projectID string, now time.Time) ([]domain.DBEndpointBan, error)
	// SaveDBBan records a ban, replacing the project's ban on the same address
	// but keeping its hit count.
	SaveDBBan(ctx context.Context, ban domain.DBEndpointBan) (domain.DBEndpointBan, error)
	// DeleteDBBan lifts one ban and reports whether there was one.
	DeleteDBBan(ctx context.Context, projectID, cidr string) (bool, error)
	// DeleteExpiredDBBans drops the project's lapsed bans and returns how many.
	DeleteExpiredDBBans(ctx context.Context, projectID string, now time.Time) (int, error)
	// ProjectsWithExpiredDBBans names the projects holding a lapsed ban.
	ProjectsWithExpiredDBBans(ctx context.Context, now time.Time) ([]string, error)
	// DeleteDBBans forgets every ban of a project; none is fine.
	DeleteDBBans(ctx context.Context, projectID string) error
}
