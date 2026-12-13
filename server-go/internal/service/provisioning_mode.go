package service

import "github.com/excalibase/provisioning-poc/internal/domain"

// deploymentMode is the mode new projects are created in.
func (s *ProvisioningService) deploymentMode() domain.DeploymentMode {
	if s.defaultDeploymentMode == "" {
		return domain.ModeK8s
	}
	return s.defaultDeploymentMode
}
