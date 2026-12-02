package service

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// awaitServices waits until every public Service of the project answers on
// the pool's address and returns it: the quarantine address itself, or for
// the default pool any assigned address but the quarantine one.
func (s *DBIsolationService) awaitServices(ctx context.Context, inst *domain.DatabaseInstance, pool domain.DBAddressPool) (string, error) {
	names, err := s.publicServiceNames(ctx, inst)
	if err != nil {
		return "", err
	}
	var address string
	for _, name := range names {
		if address, err = s.awaitAddress(ctx, inst.Namespace, name, pool); err != nil {
			return "", err
		}
	}
	return address, nil
}

// publicServiceNames are the project's Services that exist: the primary's
// always, the Mongo gateway's and the read address's when present.
func (s *DBIsolationService) publicServiceNames(ctx context.Context, inst *domain.DatabaseInstance) ([]string, error) {
	kube := s.endpoints.kube
	names := []string{publicServiceName(inst)}
	optional := []string{domain.DBReadAddressServiceName(inst.ProjectID, inst.DBType)}
	if inst.DocumentDB {
		optional = append(optional, domain.DBEndpointMongoServiceName(inst.ProjectID))
	}
	for _, name := range optional {
		exists, err := kube.PublicDBServiceExists(ctx, inst.Namespace, name)
		if err != nil {
			return nil, fmt.Errorf("confirm database endpoint: %w", err)
		}
		if exists {
			names = append(names, name)
		}
	}
	return names, nil
}

func (s *DBIsolationService) awaitAddress(ctx context.Context, namespace, name string, pool domain.DBAddressPool) (string, error) {
	deadline := time.Now().Add(s.addressTimeout)
	for {
		address, err := s.endpoints.kube.PublicDBServiceAddress(ctx, namespace, name)
		if err != nil {
			return "", err
		}
		if s.onPool(address, pool) {
			return address, nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("%w: %s answers on %q", ErrDBIsolationNotObserved, name, address)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(s.addressPoll):
		}
	}
}

func (s *DBIsolationService) onPool(address string, pool domain.DBAddressPool) bool {
	if pool == domain.DBAddressPoolQuarantine {
		return address == s.address
	}
	return address != "" && address != s.address
}

// SingleHostIsolation is the same API on a single Docker or Podman host,
// which has one address and no pools: it says so and changes nothing.
type SingleHostIsolation struct{}

var _ DBIsolationAPI = SingleHostIsolation{}

func NewSingleHostIsolation() SingleHostIsolation { return SingleHostIsolation{} }

func (SingleHostIsolation) Status(context.Context) (DBIsolationStatus, error) {
	return DBIsolationStatus{Mode: DBIsolationModeHostOnly, Reason: errHostOnly.Error(), Isolated: []string{}}, nil
}

func (SingleHostIsolation) Isolate(context.Context, string) (DBIsolationResult, error) {
	return DBIsolationResult{}, isolationUnavailable(errHostOnly)
}

func (SingleHostIsolation) Restore(context.Context, string) (DBIsolationResult, error) {
	return DBIsolationResult{}, isolationUnavailable(errHostOnly)
}
