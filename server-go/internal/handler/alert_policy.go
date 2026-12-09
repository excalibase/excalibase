package handler

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// alertPolicy is what the policies say about the databases of the caller's orgs, read once for the request. With
// no list the policies have no say and the role scoping decides.
type alertPolicy struct {
	list  policyctx.ProjectList
	homes map[string]storage.DatabaseHome
}

// readAlertPolicy reads the caller's grants and the home of every database once. Either failing is an error.
func (h *AlertHandler) readAlertPolicy(ctx context.Context, user *domain.User) (alertPolicy, error) {
	if policyctx.From(ctx) == nil {
		return alertPolicy{}, nil
	}
	_, list, err := callerOrgs(ctx, h.orgs, user.ID)
	if err != nil || list == nil {
		return alertPolicy{}, err
	}
	homes, err := databaseHomesFor(ctx, list, h.homes)
	return alertPolicy{list: list, homes: homes}, err
}

// allows is whether the policies let the caller read the alerts of the database: they must reach its project and
// allow the alert read on that database. An alert whose project is no database of the caller's orgs is hidden.
func (p alertPolicy) allows(databaseKey string) bool {
	home, placed := p.homes[databaseKey]
	return placed && p.list.Allows(home.OrgID, home.ContainerID, "", authz.ProjectGet) &&
		p.list.Allows(home.OrgID, home.ContainerID, databaseKey, authz.MonitoringGetAlerts)
}
