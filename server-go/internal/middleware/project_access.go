package middleware

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"net/http"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

const (
	projectAccessKey contextKey = "project_access"
	// projectIDParam is the chi path parameter every project route names its id by.
	projectIDParam = "projectId"

	errBodyUnauthenticated = `{"error":"unauthenticated"}`
	errBodyProjectNotFound = `{"error":"project not found"}`
	errBodyScope           = `{"error":"token lacks required scope: write"}`
	errBodyRole            = `{"error":"insufficient project role"}`
)

// servingAllows reports whether a request may proceed against the resolved
// project. A project the platform must not serve keeps only the surface that
// lets its owner see what is wrong and get rid of it: reading the status,
// retrying the DELETE, and retrying an outstanding backup purge. A project in
// its deletion grace period may also have the deletion cancelled.
//
// Two states qualify (domain.IsNotServable). Under teardown, every other
// operation would act on resources that are going away — a rotated credential
// on a database about to vanish, a function deployed into a namespace being
// removed, a policy row that outlives the project it names. In RESTORING, the
// row exists with working-looking credentials for a database no probe has
// confirmed; serving it would route traffic and mint tokens for a recovery
// that may never have happened. DELETE stays open in both, which is what
// makes a restore abandoned by a dead process recoverable at all.
//
// The rule lives here, in the one place that already resolves the project, so
// no handler can be added later that forgets it.
func servingAllows(r *http.Request, inst *domain.DatabaseInstance) bool {
	if inst == nil || !domain.IsNotServable(inst.Status) {
		return true
	}
	id := inst.ProjectID
	if inst.Status == string(domain.StatusRestoring) && restoreSurface(r, id, inst.CurrentStep) {
		return true
	}
	switch r.URL.Path {
	case "/api/provision/" + id, "/api/provision/" + id + "/":
		return r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodDelete
	case "/api/provision/" + id + "/backups/purge":
		return r.Method == http.MethodPost && inst.Status != string(domain.StatusPendingDeletion)
	case "/api/provision/" + id + "/deletion/cancel":
		return r.Method == http.MethodPost && inst.Status == string(domain.StatusPendingDeletion)
	case "/api/projects/" + id + "/info", "/api/projects/" + id + "/info/":
		// The data plane's read. Its handler answers 404 for a project it
		// must not serve — stricter than this gate, and unambiguous for a
		// caller that must stop serving the project rather than retry.
		return r.Method == http.MethodGet
	default:
		return false
	}
}

// refusedWhileTearingDown says when the project or container the request names
// is in a state that serves only a few requests, and the status that says so.
func refusedWhileTearingDown(r *http.Request, access *ProjectAccess, instStore storage.InstanceStore) (string, bool, error) {
	if access.Container != nil {
		return string(access.Container.Status), !containerServingAllows(r, access.Container), nil
	}
	inst, err := access.instanceOrLookup(instStore)
	if err != nil || servingAllows(r, inst) {
		return "", false, err
	}
	return inst.Status, true, nil
}

// containerServingAllows is servingAllows for a project container: one being torn
// down keeps reading, and its DELETE retried; nothing else acts on it.
func containerServingAllows(r *http.Request, container *domain.Project) bool {
	if !domain.IsNotServable(string(container.Status)) {
		return true
	}
	return r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodDelete
}

// restoreSurface is what a restore in progress needs (EXC-568): following its
// job and listing the backups; once a restore has stopped, starting one again or
// switching deletion protection, so the project can be deleted.
func restoreSurface(r *http.Request, id, step string) bool {
	base := "/api/provision/" + id + "/backup/"
	switch {
	case r.Method == http.MethodPost:
		return r.URL.Path == base+"restore" && step == domain.RestoreStepRestoreStopped
	case r.Method == http.MethodPatch:
		// The owner's way out: unprotect, then delete (EXC-1278).
		return r.URL.Path == "/api/provision/"+id+"/deletion-protection" && step == domain.RestoreStepRestoreStopped
	case r.Method == http.MethodGet:
		rest, ok := strings.CutPrefix(r.URL.Path, base+"restore/")
		return r.URL.Path == base+"list" || (ok && rest != "" && !strings.Contains(rest, "/"))
	}
	return false
}

// notServableBody renders the refusal as the JSON shape every other gate
// error uses.
func notServableBody(status string) string {
	return `{"error":"` + domain.NotServableReason(status) + `"}`
}

// instanceOrLookup returns the resolved project row, fetching it for platform
// admins whose access carries no membership row.
func (a *ProjectAccess) instanceOrLookup(instStore storage.InstanceStore) (*domain.DatabaseInstance, error) {
	if a.Instance != nil {
		return a.Instance, nil
	}
	if !a.PlatformAdmin || instStore == nil {
		return nil, nil
	}
	return storage.Within(context.Background(), accessLookupTimeout, func(context.Context) (*domain.DatabaseInstance, error) {
		return instStore.FindByProjectID(a.projectID)
	})
}

// ProjectAccess is the outcome of binding the path project to the caller.
// PlatformAdmin callers carry no membership row; everyone else does. A prj- id
// resolves to a Container and carries no Instance: it names no database.
type ProjectAccess struct {
	Instance      *domain.DatabaseInstance
	Container     *domain.Project
	Member        *domain.OrgMember
	PlatformAdmin bool
	// Account is a service account's access: the project was resolved for the permit its decision gave, it holds
	// no membership row, and it answers every role and action question with no.
	Account bool
	// Standing is what the policies say about the caller on this project. With
	// it set, no role answers anything: Member is not read and the stored role is never consulted.
	Standing policyctx.Standing
	// projectID is the path project this access was resolved for. A platform
	// admin carries no Instance, so the deletion gate looks the row up by it.
	projectID string
}

// May reports whether the caller holds the action on the project. An
// unresolved access holds nothing, and neither does an action no org role
// answers for. Platform admins hold every action a role can. While the policies
// decide, the policies answer and nobody holds an action they do not allow.
func (a *ProjectAccess) May(action authz.Action) bool {
	if a == nil {
		return false
	}
	if a.Standing != nil {
		return a.Standing.May(action)
	}
	role, known := routepolicy.RoleFor(action)
	return known && a.RoleAtLeast(role)
}

// RoleAtLeast reports whether the caller holds at least minRole on the
// project's org. Platform admins satisfy every role. While the policies decide,
// a role is not a question the gates ask: the answer is no, and callers ask May.
func (a *ProjectAccess) RoleAtLeast(minRole string) bool {
	if a.Account || a.Standing != nil {
		return false
	}
	if a.PlatformAdmin {
		return true
	}
	return membership.GrantsOf(a.Member).AtLeast(minRole)
}

// MemberMay reports whether the caller's own membership holds the action.
// Unlike May it gives a platform admin nothing for being one.
func (a *ProjectAccess) MemberMay(action authz.Action) bool {
	if a != nil && a.Standing != nil {
		return a.Standing.May(action)
	}
	return a != nil && membership.GrantsOf(a.Member).Holds(action)
}

// MemberRole is the role to show for the caller, empty when they are not a member. It is the stored role until
// the policies decide, and the role of their managed policy after (policyctx.RoleCustom when none): for
// display, never for a decision.
func (a *ProjectAccess) MemberRole() string {
	if a == nil {
		return ""
	}
	if a.Standing != nil {
		return a.Standing.Role()
	}
	return membership.GrantsOf(a.Member).Role
}

// WithProjectAccess carries access on ctx, as RequireProjectAccess does.
//
// A platform admin also carries the override that lets work start again in an
// organisation whose owner is abuse-suspended (EXC-843).
func WithProjectAccess(ctx context.Context, access *ProjectAccess) context.Context {
	if access != nil && access.PlatformAdmin {
		ctx = orgguard.WithPlatformOverride(ctx)
	}
	return context.WithValue(ctx, projectAccessKey, access)
}

// ProjectAccessFromContext returns the access resolved by RequireProjectAccess
// for this request, or nil when the gate did not run.
func ProjectAccessFromContext(ctx context.Context) *ProjectAccess {
	access, _ := ctx.Value(projectAccessKey).(*ProjectAccess)
	return access
}

// ResolveProjectAccess binds projectID to the caller. It returns nil when the
// project must not be visible to the caller: unknown project, project without
// an org, caller not a member, or the caller's token is bound to a different
// project. Platform service principals skip the membership lookup; a human platform
// admin does not. Neither escapes a token binding.
//
// A project in DELETING or RESTORING is deliberately still resolved: its
// owner has to be able to read the stalled operation and retry the DELETE.
// The data plane is where such a project stops being served — see
// GetProjectInfo.
func ResolveProjectAccess(ctx context.Context, user *domain.User, token *domain.AccessToken, projectID string, instStore storage.InstanceStore, orgStore storage.OrgStore) *ProjectAccess {
	access, _ := resolveProjectAccess(ctx, user, token, projectID, instStore, orgStore, nil)
	return access
}

// ResolveProjectAccessOrError is ResolveProjectAccess for a caller that acts on "no access" (revokes, deactivates):
// a store that could not answer is the error, so an outage is never mistaken for a lost role.
func ResolveProjectAccessOrError(ctx context.Context, user *domain.User, token *domain.AccessToken, projectID string, instStore storage.InstanceStore, orgStore storage.OrgStore) (*ProjectAccess, error) {
	return resolveProjectAccess(ctx, user, token, projectID, instStore, orgStore, nil)
}

// AccessOption configures RequireProjectAccess.
type AccessOption func(*accessConfig)

type accessConfig struct {
	containers storage.ContainerFinder
}

// WithContainers lets the gate resolve a prj- id to its project container. Without
// it a prj- id is an unknown project, whatever the caller's org holds.
func WithContainers(containers storage.ContainerFinder) AccessOption {
	return func(config *accessConfig) { config.containers = containers }
}

// resolveProjectAccess is ResolveProjectAccess that also says when a read failed
// rather than answered "no access". Only an absent member or an absent project is
// nil with no error; every other error is returned, so a caller that acts on "no
// access" never mistakes a lock timeout, a scan error or an outage for a lost role.
func resolveProjectAccess(ctx context.Context, user *domain.User, token *domain.AccessToken, projectID string, instStore storage.InstanceStore, orgStore storage.OrgStore, containers storage.ContainerFinder) (*ProjectAccess, error) {
	if user == nil || !auth.TokenBoundToProject(token, projectID) {
		return nil, nil
	}
	// Only a platform service principal (a capability token, which the
	// capability gate bounds to named routes) skips the membership lookup. A
	// human platform admin is a customer like any other here: their own
	// credentials never span other customers' projects (EXC-757).
	if auth.HasPermission(user.Role, auth.PermManageUsers) && auth.IsCapabilityToken(token) {
		return &ProjectAccess{PlatformAdmin: true, projectID: projectID}, nil
	}
	access, err := lookupAccessTarget(ctx, projectID, instStore, containers)
	if access == nil || err != nil {
		return nil, err
	}
	orgID := access.orgID()
	if standing := policyctx.ProjectStanding(ctx, user.ID, projectID); standing != nil {
		return withStanding(access, standing)
	}
	if orgID == "" || orgStore == nil {
		return nil, nil
	}
	return withMembership(ctx, access, orgStore, orgID, user.ID)
}

// withMembership is access bound to the caller's membership of the org, nil when there is none.
func withMembership(ctx context.Context, access *ProjectAccess, orgStore storage.OrgStore, orgID, userID string) (*ProjectAccess, error) {
	member, err := storage.Within(ctx, accessLookupTimeout, func(ctx context.Context) (*membership.Member, error) {
		return membership.Of(ctx, orgStore, orgID, userID)
	})
	if membership.IsAbsent(err) || err == nil && member == nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	access.Member = member.Row
	return access, nil
}

// errPoliciesUnavailable is a policy read that failed, as the platform store being unavailable is: a 503 for a
// request, and never the "no access" that revokes or hides anything.
var errPoliciesUnavailable = fmt.Errorf("%w: %w", storage.ErrPoolBusy, policyctx.ErrUnreadable)

// withStanding binds the project to a caller the policies decide for: a member is a person with an attachment
// that reaches it, whatever the member rows say.
func withStanding(access *ProjectAccess, standing policyctx.Standing) (*ProjectAccess, error) {
	member, err := standing.Member()
	switch {
	case err != nil:
		return nil, errPoliciesUnavailable
	case !member:
		return nil, nil
	}
	access.Standing = standing
	return access, nil
}

// lookupAccessTarget reads the database or the container the id names. A missing
// one is nil with no error (a 404); any other failed read is the error.
func lookupAccessTarget(ctx context.Context, projectID string, instStore storage.InstanceStore, containers storage.ContainerFinder) (*ProjectAccess, error) {
	access := &ProjectAccess{projectID: projectID}
	if domain.IsContainerID(projectID) {
		container, err := findContainer(ctx, containers, projectID)
		if container == nil || err != nil {
			return nil, err
		}
		access.Container = container
		return access, nil
	}
	inst, err := findProject(ctx, instStore, projectID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if inst == nil {
		return nil, nil
	}
	access.Instance = inst
	return access, nil
}

// orgID is the org that owns the database or container the access names.
func (a *ProjectAccess) orgID() string {
	if a.Container != nil {
		return a.Container.OrgID
	}
	return a.Instance.OrgID
}

// OrgID is the org that owns what the access names, "" when it names nothing
// (a platform service principal's access carries neither a database nor a container).
func (a *ProjectAccess) OrgID() string {
	if a == nil || a.Container == nil && a.Instance == nil {
		return ""
	}
	return a.orgID()
}

// findContainer reads a prj- id. A missing container, or no container store, is
// nil with no error (a 404); a read that could not answer is the error.
func findContainer(ctx context.Context, containers storage.ContainerFinder, containerID string) (*domain.Project, error) {
	if containers == nil {
		return nil, nil
	}
	container, err := storage.Within(ctx, accessLookupTimeout, func(ctx context.Context) (*domain.Project, error) {
		return containers.FindProject(ctx, containerID)
	})
	if err != nil && !errors.Is(err, storage.ErrContainerNotFound) {
		return nil, err
	}
	if container == nil || container.Status == domain.ProjectDeleted {
		// A deleted container waits only for the sweep: it is gone to callers.
		return nil, nil
	}
	return container, nil
}

// accessLookupTimeout bounds the project and membership reads every
// project-scoped request makes, so a full pool costs seconds, not the request.
const accessLookupTimeout = 3 * time.Second

// contextProjectFinder is an InstanceStore that can bound its project read.
type contextProjectFinder interface {
	FindByProjectIDContext(ctx context.Context, projectID string) (*domain.DatabaseInstance, error)
}

func findProject(ctx context.Context, instStore storage.InstanceStore, projectID string) (*domain.DatabaseInstance, error) {
	return storage.Within(ctx, accessLookupTimeout, func(ctx context.Context) (*domain.DatabaseInstance, error) {
		if finder, ok := instStore.(contextProjectFinder); ok {
			return finder.FindByProjectIDContext(ctx, projectID)
		}
		return instStore.FindByProjectID(projectID)
	})
}

// RequireProjectAccess binds the {projectId} in the path to the caller before
// the handler runs: session users must be a member of the project's org, and
// a PAT bound to a project may not leave it. Anything the caller may not see
// is a 404 — never a 403, which would confirm the project exists. A token
// whose scopes do not allow the method (read-only PAT on a write) is a 403.
//
// Mount sequence: auth.RequireAuth → TenantContext → RequireProjectAccess.
// The resolved access is cached on the context so RequireProjectRole does not
// query membership a second time.
func RequireProjectAccess(instStore storage.InstanceStore, orgStore storage.OrgStore, options ...AccessOption) func(http.Handler) http.Handler {
	var config accessConfig
	for _, option := range options {
		option(&config)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if chi.URLParam(r, projectIDParam) == "" {
				next.ServeHTTP(w, r)
				return
			}
			access, ok := gateProjectAccess(w, r, instStore, orgStore, config.containers)
			if !ok {
				return
			}
			status, refused, err := refusedWhileTearingDown(r, access, instStore)
			if err != nil {
				writeUnavailable(w)
				return
			}
			if refused {
				http.Error(w, notServableBody(status), http.StatusConflict)
				return
			}
			if !access.Account && !auth.TokenAllowsMethod(auth.GetToken(r.Context()), r.Method) {
				http.Error(w, errBodyScope, http.StatusForbidden)
				return
			}
			ctx := WithProjectAccess(r.Context(), access)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireProjectRole gates a per-project route behind a MINIMUM org role
// (Owner ⊇ Admin ⊇ Developer ⊇ Viewer). Layer it on top of RequireProjectAccess
// for routes that need more than bare membership — e.g. destructive lifecycle
// and credential reads require Admin, schema/data writes require Developer.
// 401/404 like RequireProjectAccess, plus 403 when the role is below minRole.
func RequireProjectRole(minRole string, instStore storage.InstanceStore, orgStore storage.OrgStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !gateProjectRole(w, r, minRole, instStore, orgStore) {
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireProjectRoleForWrites is a method-aware variant: safe GET/HEAD reads
// pass on bare membership, but any mutating method (POST/PUT/PATCH/DELETE)
// requires the minimum org role. Used on the schema subtree so a Viewer can
// browse tables/rows but only a Developer can run DDL, /query, or row writes.
func RequireProjectRoleForWrites(minRole string, instStore storage.InstanceStore, orgStore storage.OrgStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}
			if !gateProjectRole(w, r, minRole, instStore, orgStore) {
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

const errBodyUnavailable = `{"error":"service temporarily unavailable","code":"unavailable"}`

func writeUnavailable(w http.ResponseWriter) {
	overbreak.NothingRan(w)
	w.Header().Set(headerRetryAfter, "5")
	w.Header().Set(headerContentType, jsonContentType)
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(errBodyUnavailable))
}

// gateProjectAccess resolves access (reusing a cached resolution when the
// request already passed RequireProjectAccess) and writes 401/404 on refusal.
func gateProjectAccess(w http.ResponseWriter, r *http.Request, instStore storage.InstanceStore, orgStore storage.OrgStore, containers storage.ContainerFinder) (*ProjectAccess, bool) {
	ctx := r.Context()
	if _, isAccount := auth.GetServiceAccountPrincipal(ctx); isAccount {
		return gateAccountAccess(w, r, instStore, containers)
	}
	user := auth.GetUser(ctx)
	if user == nil {
		http.Error(w, errBodyUnauthenticated, http.StatusUnauthorized)
		return nil, false
	}
	access := ProjectAccessFromContext(ctx)
	if access == nil {
		var err error
		access, err = resolveProjectAccess(ctx, user, auth.GetToken(ctx), chi.URLParam(r, projectIDParam), instStore, orgStore, containers)
		if storage.IsUnavailable(err) {
			writeUnavailable(w)
			return nil, false
		}
	}
	if access == nil {
		http.Error(w, errBodyProjectNotFound, http.StatusNotFound)
		return nil, false
	}
	return access, true
}

// gateProjectRole enforces the minimum org role on top of gateProjectAccess. A service account holds no role:
// what it may do was decided before the router, and gateProjectAccess has bound that decision to this project.
func gateProjectRole(w http.ResponseWriter, r *http.Request, minRole string, instStore storage.InstanceStore, orgStore storage.OrgStore) bool {
	access, ok := gateProjectAccess(w, r, instStore, orgStore, nil)
	if !ok {
		return false
	}
	if !access.Account && !holdsRung(r.Context(), access, minRole) {
		if access.Standing != nil && !access.Standing.May(authz.ProjectGet) {
			http.Error(w, errBodyProjectNotFound, http.StatusNotFound)
			return false
		}
		http.Error(w, errBodyRole, http.StatusForbidden)
		return false
	}
	return true
}

// holdsRung is whether the caller clears a role rung. While the policies decide, a rung is not a role: the enforcing
// gate has already judged this request against its route's action and the caller's policies, and the rung passes
// exactly what it allowed. A platform service principal keeps its own answer, and a request the gate did not allow
// never passes, whatever role the caller holds.
func holdsRung(ctx context.Context, access *ProjectAccess, minRole string) bool {
	if !policyctx.Enforcing(ctx) || access.PlatformAdmin {
		return access.RoleAtLeast(minRole)
	}
	return access.Standing != nil && policyctx.Decided(ctx)
}
