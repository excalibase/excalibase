package handler

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// errPoliciesUnreadable is the answer to a list the policies filter when their grants cannot be read.
const errPoliciesUnreadable = "could not read the access policies; try again"

// writeListError answers a list that could not be built: 503 when the policies could not be read, so a store
// outage is never a shorter list, and the list's own status otherwise.
func writeListError(w http.ResponseWriter, err error, status int, message string) {
	if errors.Is(err, policyctx.ErrUnreadable) {
		w.Header().Set(headerRetryAfter, "5")
		httpError(w, errPoliciesUnreadable, http.StatusServiceUnavailable)
		return
	}
	httpError(w, message, status)
}

// orgIDsInOrder is the ids of the orgs, in the order given.
func orgIDsInOrder(orgs []*domain.Org) []string {
	ids := make([]string, 0, len(orgs))
	for _, org := range orgs {
		ids = append(ids, org.ID)
	}
	return ids
}

// callerOrgs is the orgs the caller is in and what the policies say about the projects of them, read once for the
// request. Without policies in play the list is nil and every project passes.
func callerOrgs(ctx context.Context, src membership.OrgLister, userID string) ([]*domain.Org, policyctx.ProjectList, error) {
	orgs, err := membership.OrgsOf(ctx, src, userID)
	if err != nil {
		return nil, nil, err
	}
	list, err := policyctx.ListPolicy(ctx, userID, orgIDsInOrder(orgs))
	return orgs, list, err
}

// DatabaseHomes says which container and org hold each database, for every database at once.
type DatabaseHomes = storage.DatabaseHomeReader

// databaseHomesFor is the homes of the databases a list the policies filter is decided by: nothing is read
// while they have no say, and a list that cannot be placed is policyctx.ErrUnreadable.
func databaseHomesFor(ctx context.Context, list policyctx.ProjectList, homes DatabaseHomes) (map[string]storage.DatabaseHome, error) {
	if list == nil {
		return nil, nil
	}
	if homes == nil {
		return nil, policyctx.ErrUnreadable
	}
	read, err := homes.DatabaseHomes(ctx)
	if err != nil {
		return nil, policyctx.ErrUnreadable
	}
	return read, nil
}

// mayListDatabase is whether the policies let the caller see the database; a database with no home is hidden.
func mayListDatabase(list policyctx.ProjectList, homes map[string]storage.DatabaseHome, databaseKey string) bool {
	if list == nil {
		return true
	}
	home, placed := homes[databaseKey]
	return placed && list.Allows(home.OrgID, home.ContainerID, databaseKey, authz.DatabaseGet)
}

// SetDatabaseHomes wires the read a list the policies filter needs to place each database in its container.
func (h *ProvisioningHandler) SetDatabaseHomes(homes DatabaseHomes) { h.homes = homes }

// visibleInstances is the databases of the caller's orgs that the policies, where they have a say, let them see.
// A person's orgs or grants that cannot be read are an error, never a shorter list.
// Only the rows of those orgs are read; the filter below still decides about every one of them.
func (h *ProvisioningHandler) visibleInstances(ctx context.Context, userID string, read func([]string) ([]*domain.DatabaseInstance, error)) ([]*domain.DatabaseInstance, error) {
	orgs, list, err := callerOrgs(ctx, h.orgStore, userID)
	if err != nil {
		if errors.Is(err, policyctx.ErrUnreadable) {
			return nil, err
		}
		return []*domain.DatabaseInstance{}, nil // a failed lookup of the caller's orgs lists nothing, as it always did
	}
	homes, err := databaseHomesFor(ctx, list, h.homes)
	if err != nil {
		return nil, err
	}
	inOrg := make(map[string]bool, len(orgs))
	ids := make([]string, 0, len(orgs))
	for _, org := range orgs {
		inOrg[org.ID] = true
		ids = append(ids, org.ID)
	}
	all, err := read(ids)
	if err != nil {
		return nil, err
	}
	token := auth.GetToken(ctx)
	kept := []*domain.DatabaseInstance{}
	for _, inst := range all {
		if inOrg[inst.OrgID] && auth.TokenBoundToProject(token, inst.ProjectID) && mayListDatabase(list, homes, inst.ProjectID) {
			kept = append(kept, inst)
		}
	}
	return kept, nil
}

// boundKeyNames is whether a caller's key may be told of this project: a key bound to one project hears only of
// that one, whether it is bound to the project's id or to one of its databases.
func boundKeyNames(token *domain.AccessToken, containerID string, services []domain.ProjectService) bool {
	return auth.TokenBoundToProject(token, containerID) || slices.ContainsFunc(services, func(service domain.ProjectService) bool {
		return service.Kind == domain.ServiceDatabase && auth.TokenBoundToProject(token, service.ID)
	})
}

// visibleServices is the services of a container the policies, where they have a say, let the caller see: a
// database that database:Get is denied on is not named, whatever the container allows.
func visibleServices(list policyctx.ProjectList, orgID, containerID string, services []domain.ProjectService) []domain.ProjectService {
	if list == nil {
		return services
	}
	kept := make([]domain.ProjectService, 0, len(services))
	for _, service := range services {
		if service.Kind == domain.ServiceDatabase && !list.Allows(orgID, containerID, service.ID, authz.DatabaseGet) {
			continue
		}
		kept = append(kept, service)
	}
	return kept
}

// statusNoDatabase is what the database entry of a project without one says in place of its row's status.
const statusNoDatabase = "NO_DATABASE"

// shownServices is services as a customer reads them: a project without a database says so, never a running one.
// Only a settled placeholder says it: one building, failed or leaving is the database the reader is waiting on.
func shownServices(services []domain.ProjectService) []domain.ProjectService {
	shown := slices.Clone(services)
	for i := range shown {
		if shown[i].NoDatabase && shown[i].Status == string(domain.StatusActive) {
			shown[i].Status = statusNoDatabase
		}
	}
	return shown
}
