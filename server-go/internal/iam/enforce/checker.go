package enforce

import (
	"context"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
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

// ProjectPolicy is ForProject for a caller that has no request to carry the gate (a tunnel open): nil while
// the flag is off, which is the policies having no say.
func (g *Gate) ProjectPolicy(ctx context.Context, userID, projectID string) func(authz.Action) bool {
	if !features.Enabled(ctx, g.flags, features.IAM) {
		return nil
	}
	return g.ForProject(ctx, userID, projectID)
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
