package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// announcedOrigins is the CORS list as deploys change it. A change is announced, as one made on the CORS endpoints
// is, so auth reads /info again instead of waiting out its cache (EXC-1128). The engine does not yet: it treats this kind
// of change as routine (EXC-1210).
type announcedOrigins struct {
	apppreviews.Origins
	changes *service.ProvisioningService
}

func (a announcedOrigins) AddCorsOrigin(ctx context.Context, projectID, origin, owner string) (bool, []string, error) {
	added, origins, err := a.Origins.AddCorsOrigin(ctx, projectID, origin, owner)
	if err == nil && added {
		a.changes.AnnounceAuthInfoChanged(ctx, projectID)
	}
	return added, origins, err
}

func (a announcedOrigins) ReleaseAppCorsOrigins(ctx context.Context, projectID, owner string) ([]string, error) {
	released, err := a.Origins.ReleaseAppCorsOrigins(ctx, projectID, owner)
	if err == nil && len(released) > 0 {
		a.changes.AnnounceAuthInfoChanged(ctx, projectID)
	}
	return released, err
}
