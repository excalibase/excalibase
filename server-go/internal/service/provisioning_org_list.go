package service

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// orgInstanceReader is a store that reads the databases of some orgs without reading everybody's.
type orgInstanceReader interface {
	FindByOrgs(ctx context.Context, orgIDs []string) ([]*domain.DatabaseInstance, error)
}

// InstancesOfOrgs reads the databases a list for these orgs starts from. A store that cannot narrow the read
// answers every row, so the caller still has to keep only its own.
func (s *ProvisioningService) InstancesOfOrgs(ctx context.Context, orgIDs []string) ([]*domain.DatabaseInstance, error) {
	if reader, ok := s.store.(orgInstanceReader); ok {
		return reader.FindByOrgs(ctx, orgIDs)
	}
	return s.store.FindAll()
}
