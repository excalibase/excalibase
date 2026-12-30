package middleware

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A site deploy token (EXC-620) is default-deny, like a capability token: it
// may deploy its own site and read that site's deploys, and every other route
// refuses it. Past this gate it is its creator, bound to the site's project
// with the write scope, so the usual project and role gates still apply.

const errDeployTokenScope = "a deploy token may only deploy its own site and read its deploys"

// deployTokenRoute names a site's deploy upload and its deploy history.
var deployTokenRoute = regexp.MustCompile(`^/api/projects/([^/]+)/sites/([^/]+)/(deploy|deploys|deploys/[^/]+)$`)

const (
	deployTokenReadTimeout  = 5 * time.Second
	deployTokenTouchTimeout = 500 * time.Millisecond
)

// DeployTokenResolver answers the live deploy token a raw credential names, nil for none.
type DeployTokenResolver interface {
	ResolveDeployToken(ctx context.Context, raw string) (*sites.DeployToken, error)
	RecordDeployTokenUse(ctx context.Context, token *sites.DeployToken)
}

// deployTokenTarget answers the project and site a request a deploy token may
// make names; ok is false for any request no deploy token may make.
func deployTokenTarget(r *http.Request) (projectID, siteID string, ok bool) {
	// chi routes on the escaped path; refuse any path the gate could read differently.
	if r.URL.RawPath != "" || hasDotSegment(r.URL.Path) {
		return "", "", false
	}
	match := deployTokenRoute.FindStringSubmatch(r.URL.Path)
	if match == nil {
		return "", "", false
	}
	if match[3] == "deploy" && r.Method != http.MethodPost {
		return "", "", false
	}
	if match[3] != "deploy" && r.Method != http.MethodGet {
		return "", "", false
	}
	return match[1], match[2], true
}

// SiteDeployTokenGate authenticates a deploy token and refuses it on every
// route but its own. Mount it on the root router right after auth.ExtractAuth.
func SiteDeployTokenGate(tokens DeployTokenResolver, users auth.TokenLookup) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !sites.IsDeployToken(raw) {
				next.ServeHTTP(w, r)
				return
			}
			if ctx, ok := deployTokenContext(w, r, tokens, users, raw); ok {
				next.ServeHTTP(w, r.WithContext(ctx))
			}
		})
	}
}

// deployTokenContext answers the request's context as the deploy token, or
// unauthenticated when the token names no one; ok is false once it refused.
func deployTokenContext(w http.ResponseWriter, r *http.Request, tokens DeployTokenResolver, users auth.TokenLookup, raw string) (context.Context, bool) {
	// Nothing else authenticates this request: a deploy token never rides on a session.
	ctx := auth.SetToken(auth.SetUser(r.Context(), nil), nil)
	projectID, siteID, ok := deployTokenTarget(r)
	if !ok {
		writeGateError(w, http.StatusForbidden, errDeployTokenScope)
		return nil, false
	}
	if tokens == nil {
		return ctx, true
	}
	token, err := storage.Within(ctx, deployTokenReadTimeout, func(ctx context.Context) (*sites.DeployToken, error) {
		return tokens.ResolveDeployToken(ctx, raw)
	})
	if err != nil {
		log.Printf("deploy token: %v", err)
		if storage.IsUnavailable(err) {
			overbreak.NothingRan(w)
			w.Header().Set("Retry-After", "5")
			writeGateError(w, http.StatusServiceUnavailable, "service temporarily unavailable")
			return nil, false
		}
		writeGateError(w, http.StatusInternalServerError, "internal error")
		return nil, false
	}
	if token == nil {
		return ctx, true
	}
	if token.ProjectID != projectID || token.SiteID != siteID {
		writeGateError(w, http.StatusForbidden, errDeployTokenScope)
		return nil, false
	}
	// Best effort: a stamp given up on is lost.
	_ = storage.Bounded(ctx, deployTokenTouchTimeout, func(ctx context.Context) error {
		tokens.RecordDeployTokenUse(ctx, token)
		return nil
	})
	return asDeployTokenCreator(sites.WithDeployToken(ctx, token), users, token), true
}

// asDeployTokenCreator is the request as the token's creator, narrowed to its
// project; an account gone or deactivated leaves it unauthenticated.
func asDeployTokenCreator(ctx context.Context, users auth.TokenLookup, token *sites.DeployToken) context.Context {
	user, err := deployTokenCreator(ctx, users, token)
	if err != nil {
		log.Printf("deploy token %s: read its creator: %v", token.ID, err)
		return ctx
	}
	if user == nil {
		return ctx
	}
	return auth.SetToken(auth.SetUser(ctx, user), creatorAccessToken(user, token))
}

// deployTokenCreator is the account a token acts as, nil once it is gone or deactivated.
func deployTokenCreator(ctx context.Context, users auth.TokenLookup, token *sites.DeployToken) (*domain.User, error) {
	user, err := storage.Within(ctx, deployTokenReadTimeout, func(ctx context.Context) (*domain.User, error) {
		return users.FindUserByID(ctx, token.CreatedBy)
	})
	if err != nil || user == nil || !user.Active {
		return nil, err
	}
	return user, nil
}

func creatorAccessToken(user *domain.User, token *sites.DeployToken) *domain.AccessToken {
	return &domain.AccessToken{UserID: user.ID, Name: "deploy token " + token.Name, Scopes: auth.ScopeWrite, ProjectID: token.ProjectID}
}

// DeployTokenStanding answers whether a token's creator may still deploy, by
// the same checks the deploy route runs: an active account, then project
// access and the developer rung (RequireProjectAccess, RequireProjectRole).
type DeployTokenStanding struct {
	Users     auth.TokenLookup
	Instances storage.InstanceStore
	Orgs      storage.OrgStore
	// Policies let a check that runs with no request (a build, a key sweep) answer from the policies, as the gate
	// does for a request.
	Policies policyctx.Checker
}

// underPolicies is ctx carrying the policies' checker. A request the gate already judged
// keeps its own checker; with no checker wired the standing is an error, never a role's answer.
func (s DeployTokenStanding) underPolicies(ctx context.Context) (context.Context, error) {
	if policyctx.Enforcing(ctx) {
		return ctx, nil
	}
	if s.Policies == nil {
		return nil, errPoliciesUnavailable
	}
	return policyctx.With(ctx, s.Policies), nil
}

// Standing answers a git connection's connector (EXC-354) by the deploy route's own checks:
// an active account with project access on the developer rung.
func (s DeployTokenStanding) Standing(ctx context.Context, userID, projectID string) (sitebuilds.MemberStanding, error) {
	user, err := s.Users.FindUserByID(ctx, userID)
	if err != nil {
		return sitebuilds.MemberStanding{}, fmt.Errorf("read the connector %s: %w", userID, err)
	}
	if user == nil {
		return sitebuilds.MemberStanding{}, nil
	}
	standing := sitebuilds.MemberStanding{Name: user.Username}
	if !user.Active {
		return standing, nil
	}
	ctx, err = s.underPolicies(ctx)
	if err != nil {
		return sitebuilds.MemberStanding{}, fmt.Errorf("read the connector's policies: %w", err)
	}
	token := &domain.AccessToken{UserID: user.ID, Name: "site git connection", Scopes: auth.ScopeWrite, ProjectID: projectID}
	access, err := ResolveProjectAccessOrError(ctx, user, token, projectID, s.Instances, s.Orgs)
	if err != nil {
		return sitebuilds.MemberStanding{}, fmt.Errorf("read the connector's project access: %w", err)
	}
	standing.CanDeploy = access.May(authz.SiteDeploy)
	// A member the policies say no to is held, not gone: only a lost membership ends a connection.
	standing.Held = access != nil && !standing.CanDeploy && policyctx.Enforcing(ctx)
	return standing, nil
}

// CreatorCanDeploy is false when the creator lost the role or was deactivated.
func (s DeployTokenStanding) CreatorCanDeploy(ctx context.Context, token *sites.DeployToken) (bool, error) {
	user, err := deployTokenCreator(ctx, s.Users, token)
	if err != nil {
		return false, fmt.Errorf("read the creator of deploy token %s: %w", token.ID, err)
	}
	if user == nil {
		return false, nil
	}
	ctx, err = s.underPolicies(ctx)
	if err != nil {
		return false, fmt.Errorf("read the policies of the creator of deploy token %s: %w", token.ID, err)
	}
	access, err := ResolveProjectAccessOrError(ctx, user, creatorAccessToken(user, token), token.ProjectID, s.Instances, s.Orgs)
	if err != nil {
		return false, fmt.Errorf("read the project access of the creator of deploy token %s: %w", token.ID, err)
	}
	return access.May(authz.SiteDeploy), nil
}

func writeGateError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
