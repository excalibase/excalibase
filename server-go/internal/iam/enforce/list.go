package enforce

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

// projectList is the grants of one person in the orgs a list covers and, for a key with a policy of its own, that
// policy's grants, which every project of the list must pass as well.
type projectList struct {
	grants    map[string][]iam.Grant
	key       keyPolicy
	keyGrants []iam.Grant
}

// ForList reads the person's grants in each org once, so a list is decided with no read per item. Grants that
// cannot be read in any one org are policyctx.ErrUnreadable, never a shorter list.
func (g *Gate) ForList(ctx context.Context, userID string, orgIDs []string) (policyctx.ProjectList, error) {
	return g.listOver(ctx, userID, orgIDs, g.loadGrants, keyPolicy{}, noKeyPolicy)
}

// ForList is the gate's, over the reads this request already made, narrowed by the policy of the request's key.
func (q *requestReads) ForList(ctx context.Context, userID string, orgIDs []string) (policyctx.ProjectList, error) {
	return q.listOver(ctx, userID, orgIDs, q.load, q.key, q.loadKey)
}

// listOver reads the grants of each org the list covers. An org a key does not work in is not read, so every
// project of it is no; the key's own org is read with the key's policy too.
func (g *Gate) listOver(ctx context.Context, userID string, orgIDs []string, load grantReader, key keyPolicy, loadKey keyReader) (policyctx.ProjectList, error) {
	readCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	list := projectList{grants: make(map[string][]iam.Grant, len(orgIDs)), key: key}
	for _, orgID := range orgIDs {
		if key.outside(orgID) {
			continue
		}
		grants, err := load(readCtx, orgID, userID)
		if err != nil || readCtx.Err() != nil {
			return nil, policyctx.ErrUnreadable
		}
		list.grants[orgID] = grants
	}
	_, keyOrgRead := list.grants[key.orgID]
	if key.applies() && keyOrgRead {
		keyGrants, err := loadKey(readCtx, key.orgID)
		if err != nil || readCtx.Err() != nil {
			return nil, policyctx.ErrUnreadable
		}
		list.keyGrants = keyGrants
	}
	return list, nil
}

// Allows decides one project container of an org, or one database in it for an action about a database,
// against the grants already read, and the key's policy when it carries one; an org not read is no.
func (l projectList) Allows(orgID, containerID, databaseKey string, action authz.Action) bool {
	grants, read := l.grants[orgID]
	if !read || containerID == "" {
		return false
	}
	project := decision.Resource{Kind: decision.KindProject, ProjectID: containerID, Name: "project/" + containerID, DatabaseKey: databaseKey}
	name, pinned := decision.ScopedName(project, action)
	if !pinned || !iam.Decide(grants, action, name).Allowed {
		return false
	}
	return !l.key.applies() || iam.Decide(l.keyGrants, action, name).Allowed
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
