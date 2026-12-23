package service

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// diskGrowFailed reports a database whose bigger disk the server could not give (EXC-1191): while its copy
// restarts it cannot start. A claim read that fails says nothing: it is a warning, never a reason to fail the read.
func (s *ProvisioningService) diskGrowFailed(ctx context.Context, inst *domain.DatabaseInstance, selector string) bool {
	failed, err := s.k8sClient.DiskGrowthFailed(ctx, inst.Namespace, selector)
	if err != nil {
		log.Printf("WARN: read the disk growth of %s: %v", inst.ProjectID, err)
		return false
	}
	return failed
}
