package main

import (
	"context"
	"net/http"

	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// newOrgGuard refuses to start compute for an organisation whose owner the
// admin console abuse-suspended (EXC-843). The suspension list is read on use:
// with two or more replicas on every check, so every guard is told how many there are (EXC-916).
func newOrgGuard(replicas int, instances storage.InstanceStore, sqlStore storage.PlatformStore) *orgguard.Guard {
	return orgguard.New(instances, func(ctx context.Context) (map[string]bool, error) {
		return pgstore.NewAdminConsole(sqlStore.DB()).OwnerSuspendedOrgs(ctx)
	}).WithSuspendedOrg(func(ctx context.Context, orgID string) (bool, error) {
		return pgstore.NewAdminConsole(sqlStore.DB()).OrgOwnerSuspended(ctx, orgID)
	}).WithSuspendedUsers(func(ctx context.Context) (map[string]bool, error) {
		return pgstore.NewAdminConsole(sqlStore.DB()).SuspendedUsers(ctx)
	}).WithContainers(containerFinderOf(sqlStore)).WithReplicas(replicas)
}

// projectAccess binds the path project to the caller, then refuses a write on
// the project of a suspended owner's org (EXC-845) and a container write on
// a limited owner's project (EXC-899).
func projectAccess(store storage.InstanceStore, orgs storage.OrgStore, d *handlerDeps) []func(http.Handler) http.Handler {
	return []func(http.Handler) http.Handler{
		custommw.RequireProjectAccess(store, orgs, containerAccessOptions(d)...),
		custommw.RefuseSuspendedWrites(d.orgGuard),
		custommw.RequireVerifiedForContainers(d.trustGate),
	}
}
