package enforce

import (
	"context"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

// readOnce runs the reads a policy answer needs the first time it is asked, under the gate's timeout.
type readOnce struct {
	once   sync.Once
	grants []iam.Grant
	usable bool
}

// ForProject is the policies' answer for one person on one project; see policyctx.Checker.
func (g *Gate) ForProject(ctx context.Context, userID, projectID string) func(authz.Action) bool {
	if g.directory == nil {
		return refuseAll
	}
	var read readOnce
	var project decision.Resource
	return func(action authz.Action) bool {
		read.once.Do(func() {
			readCtx, cancel := context.WithTimeout(ctx, g.timeout)
			defer cancel()
			project = decision.ResolveProject(readCtx, g.directory, projectID)
			if project.Kind != decision.KindProject {
				return
			}
			read.grants, read.usable = g.load(readCtx, project.OrgID, userID)
		})
		name, pinned := decision.ScopedName(project, action)
		return read.usable && pinned && iam.Decide(read.grants, action, name).Allowed
	}
}

// ProjectAllows is whether the policies of the person allow the action on the project, for a caller that has
// no request to carry the gate (a tunnel open, a git connection's standing). While the flag is off the policies
// have no say: true. A project that is not there, a person with no attachments and a deny are a plain no; a
// read that failed is policyctx.ErrUnreadable, never a no.
func (g *Gate) ProjectAllows(ctx context.Context, userID, projectID string, action authz.Action) (bool, error) {
	if !features.Enabled(ctx, g.flags, features.IAM) {
		return true, nil
	}
	if g.directory == nil || g.grants == nil {
		return false, policyctx.ErrUnreadable
	}
	readCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	project := decision.ResolveProject(readCtx, g.directory, projectID)
	if project.Unavailable || readCtx.Err() != nil {
		return false, policyctx.ErrUnreadable
	}
	if project.Kind != decision.KindProject {
		return false, nil
	}
	grants, ok := g.load(readCtx, project.OrgID, userID)
	if !ok {
		return false, policyctx.ErrUnreadable
	}
	name, pinned := decision.ScopedName(project, action)
	return pinned && iam.Decide(grants, action, name).Allowed, nil
}

// ForList reads the person's grants in each org once, so a list is decided with no read per item. While the
// flag is off the policies have no say: nil. Grants that cannot be read in any one org are policyctx.ErrUnreadable.
func (g *Gate) ForList(ctx context.Context, userID string, orgIDs []string) (policyctx.ProjectList, error) {
	if !features.Enabled(ctx, g.flags, features.IAM) {
		return nil, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	list := projectList{grants: make(map[string][]iam.Grant, len(orgIDs))}
	for _, orgID := range orgIDs {
		grants, ok := g.load(readCtx, orgID, userID)
		if !ok {
			return nil, policyctx.ErrUnreadable
		}
		list.grants[orgID] = grants
	}
	return list, nil
}

// projectList is the grants of one person in the orgs a list covers.
type projectList struct{ grants map[string][]iam.Grant }

// Allows decides one project container of an org, or one database in it for an action about a database, against the grants already read; an org not read is no.
func (l projectList) Allows(orgID, containerID, databaseKey string, action authz.Action) bool {
	grants, read := l.grants[orgID]
	project := decision.Resource{Kind: decision.KindProject, Name: "project/" + containerID, DatabaseKey: databaseKey}
	name, pinned := decision.ScopedName(project, action)
	return read && containerID != "" && pinned && iam.Decide(grants, action, name).Allowed
}

func refuseAll(authz.Action) bool { return false }

// ForOrg is the policies' answer for one person on one resource of an org; see policyctx.Checker.
func (g *Gate) ForOrg(ctx context.Context, userID, orgID, resource string) func(authz.Action) bool {
	var read readOnce
	return func(action authz.Action) bool {
		read.once.Do(func() {
			readCtx, cancel := context.WithTimeout(ctx, g.timeout)
			defer cancel()
			read.grants, read.usable = g.load(readCtx, orgID, userID)
		})
		return read.usable && iam.Decide(read.grants, action, resource).Allowed
	}
}

// load reads the person's attachments in the org; a failed read is not usable, and never a shorter list.
func (g *Gate) load(ctx context.Context, orgID, userID string) ([]iam.Grant, bool) {
	if g.grants == nil || orgID == "" || userID == "" {
		return nil, false
	}
	grants, err := iam.LoadGrants(ctx, g.grants, g.cache, orgID, userID)
	return grants, err == nil && ctx.Err() == nil
}
