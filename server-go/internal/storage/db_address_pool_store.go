package storage

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ErrNoDatabaseEndpointRow is returned when a pool is set for a project that
// has never held a public endpoint: there is no Service to move.
var ErrNoDatabaseEndpointRow = errors.New("the project has no public database endpoint")

// ErrDBAddressPoolInUse is returned when a project is put on the quarantine
// pool while another project already is: the quarantine address is for one
// database at a time, so a flood against it never lands next to a second tenant.
var ErrDBAddressPoolInUse = errors.New("another database is already on the quarantine address")

// DBAddressPoolStore records which address pool a project's database Services
// sit on (EXC-921). A project with no row reads as the default pool.
type DBAddressPoolStore interface {
	GetDatabaseAddressPool(ctx context.Context, projectID string) (domain.DBAddressPool, error)
	// SetDatabaseAddressPool puts the project on the pool. Putting it on the
	// quarantine pool while another project is there is ErrDBAddressPoolInUse,
	// decided atomically with the write.
	SetDatabaseAddressPool(ctx context.Context, projectID string, pool domain.DBAddressPool) error
	// ListIsolatedDatabases names every project on the quarantine pool.
	ListIsolatedDatabases(ctx context.Context) ([]string, error)
}
