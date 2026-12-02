package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// quarantineSharedIPSuffix gives the quarantine pool a sharing key of its own:
// MetalLB shares an address only among Services that agree on the key.
const quarantineSharedIPSuffix = "-quarantine"

// errQuarantinePoolMissing refuses to render an isolated database while no
// quarantine pool is configured: on the default address it would answer where
// its DNS record no longer points, and next to every other tenant.
var errQuarantinePoolMissing = errors.New("the database is isolated but no quarantine address pool is configured (EXCALIBASE_DB_ISOLATION_POOL)")

// UseAddressPools makes every Service render on the pool recorded for its
// project (EXC-921). Without it, or on the default pool, a Service renders as
// it did before.
func (s *DBEndpointService) UseAddressPools(pools storage.DBAddressPoolStore, quarantinePool string) {
	s.pools, s.quarantinePool = pools, quarantinePool
}

// placed puts spec on the project's recorded pool.
func (s *DBEndpointService) placed(ctx context.Context, projectID string, spec k8s.PublicDBServiceSpec) (k8s.PublicDBServiceSpec, error) {
	if s.pools == nil {
		return spec, nil
	}
	pool, err := s.pools.GetDatabaseAddressPool(ctx, projectID)
	if err != nil {
		return spec, fmt.Errorf("read database address pool: %w", err)
	}
	switch pool {
	case domain.DBAddressPoolDefault:
		return spec, nil
	case domain.DBAddressPoolQuarantine:
		if s.quarantinePool == "" {
			return spec, errQuarantinePoolMissing
		}
		spec.AddressPool, spec.SharedIPKey = s.quarantinePool, s.sharedIPKey+quarantineSharedIPSuffix
		return spec, nil
	default:
		return spec, fmt.Errorf("unknown database address pool %q", pool)
	}
}
