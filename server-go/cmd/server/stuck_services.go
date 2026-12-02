package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/handler"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// appDeleter and siteDeleter are the normal teardown of an app and of a site.
type appDeleter interface {
	DeleteApp(ctx context.Context, projectID, appID string, confirmDeleteDisk bool) error
}

type siteDeleter interface {
	Delete(ctx context.Context, projectID, id string) error
}

// stuckServiceRemover removes what a stuck container still holds through each service's own
// teardown, so Workers, hostnames, pods and disks go the way a person's delete takes them.
type stuckServiceRemover struct {
	apps  appDeleter
	sites siteDeleter
}

var (
	_ handler.StuckServiceRemover    = stuckServiceRemover{}
	_ handler.ContainerTeardownStore = (*pgstore.Store)(nil)
)

func (r stuckServiceRemover) DeleteApp(ctx context.Context, projectID, appID string, confirmDeleteDisk bool) error {
	return r.apps.DeleteApp(ctx, projectID, appID, confirmDeleteDisk)
}

func (r stuckServiceRemover) DeleteSite(ctx context.Context, projectID, siteID string) error {
	return r.sites.Delete(ctx, projectID, siteID)
}
