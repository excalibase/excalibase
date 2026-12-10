package service

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// WithdrawPreviewDatabase takes a running preview's reach to the project's database now (EXC-660), not at its next deploy.
func (s *AppDeployService) WithdrawPreviewDatabase(ctx context.Context, projectID string, preview *apphost.App) error {
	namespace, err := s.namespaceFor(projectID)
	if err != nil {
		return err
	}
	return s.runtime.WithdrawPreviewDatabase(ctx, namespace, preview.ID, preview.Name)
}
