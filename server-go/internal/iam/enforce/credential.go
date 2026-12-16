package enforce

import (
	"context"
	"net/http"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/sites"
)

const platformAdminRole = "platform_admin"

// Credential is who the auth middleware says is calling, copied out of the
// request context. It never reads what the client sent: the user, the token and
// the deploy token on the context are what the middleware resolved from them.
// It is a copy, so a handler that changes the token afterwards cannot reach it.
type Credential struct {
	authenticated bool
	userID        string
	platformRole  string
	token         domain.AccessToken
	hasToken      bool
	deploySite    string
	deployProject string
	deployToken   bool
}

// CredentialOf copies the caller out of the context ExtractAuth and the
// deploy-token gate left on it.
func CredentialOf(ctx context.Context) Credential {
	user := auth.GetUser(ctx)
	if user == nil {
		return Credential{}
	}
	credential := Credential{authenticated: true, userID: user.ID, platformRole: user.Role}
	if token := auth.GetToken(ctx); token != nil {
		credential.token, credential.hasToken = *token, true
		credential.token.Permissions = slices.Clone(token.Permissions)
	}
	if deploy := sites.DeployTokenFrom(ctx); deploy != nil {
		credential.deployToken, credential.deploySite, credential.deployProject = true, deploy.SiteID, deploy.ProjectID
	}
	return credential
}

// CallerFor is the decision's view of the credential against one route: its
// kind, its limits and its binding. Whether a platform role holds the platform
// permission is a question about the route, so it is answered here.
func (c Credential) CallerFor(row routepolicy.Row) decision.Caller {
	if !c.authenticated {
		return decision.Caller{Anonymous: true}
	}
	caller := decision.Caller{UserID: c.userID, PlatformAdmin: c.holdsPlatformPermission(row), Capabilities: c.token.Permissions}
	if !c.hasToken {
		caller.NonSession = true
		return caller
	}
	token := &c.token
	caller.ReadOnly = !auth.TokenAllowsMethod(token, http.MethodPost)
	caller.MetricsKey = auth.IsMetricsKey(token)
	caller.BoundProjectID = token.ProjectID
	caller.KeyPolicyOrgID = token.PolicyOrgID
	narrowed := token.Scopes != "" || token.ProjectID != "" || token.HasKeyPolicy()
	caller.Restricted = !auth.IsSessionToken(token) && narrowed
	caller.NonSession = !auth.IsSessionToken(token) && !caller.Restricted
	if c.deployToken {
		caller.SiteDeployToken, caller.BoundSiteID = true, c.deploySite
		caller.BoundProjectID = c.deployProject
	}
	return caller
}

// holdsPlatformPermission is whether the platform role holds the permission the
// row names; on a route that names none, whether it is the platform admin role,
// the one a tenant route must refuse as an outsider.
func (c Credential) holdsPlatformPermission(row routepolicy.Row) bool {
	if row.Permission == "" {
		return c.platformRole == platformAdminRole
	}
	return auth.HasPermission(c.platformRole, auth.Permission(row.Permission))
}
