package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// readPoolFailed wraps a failed read of a project's address pool.
const readPoolFailed = "read database address pool: %w"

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
func (s *DBEndpointService) UseAddressPools(pools storage.DBAddressPoolStore, quarantinePool, defaultPool string) {
	s.pools, s.quarantinePool, s.defaultPool = pools, quarantinePool, defaultPool
}

// UseQuarantineAddress names the isolation's address, so a name's own A record
// is never written from a Service still answering on it (EXC-925).
func (s *DBEndpointService) UseQuarantineAddress(address string) { s.quarantineAddress = address }

// UseIsolationDNS lets a teardown remove the record an isolated database
// left in the zone (EXC-921).
func (s *DBEndpointService) UseIsolationDNS(records DBHostRecords) { s.isolationDNS = records }

// clearIsolationRecord removes the project's own DNS record when it is on the
// quarantine pool, so deleting an isolated project leaves nothing behind.
func (s *DBEndpointService) clearIsolationRecord(ctx context.Context, projectID string) error {
	if s.pools == nil || s.isolationDNS == nil {
		return nil
	}
	pool, err := s.pools.GetDatabaseAddressPool(ctx, projectID)
	if err != nil {
		return fmt.Errorf(readPoolFailed, err)
	}
	if pool != domain.DBAddressPoolQuarantine {
		return nil
	}
	host, err := domain.DBEndpointHost(projectID, s.domainSuffix)
	if err != nil {
		return err
	}
	if err := s.isolationDNS.ClearHost(ctx, host); err != nil {
		return fmt.Errorf("remove the record of %s: %w", host, err)
	}
	return nil
}

// placed puts spec on the project's recorded pool.
func (s *DBEndpointService) placed(ctx context.Context, projectID string, spec k8s.PublicDBServiceSpec) (k8s.PublicDBServiceSpec, error) {
	if s.pools == nil {
		return spec, nil
	}
	pool, err := s.pools.GetDatabaseAddressPool(ctx, projectID)
	if err != nil {
		return spec, fmt.Errorf(readPoolFailed, err)
	}
	switch pool {
	case domain.DBAddressPoolDefault:
		// MetalLB moves a Service only when its annotation names a different
		// pool, so the default pool is named, never left off.
		spec.AddressPool = s.defaultPool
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
