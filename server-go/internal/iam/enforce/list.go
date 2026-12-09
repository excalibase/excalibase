package enforce

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

// projectList is the grants of one person in the orgs a list covers.
type projectList struct{ grants map[string][]iam.Grant }

// ForList reads the person's grants in each org once, so a list is decided with no read per item. Grants that
// cannot be read in any one org are policyctx.ErrUnreadable, never a shorter list.
func (g *Gate) ForList(ctx context.Context, userID string, orgIDs []string) (policyctx.ProjectList, error) {
	return g.listOver(ctx, userID, orgIDs, g.loadGrants)
}

// ForList is the gate's, over the reads this request already made.
func (q *requestReads) ForList(ctx context.Context, userID string, orgIDs []string) (policyctx.ProjectList, error) {
	return q.listOver(ctx, userID, orgIDs, q.load)
}

func (g *Gate) listOver(ctx context.Context, userID string, orgIDs []string, load grantReader) (policyctx.ProjectList, error) {
	readCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	list := projectList{grants: make(map[string][]iam.Grant, len(orgIDs))}
	for _, orgID := range orgIDs {
		grants, err := load(readCtx, orgID, userID)
		if err != nil || readCtx.Err() != nil {
			return nil, policyctx.ErrUnreadable
		}
		list.grants[orgID] = grants
	}
	return list, nil
}

// Allows decides one project container of an org, or one database in it for an action about a database,
// against the grants already read; an org not read is no.
func (l projectList) Allows(orgID, containerID, databaseKey string, action authz.Action) bool {
	grants, read := l.grants[orgID]
	if !read || containerID == "" {
		return false
	}
	project := decision.Resource{Kind: decision.KindProject, ProjectID: containerID, Name: "project/" + containerID, DatabaseKey: databaseKey}
	name, pinned := decision.ScopedName(project, action)
	return pinned && iam.Decide(grants, action, name).Allowed
}

// Enforcing is whether the policies decide instead of the role, for a caller that has no request to carry them.
func (g *Gate) Enforcing(ctx context.Context) bool {
	return features.Enabled(ctx, g.flags, features.IAMEnforce)
}

// ProjectAllows is whether the policies of the person allow the action on the project, for a caller that has no
// request to carry the gate (a tunnel open). A project that is not there, a person with no attachment and a deny
// are a plain no; a read that failed is policyctx.ErrUnreadable, never a no.
func (g *Gate) ProjectAllows(ctx context.Context, userID, projectID string, action authz.Action) (bool, error) {
	standing := g.ForProject(ctx, userID, projectID)
	if member, err := standing.Member(); err != nil || !member {
		return false, err
	}
	return standing.May(action), nil
}
