package service

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// SetSitePurger wires the removal of a deleted project's sites.
func (s *ProvisioningService) SetSitePurger(p ProjectSitePurger) { s.sitePurger = p }

func (s *ProvisioningService) purgeProjectSites(ctx context.Context, inst *domain.DatabaseInstance) error {
	removed, err := s.sitePurger.PurgeProjectSites(ctx, inst.ProjectID)
	if err != nil {
		return err
	}
	log.Printf("site purge for %s removed %d sites", inst.ProjectID, removed)
	return nil
}
