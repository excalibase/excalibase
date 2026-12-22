package service

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// projectChangeKind is a kind the engine already treats as routine: one it does
// not know would close the project's realtime sockets.
const projectChangeKind = "project"

// AnnounceAuthInfoChanged tells auth and the engine to drop the /info they
// hold for a project (EXC-1112). Without a bus it does nothing and their cache
// lifetime is what applies.
func (s *ProvisioningService) AnnounceAuthInfoChanged(ctx context.Context, projectID string) {
	if s == nil || s.projectEvents == nil {
		return
	}
	s.projectEvents.PublishPolicyChange(ctx, domain.PolicyChangeEvent{
		ProjectID: projectID,
		Kind:      projectChangeKind,
		Resource:  "auth",
		Op:        domain.OpChangeUpdate,
	})
}
