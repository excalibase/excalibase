package handler

import (
	"context"
	"net/http"
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

type AlertHandler struct {
	svc *service.AlertingService
	// instances and orgs resolve which projects the caller may see. The
	// platform-wide reads refuse to answer without them rather than fall
	// back to the unscoped list.
	instances storage.InstanceStore
	orgs      storage.OrgStore
	// containers says which project container holds each database, for the policies that name containers.
	containers DatabaseContainers
}

// SetDatabaseContainers wires the read the policies' list check needs to map an alert's database to its container.
func (h *AlertHandler) SetDatabaseContainers(c DatabaseContainers) { h.containers = c }

func NewAlertHandler(svc *service.AlertingService) *AlertHandler { return &AlertHandler{svc: svc} }

// SetScope wires the stores the platform-wide alert reads scope their results
// with. main.go always wires them; a handler built without them answers 503.
func (h *AlertHandler) SetScope(instances storage.InstanceStore, orgs storage.OrgStore) {
	h.instances, h.orgs = instances, orgs
}

// Routes registers the platform-wide alert reads. The per-project read is
// registered by ProjectRoutes under a {projectId} mount so the project gate
// runs with the param bound (a gate on this level would see no projectId).
func (h *AlertHandler) Routes(r chi.Router) {
	r.Get("/", h.GetActive)
	r.Get("/history", h.GetHistory)
}

// ProjectRoutes registers the alert reads relative to an already-bound
// {projectId}; the mount is responsible for RequireProjectAccess.
func (h *AlertHandler) ProjectRoutes(r chi.Router) {
	r.Get("/", h.GetForProject)
}

func (h *AlertHandler) GetActive(w http.ResponseWriter, r *http.Request) {
	h.writeScoped(w, r, h.svc.GetActiveAlerts(), 0)
}

func (h *AlertHandler) GetHistory(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if l := r.URL.Query().Get("limit"); l != "" {
		if v, err := strconv.Atoi(l); err == nil {
			limit = v
		}
	}
	// The whole history is scoped first and cut afterwards. Cutting first
	// spends the caller's page on alerts they may not see, so a quiet tenant
	// behind a busy one reads an empty page (EXC-418).
	h.writeScoped(w, r, h.svc.GetAlertHistory(0), limit)
}

func (h *AlertHandler) GetForProject(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	writeJSON(w, h.svc.GetActiveAlertsForProject(projectID))
}

// writeScoped answers with only the alerts whose project the caller may see.
// An alert names a project, so an unscoped list is a cross-tenant inventory of
// which projects exist and how they are failing (EXC-418).
// A limit above zero keeps the most recent of them.
func (h *AlertHandler) writeScoped(w http.ResponseWriter, r *http.Request, alerts []domain.Alert, limit int) {
	if !h.canScope(w, r) {
		return
	}
	scoped, err := h.scopedAlerts(r, alerts)
	if err != nil {
		httpError(w, errPoliciesUnreadable, http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, mostRecent(scoped, limit))
}

// canScope answers whether this request can be scoped at all, writing the
// refusal when it cannot. Serving the unscoped list instead is the hole.
func (h *AlertHandler) canScope(w http.ResponseWriter, r *http.Request) bool {
	if auth.GetUser(r.Context()) == nil {
		httpError(w, "auth required", http.StatusUnauthorized)
		return false
	}
	if h.instances == nil || h.orgs == nil {
		httpError(w, "service unavailable", http.StatusServiceUnavailable)
		return false
	}
	return true
}

// scopedAlerts drops every alert the caller may not see. It assumes canScope has already run. Policies the
// caller's grants cannot be read for are an error, never a shorter list.
func (h *AlertHandler) scopedAlerts(r *http.Request, alerts []domain.Alert) ([]domain.Alert, error) {
	visible, err := h.projectVisibility(r, auth.GetUser(r.Context()))
	if err != nil {
		return nil, err
	}
	out := make([]domain.Alert, 0, len(alerts))
	for _, alert := range alerts {
		if visible(alert.ProjectID) {
			out = append(out, alert)
		}
	}
	return out, nil
}

// mostRecent keeps the last limit entries, the history being oldest-first. A
// limit of zero or less means the caller asked for all of it.
func mostRecent(alerts []domain.Alert, limit int) []domain.Alert {
	if limit <= 0 || limit >= len(alerts) {
		return alerts
	}
	return alerts[len(alerts)-limit:]
}

// alertPolicy is what the policies say about the projects of the caller's orgs, read once for the request.
type alertPolicy struct {
	list       policyctx.ProjectList
	containers map[string]string
}

// readAlertPolicy reads the caller's grants once. Without policies in play it is empty and every project passes.
func (h *AlertHandler) readAlertPolicy(ctx context.Context, user *domain.User) (alertPolicy, error) {
	if policyctx.From(ctx) == nil {
		return alertPolicy{}, nil
	}
	orgs, err := membership.OrgsOf(ctx, h.orgs, user.ID)
	if err != nil {
		return alertPolicy{}, err
	}
	list, err := policyctx.ListPolicy(ctx, user.ID, orgIDsInOrder(orgs))
	if err != nil || list == nil {
		return alertPolicy{}, err
	}
	if h.containers == nil {
		return alertPolicy{}, policyctx.ErrUnreadable
	}
	containers, err := h.containers.DatabaseContainers(ctx)
	return alertPolicy{list: list, containers: containers}, err
}

// allows is whether the policies let the caller read the alerts of the database in the org.
func (p alertPolicy) allows(orgID, projectID string) bool {
	if p.list == nil {
		return true
	}
	containerID := p.containers[projectID]
	if domain.IsContainerID(projectID) {
		containerID = projectID
	}
	return containerID != "" && policyctx.ListAllows(p.list, orgID, containerID, "", authz.ProjectGet) &&
		policyctx.ListAllows(p.list, orgID, containerID, p.databaseKey(projectID), authz.MonitoringGetAlerts)
}

// databaseKey is the key of the database an alert names; an alert of a container itself names none.
func (p alertPolicy) databaseKey(projectID string) string {
	if domain.IsContainerID(projectID) {
		return ""
	}
	return projectID
}

// projectVisibility returns a predicate over project ids, memoised because a
// history page holds many alerts and few distinct projects.
func (h *AlertHandler) projectVisibility(r *http.Request, user *domain.User) (func(string) bool, error) {
	ctx := r.Context()
	policy, err := h.readAlertPolicy(ctx, user)
	if err != nil {
		return nil, err
	}
	token := auth.GetToken(ctx)
	seen := map[string]bool{}
	return func(projectID string) bool {
		if allowed, ok := seen[projectID]; ok {
			return allowed
		}
		allowed := h.canSeeProject(ctx, user, token, projectID, policy)
		seen[projectID] = allowed
		return allowed
	}, nil
}

// canSeeProject answers for one project. A platform operator sees every
// tenant, but a credential narrowed to one project never leaves it — the role
// is wide, the credential is not.
func (h *AlertHandler) canSeeProject(ctx context.Context, user *domain.User, token *domain.AccessToken, projectID string, policy alertPolicy) bool {
	if projectID == "" {
		// A platform-wide alert belongs to whoever reads the platform. A
		// credential narrowed to one project is not that reader.
		return auth.HasPermission(user.Role, auth.PermViewAny) && auth.IsUnrestrictedCredential(token)
	}
	if !auth.TokenBoundToProject(token, projectID) {
		return false
	}
	// Another customer's alerts are not a platform role's to read; only a
	// platform service principal reads across projects (EXC-757).
	if auth.IsPlatformServicePrincipal(user, token) {
		return true
	}
	access := custommw.ResolveProjectAccess(policyctx.Without(ctx), user, token, projectID, h.instances, h.orgs)
	return access != nil && policy.allows(access.OrgID(), projectID)
}
