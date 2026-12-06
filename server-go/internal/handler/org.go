package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const (
	routeUserID          = "/{userId}"
	errInvalidRequest    = "invalid request"
	errOrgNotFound       = "org not found"
	errInsufficientPerms = "insufficient permissions"
	errAddMemberFailed   = "failed to add member"
	errMemberProjectGone = "project not found"
)

type OrgHandler struct {
	orgStore      storage.OrgStore
	userStore     storage.UserStore
	instanceStore storage.InstanceStore // optional; used to confirm a project belongs to the URL org
	// planChanged is told when an org's plan changes; it must not block the response.
	planChanged func()
	// nodes checks a new plan's instances fit the platform; a plan change
	// is refused while it is unset.
	nodes NodePlacement
	audit auditWriter
	// orgGuard refuses invites into, and joins of, a suspended owner's org (EXC-845); nil allows all.
	orgGuard *orgguard.Guard
	// credits serves an org's credit balance and statement (EXC-866); nil leaves them unmounted.
	credits *CreditsHandler
	// planBudget serves an org's plan budget (EXC-901); nil leaves the route unmounted.
	planBudget     *PlanBudgetHandler
	planBudgetGate func(http.Handler) http.Handler
	// retainedBackups lists the service backups held for the org's deleted projects; nil leaves the routes unmounted.
	retainedBackups     *RetainedBackupsHandler
	retainedBackupsGate func(http.Handler) http.Handler
	creditsGate         func(http.Handler) http.Handler
}

// SetCredits mounts the credit routes under each org.
func (h *OrgHandler) SetCredits(credits *CreditsHandler, gate func(http.Handler) http.Handler) {
	h.credits, h.creditsGate = credits, gate
}

// SetPlanBudget mounts the plan-budget read under each org.
func (h *OrgHandler) SetPlanBudget(planBudget *PlanBudgetHandler, gate func(http.Handler) http.Handler) {
	h.planBudget, h.planBudgetGate = planBudget, gate
}

// mountCreditRoutes is a no-op while no credit handler is wired, and on the
// handler-less value route tests build.
func (h *OrgHandler) mountCreditRoutes(r chi.Router) {
	if h != nil && h.credits != nil {
		h.credits.OrgRoutes(r, h.creditsGate)
	}
}

// SetOrgGuard makes inviting and accepting refuse an org whose owner is suspended.
func (h *OrgHandler) SetOrgGuard(guard *orgguard.Guard) { h.orgGuard = guard }

// SetNodePlacement wires the check a plan change must pass.
func (h *OrgHandler) SetNodePlacement(nodes NodePlacement) { h.nodes = nodes }

// SetPlanChangeHook runs after an org's plan changes: a lower plan re-runs the
// app disk rule on its apps (EXC-523).
func (h *OrgHandler) SetPlanChangeHook(hook func()) { h.planChanged = hook }

func NewOrgHandler(orgStore storage.OrgStore, userStore storage.UserStore) *OrgHandler {
	return &OrgHandler{orgStore: orgStore, userStore: userStore}
}

// SetInstanceStore wires the instance store so the project-member endpoints
// can confirm the URL's projectId actually belongs to the URL's orgId before
// operating on it. Without this, a member of org A could enumerate/manage the
// project members of a project owned by org B simply by putting B's projectId
// in the path. nil leaves the (legacy) behaviour where the org<->project link
// is not enforced — production always wires it.
func (h *OrgHandler) SetInstanceStore(s storage.InstanceStore) {
	h.instanceStore = s
}

// projectBelongsToOrg reports whether projectID is owned by orgID. Returns
// false when the instance store is wired and either the project is unknown or
// belongs to a different org. When the instance store is NOT wired it returns
// true (link not enforced) so self-hosted/legacy deployments keep working.
func (h *OrgHandler) projectBelongsToOrg(projectID, orgID string) bool {
	if h.instanceStore == nil {
		return true
	}
	inst, err := h.instanceStore.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return false
	}
	return inst.OrgID == orgID
}

// Routes wires all org endpoints. The isCloud flag gates the cloud-only
// multi-org lifecycle endpoints (create/delete) so self-hosted deployments
// can't spin up additional orgs beyond the bootstrapped default. Team /
// member / project management endpoints are available in both modes —
// self-hosted users still need to invite teammates to the default org.
// createLimits bound org creation (EXC-553).
func (h *OrgHandler) Routes(r chi.Router, isCloud bool, createLimits ...func(http.Handler) http.Handler) {
	r.Get("/", h.ListMyOrgs)
	r.Post("/invites/accept", h.AcceptInvite)
	if isCloud {
		// Cloud-only: multi-org creation. Self-hosted has one default org.
		r.With(createLimits...).Post("/", h.CreateOrg)
	}
	r.Route("/{orgId}", func(r chi.Router) {
		r.Use(h.refuseSuspendedMemberWrites)
		r.Get("/", h.GetOrg)
		r.Patch("/", h.UpdateOrg)
		if isCloud {
			// Cloud-only: deleting orgs. Default org is permanent in self-hosted.
			r.Delete("/", h.DeleteOrg)
		}

		// Team/member management — available in both modes.
		r.Route("/members", func(r chi.Router) {
			r.Get("/", h.ListOrgMembers)
			r.Post("/", h.InviteOrgMember)
			r.Patch(routeUserID, h.UpdateOrgMemberRole)
			r.Delete(routeUserID, h.RemoveOrgMember)
		})

		r.Get("/invites", h.ListPendingInvites)

		h.mountCreditRoutes(r)
		h.mountPlanBudgetRoutes(r)
		h.mountRetainedBackupRoutes(r)

		r.Route("/projects/{projectId}/members", func(r chi.Router) {
			r.Get("/", h.ListProjectMembers)
			r.Post("/", h.AddProjectMember)
			r.Patch(routeUserID, h.UpdateProjectMemberRole)
			r.Delete(routeUserID, h.RemoveProjectMember)
		})
	})
}

func (h *OrgHandler) CreateOrg(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, "authentication required", http.StatusUnauthorized)
		return
	}

	var req struct {
		Name string `json:"name"`
		Slug string `json:"slug"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, errInvalidRequest, http.StatusBadRequest)
		return
	}
	name, ok := domain.NormalizeOrgName(req.Name)
	if !ok {
		httpError(w, errOrgNameLength, http.StatusBadRequest)
		return
	}
	if !isValidSlug(req.Slug) {
		httpError(w, "slug must be 2-50 lowercase alphanumeric characters or hyphens", http.StatusBadRequest)
		return
	}

	org := &domain.Org{
		ID:      uuid.New().String(),
		Name:    name,
		Slug:    req.Slug,
		Tier:    domain.Free,
		OwnerID: user.ID,
	}

	err := h.orgStore.CreateOrgWithOwner(r.Context(), org, storage.FreeOrgsPerUser)
	switch {
	case errors.Is(err, storage.ErrFreeOrgLimitReached):
		httpError(w, errFreeOrgLimit, http.StatusConflict)
		return
	case errors.Is(err, storage.ErrOrgSlugTaken):
		httpError(w, "an organization with this slug already exists", http.StatusConflict)
		return
	case err != nil:
		log.Printf("ERROR: create org for %s: %v", user.ID, err)
		httpError(w, "failed to create org", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
	writeJSON(w, org)
}

const (
	errOrgNameLength = "organization name must be 1-64 characters"
	errFreeOrgLimit  = "you already own a free organization; each account can own one free organization"
)

func (h *OrgHandler) ListMyOrgs(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, "authentication required", http.StatusUnauthorized)
		return
	}

	// A platform admin lists the orgs they belong to like anyone else; every
	// customer org is reached through the admin console (EXC-757).
	orgs, err := h.orgStore.FindOrgsByUser(r.Context(), user.ID)

	if err != nil {
		httpError(w, "failed to list orgs", http.StatusInternalServerError)
		return
	}
	if orgs == nil {
		orgs = []*domain.Org{}
	}
	writeJSON(w, orgs)
}

func (h *OrgHandler) GetOrg(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	orgID := chi.URLParam(r, "orgId")

	// Must be a member or platform admin
	if !h.isMemberOrPlatformAdmin(r, orgID, user.ID) {
		httpError(w, errOrgNotFound, http.StatusNotFound)
		return
	}

	org, err := h.orgStore.FindOrgByID(r.Context(), orgID)
	if err != nil {
		httpError(w, errOrgNotFound, http.StatusNotFound)
		return
	}
	writeJSON(w, org)
}

func (h *OrgHandler) UpdateOrg(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	orgID := chi.URLParam(r, "orgId")

	if !h.hasOrgPermission(r, orgID, user.ID, auth.OrgPermUpdateOrg) {
		h.denyOrgAction(w, r, orgID, user.ID, errInsufficientPerms)
		return
	}

	org, err := h.orgStore.FindOrgByID(r.Context(), orgID)
	if err != nil {
		httpError(w, errOrgNotFound, http.StatusNotFound)
		return
	}

	var req struct {
		Name *string          `json:"name,omitempty"`
		Tier *domain.TierType `json:"tier,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, errInvalidRequest, http.StatusBadRequest)
		return
	}
	if req.Name != nil {
		name, ok := domain.NormalizeOrgName(*req.Name)
		if !ok {
			httpError(w, errOrgNameLength, http.StatusBadRequest)
			return
		}
		org.Name = name
	}
	if req.Tier != nil {
		if !auth.HasPermission(user.Role, auth.PermManageOrgs) {
			httpError(w, "only the platform can change an organization's plan", http.StatusForbidden)
			return
		}
		if !domain.IsValidTier(*req.Tier) {
			httpError(w, "invalid tier: must be FREE, STANDARD, or ENTERPRISE", http.StatusBadRequest)
			return
		}
		if !h.planFitsThePlatform(w, r, org.ID, *req.Tier) {
			return
		}
		org.Tier = *req.Tier
	}

	if err := h.orgStore.UpdateOrg(r.Context(), org); err != nil {
		httpError(w, "failed to update org", http.StatusInternalServerError)
		return
	}
	if req.Tier != nil && h.planChanged != nil {
		h.planChanged()
	}
	writeJSON(w, org)
}

// planFitsThePlatform refuses a plan whose instances the platform's nodes
// cannot spread, and reports whether the change may go ahead. Projects the
// org creates or restores next are built at this plan.
func (h *OrgHandler) planFitsThePlatform(w http.ResponseWriter, r *http.Request, orgID string, tier domain.TierType) bool {
	if h.nodes == nil {
		httpError(w, errNodePlacementUnchecked, http.StatusServiceUnavailable)
		return false
	}
	if guard, ok := h.nodes.(copiesGuard); ok {
		if err := guard.RequireOrgCopiesWithin(r.Context(), orgID, tier); err != nil {
			if errors.Is(err, service.ErrCopiesAbovePlan) {
				httpError(w, safeError(err), http.StatusConflict)
				return false
			}
			log.Printf("plan change refused: copies check for org %s: %v", orgID, err)
			httpError(w, errNodePlacementUnchecked, http.StatusServiceUnavailable)
			return false
		}
	}
	err := h.nodes.RequireNodesForTier(r.Context(), tier)
	if err == nil {
		return true
	}
	if !writeNodePlacementError(w, err) {
		log.Printf("plan change refused: %v", err)
		httpError(w, errNodePlacementUnchecked, http.StatusServiceUnavailable)
	}
	return false
}

const errOrgHasProjects = "delete this organization's projects first"

// orgHasProjects reports whether any project, in any state, still belongs to
// the org. The store refuses the delete too; this gives the clear answer first.
func (h *OrgHandler) orgHasProjects(orgID string) bool {
	if h.instanceStore == nil {
		return false
	}
	instances, err := h.instanceStore.FindAll()
	if err != nil {
		return true
	}
	for _, inst := range instances {
		if inst.OrgID == orgID {
			return true
		}
	}
	return false
}

func (h *OrgHandler) DeleteOrg(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	orgID := chi.URLParam(r, "orgId")

	if !h.hasOrgPermission(r, orgID, user.ID, auth.OrgPermDeleteOrg) {
		h.denyOrgAction(w, r, orgID, user.ID, "only org owner can delete")
		return
	}

	if h.orgHasProjects(orgID) {
		httpError(w, errOrgHasProjects, http.StatusConflict)
		return
	}
	err := h.orgStore.DeleteOrg(r.Context(), orgID)
	if errors.Is(err, storage.ErrOrgHasProjects) {
		httpError(w, errOrgHasProjects, http.StatusConflict)
		return
	}
	if err != nil {
		httpError(w, "failed to delete org", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "deleted"})
}

// --- Org Members ---

func (h *OrgHandler) ListOrgMembers(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	orgID := chi.URLParam(r, "orgId")
	if !h.isMemberOrPlatformAdmin(r, orgID, user.ID) {
		httpError(w, errOrgNotFound, http.StatusNotFound)
		return
	}

	members, err := h.orgStore.ListOrgMembers(r.Context(), orgID)
	if err != nil {
		httpError(w, "failed to list members", http.StatusInternalServerError)
		return
	}
	if members == nil {
		members = []*domain.OrgMember{}
	}
	writeJSON(w, members)
}

func (h *OrgHandler) InviteOrgMember(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	orgID := chi.URLParam(r, "orgId")

	if !h.hasOrgPermission(r, orgID, user.ID, auth.OrgPermManageMembers) {
		h.denyOrgAction(w, r, orgID, user.ID, errInsufficientPerms)
		return
	}

	var req struct {
		UserID string `json:"userId"`
		Email  string `json:"email"`
		Role   string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, errInvalidRequest, http.StatusBadRequest)
		return
	}
	if req.Role == "" {
		httpError(w, "role is required", http.StatusBadRequest)
		return
	}
	if !isValidOrgRole(req.Role) {
		httpError(w, "invalid role: must be admin, developer, or viewer", http.StatusBadRequest)
		return
	}
	if req.UserID == "" && req.Email == "" {
		httpError(w, "userId or email is required", http.StatusBadRequest)
		return
	}

	h.resolveAndAddMember(w, r, orgID, req.UserID, req.Email, req.Role)
}

const errInvalidProjectRole = "invalid role: must be admin, editor, or viewer"

// isValidProjectRole checks the role names a project member may hold.
func isValidProjectRole(role string) bool {
	switch role {
	case domain.ProjectRoleAdmin, domain.ProjectRoleEditor, domain.ProjectRoleViewer:
		return true
	}
	return false
}

// isValidOrgRole checks if the role is one of the allowed org-level roles.
func isValidOrgRole(role string) bool {
	switch role {
	case domain.OrgRoleAdmin, domain.OrgRoleDeveloper, domain.OrgRoleViewer:
		return true
	}
	return false
}

// resolveAndAddMember files a pending invite and nothing else: nobody joins an
// org without accepting with their own verified address. An address is never
// looked up, and a user id only supplies that user's address, so the answer is
// the same whether or not they have an account or are already a member.
func (h *OrgHandler) resolveAndAddMember(w http.ResponseWriter, r *http.Request, orgID, userID, email, role string) {
	if userID != "" {
		var ok bool
		if email, ok = h.inviteeAddress(w, r, userID); !ok {
			return
		}
	}
	if isServiceAccountAddress(email) {
		httpError(w, errServiceAccountMember, http.StatusBadRequest)
		return
	}
	if !isEmailAddress(email) {
		httpError(w, "enter a valid e-mail address, like name@example.com", http.StatusBadRequest)
		return
	}
	h.createInviteLink(w, r, orgID, email, role)
}

const errServiceAccountMember = "service accounts cannot be organization members"

// isServiceAccountAddress spots the internal service-account domain by its
// spelling, with no lookup: a service principal is platform-scoped and
// authenticates with a capability token, never through an org membership.
func isServiceAccountAddress(email string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(email)), serviceAccountEmail)
}

// inviteeAddress is the address of the user an invite names by id.
func (h *OrgHandler) inviteeAddress(w http.ResponseWriter, r *http.Request, userID string) (string, bool) {
	if h.userStore == nil {
		httpError(w, errAddMemberFailed, http.StatusInternalServerError)
		return "", false
	}
	user, err := h.userStore.FindUserByID(r.Context(), userID)
	if err != nil {
		log.Printf("invite: look up user: %v", err)
		httpError(w, errAddMemberFailed, http.StatusInternalServerError)
		return "", false
	}
	if user == nil {
		httpError(w, "user not found", http.StatusNotFound)
		return "", false
	}
	if user.IsService() {
		httpError(w, errServiceAccountMember, http.StatusBadRequest)
		return "", false
	}
	return user.Email, true
}

func (h *OrgHandler) UpdateOrgMemberRole(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	orgID := chi.URLParam(r, "orgId")

	if !h.hasOrgPermission(r, orgID, user.ID, auth.OrgPermManageMembers) {
		h.denyOrgAction(w, r, orgID, user.ID, errInsufficientPerms)
		return
	}

	var req struct {
		Role string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, errInvalidRequest, http.StatusBadRequest)
		return
	}

	// Validate role
	validOrgRoles := map[string]bool{
		domain.OrgRoleAdmin: true, domain.OrgRoleDeveloper: true, domain.OrgRoleViewer: true,
	}
	if !validOrgRoles[req.Role] {
		httpError(w, "invalid role: must be admin, developer, or viewer", http.StatusBadRequest)
		return
	}

	member := storage.MemberChange{OrgID: orgID, ActorID: user.ID, UserID: chi.URLParam(r, "userId")}
	if err := h.orgStore.UpdateOrgMemberRole(r.Context(), member, req.Role); err != nil {
		writeOrgMemberChangeError(w, err, "failed to update role")
		return
	}
	writeJSON(w, map[string]string{"status": "updated"})
}

func (h *OrgHandler) RemoveOrgMember(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	orgID := chi.URLParam(r, "orgId")

	if !h.hasOrgPermission(r, orgID, user.ID, auth.OrgPermManageMembers) {
		h.denyOrgAction(w, r, orgID, user.ID, errInsufficientPerms)
		return
	}
	if !h.orgAllowsChange(w, r, orgID) {
		return
	}

	member := storage.MemberChange{OrgID: orgID, ActorID: user.ID, UserID: chi.URLParam(r, "userId")}
	if err := h.orgStore.RemoveOrgMember(r.Context(), member); err != nil {
		writeOrgMemberChangeError(w, err, "failed to remove member")
		return
	}
	writeJSON(w, map[string]string{"status": "removed"})
}

// writeOrgMemberChangeError answers a refused membership change with its
// reason and anything else with a plain failure.
func writeOrgMemberChangeError(w http.ResponseWriter, err error, failure string) {
	switch {
	case errors.Is(err, storage.ErrOrgMemberNotFound):
		httpError(w, storage.ErrOrgMemberNotFound.Error(), http.StatusNotFound)
	case errors.Is(err, storage.ErrLastOwner):
		httpError(w, storage.ErrLastOwner.Error(), http.StatusConflict)
	default:
		log.Printf("org member change: %v", err)
		httpError(w, failure, http.StatusInternalServerError)
	}
}

// --- Project Members ---

// errNotOrgMember is the answer for a project member who is not in the org;
// it does not say whether such a user exists at all.
const errNotOrgMember = "that user is not a member of this organization"

// requireOrgMember reports whether userID belongs to the org, answering 404
// when it does not: project members are drawn from the org's members.
func (h *OrgHandler) requireOrgMember(w http.ResponseWriter, r *http.Request, orgID, userID string) bool {
	if userID == "" {
		httpError(w, "userId is required", http.StatusBadRequest)
		return false
	}
	member, err := h.orgStore.GetOrgMember(r.Context(), orgID, userID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Printf("add project member to %s: look up membership: %v", orgID, err)
		httpError(w, errAddMemberFailed, http.StatusInternalServerError)
		return false
	}
	if member == nil {
		httpError(w, errNotOrgMember, http.StatusNotFound)
		return false
	}
	return true
}

func writeProjectMemberAddError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrProjectMemberExists):
		httpError(w, "that person is already a member of this project; change their role in the list instead", http.StatusConflict)
	case errors.Is(err, storage.ErrUserNotFound):
		httpError(w, errNotOrgMember, http.StatusNotFound)
	case errors.Is(err, storage.ErrProjectNotFound):
		httpError(w, errMemberProjectGone, http.StatusNotFound)
	default:
		log.Printf("add project member: %v", err)
		httpError(w, errAddMemberFailed, http.StatusInternalServerError)
	}
}

func (h *OrgHandler) ListProjectMembers(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	orgID := chi.URLParam(r, "orgId")
	if !h.isMemberOrPlatformAdmin(r, orgID, user.ID) {
		httpError(w, errOrgNotFound, http.StatusNotFound)
		return
	}
	projectID := chi.URLParam(r, "projectId")
	if !h.projectBelongsToOrg(projectID, orgID) {
		httpError(w, errOrgNotFound, http.StatusNotFound)
		return
	}

	members, err := h.orgStore.ListProjectMembers(r.Context(), projectID)
	if err != nil {
		httpError(w, "failed to list members", http.StatusInternalServerError)
		return
	}
	if members == nil {
		members = []*domain.ProjectMember{}
	}
	writeJSON(w, members)
}

// projectMemberWriteAllowed refuses membership writes against a project being
// torn down: its member rows go with it, so a write here would either be lost
// or outlive the project it names.
func (h *OrgHandler) projectMemberWriteAllowed(w http.ResponseWriter, projectID string) bool {
	return !refuseWhileNotServable(w, h.instanceStore, projectID)
}

// memberWriteTarget checks that the caller may change the members of the project in the
// path and returns its org and project ids; when not it has already answered the request.
func (h *OrgHandler) memberWriteTarget(w http.ResponseWriter, r *http.Request) (orgID, projectID string, ok bool) {
	user := auth.GetUser(r.Context())
	orgID = chi.URLParam(r, "orgId")
	if !h.hasOrgPermission(r, orgID, user.ID, auth.OrgPermManageMembers) {
		h.denyOrgAction(w, r, orgID, user.ID, errInsufficientPerms)
		return "", "", false
	}
	if !h.orgAllowsChange(w, r, orgID) {
		return "", "", false
	}
	projectID = chi.URLParam(r, "projectId")
	if !h.projectBelongsToOrg(projectID, orgID) {
		httpError(w, errOrgNotFound, http.StatusNotFound)
		return "", "", false
	}
	return orgID, projectID, h.projectMemberWriteAllowed(w, projectID)
}

func (h *OrgHandler) AddProjectMember(w http.ResponseWriter, r *http.Request) {
	orgID, projectID, ok := h.memberWriteTarget(w, r)
	if !ok {
		return
	}

	var req struct {
		UserID string `json:"userId"`
		Role   string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, errInvalidRequest, http.StatusBadRequest)
		return
	}

	if !isValidProjectRole(req.Role) {
		httpError(w, errInvalidProjectRole, http.StatusBadRequest)
		return
	}

	if !h.requireOrgMember(w, r, orgID, req.UserID) {
		return
	}
	if err := h.orgStore.AddProjectMember(r.Context(), &domain.ProjectMember{
		ProjectID: projectID, OrgID: orgID, UserID: req.UserID, Role: req.Role,
	}); err != nil {
		writeProjectMemberAddError(w, err)
		return
	}

	w.WriteHeader(http.StatusCreated)
	writeJSON(w, map[string]string{"status": "added"})
}

func (h *OrgHandler) UpdateProjectMemberRole(w http.ResponseWriter, r *http.Request) {
	_, projectID, ok := h.memberWriteTarget(w, r)
	if !ok {
		return
	}

	var req struct {
		Role string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, errInvalidRequest, http.StatusBadRequest)
		return
	}

	if !isValidProjectRole(req.Role) {
		httpError(w, errInvalidProjectRole, http.StatusBadRequest)
		return
	}

	userID := chi.URLParam(r, "userId")
	if err := h.orgStore.UpdateProjectMemberRole(r.Context(), projectID, userID, req.Role); err != nil {
		httpError(w, "failed to update role", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "updated"})
}

func (h *OrgHandler) RemoveProjectMember(w http.ResponseWriter, r *http.Request) {
	_, projectID, ok := h.memberWriteTarget(w, r)
	if !ok {
		return
	}
	userID := chi.URLParam(r, "userId")
	if err := h.orgStore.RemoveProjectMember(r.Context(), projectID, userID); err != nil {
		httpError(w, "failed to remove member", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "removed"})
}

// --- Pending Invites ---

func (h *OrgHandler) ListPendingInvites(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	orgID := chi.URLParam(r, "orgId")
	if !h.isMemberOrPlatformAdmin(r, orgID, user.ID) {
		httpError(w, errOrgNotFound, http.StatusNotFound)
		return
	}

	invites, err := h.orgStore.ListPendingInvites(r.Context(), orgID)
	if err != nil {
		httpError(w, "failed to list invites", http.StatusInternalServerError)
		return
	}
	if invites == nil {
		invites = []*domain.PendingInvite{}
	}
	writeJSON(w, invites)
}

// --- Helpers ---

// isMemberOrPlatformAdmin is whether the caller belongs to the org. Only a
// platform service principal skips the lookup; a human platform admin reads and
// acts on another customer's org through the console, with a reason (EXC-757).
func (h *OrgHandler) isMemberOrPlatformAdmin(r *http.Request, orgID, userID string) bool {
	if auth.IsPlatformServicePrincipal(auth.GetUser(r.Context()), auth.GetToken(r.Context())) {
		return true
	}
	// A store that reports "no such member" as (nil, nil) rather than an error
	// must not read as membership, and must not be dereferenced below.
	member, err := h.orgStore.GetOrgMember(r.Context(), orgID, userID)
	return err == nil && member != nil
}

func (h *OrgHandler) hasOrgPermission(r *http.Request, orgID, userID string, perm auth.OrgPermission) bool {
	if auth.IsPlatformServicePrincipal(auth.GetUser(r.Context()), auth.GetToken(r.Context())) {
		return true
	}

	member, err := h.orgStore.GetOrgMember(r.Context(), orgID, userID)
	if err != nil || member == nil {
		return false
	}
	return auth.HasOrgPermission(member.Role, perm)
}

// denyOrgAction answers a refused org action. Someone outside the org is told
// it does not exist, whatever they tried, so the id confirms nothing; a member
// who lacks the role is told so.
func (h *OrgHandler) denyOrgAction(w http.ResponseWriter, r *http.Request, orgID, userID, message string) {
	member, err := h.orgStore.GetOrgMember(r.Context(), orgID, userID)
	if err != nil || member == nil {
		httpError(w, errOrgNotFound, http.StatusNotFound)
		return
	}
	httpError(w, message, http.StatusForbidden)
}

// refuseSuspendedMemberWrites answers 403 to a member's write on an org whose
// owner is abuse-suspended, so no org route can widen or rename it (EXC-845).
// DELETE stays open so a member can leave or clean up. Someone outside the org
// gets the handler's own 404, which keeps the suspension from being probed.
func (h *OrgHandler) refuseSuspendedMemberWrites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := auth.GetUser(r.Context())
		if user == nil || isReadOrDelete(r.Method) {
			next.ServeHTTP(w, r)
			return
		}
		if h.orgGuard == nil {
			writeOrgGuardError(w, orgguard.ErrCheckUnavailable)
			return
		}
		orgID := chi.URLParam(r, "orgId")
		member, err := h.orgStore.GetOrgMember(r.Context(), orgID, user.ID)
		switch {
		case errors.Is(err, sql.ErrNoRows), err == nil && member == nil:
			next.ServeHTTP(w, r)
			return
		case err != nil:
			writeOrgGuardError(w, fmt.Errorf("%w: read the membership: %w", orgguard.ErrCheckUnavailable, err))
			return
		}
		if h.orgAllowsChange(w, r, orgID) {
			next.ServeHTTP(w, r)
		}
	})
}

func isReadOrDelete(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodDelete:
		return true
	}
	return false
}

// SetRetainedBackups mounts the read-only list of held service backups under each org.
func (h *OrgHandler) SetRetainedBackups(retained *RetainedBackupsHandler, gate func(http.Handler) http.Handler) {
	h.retainedBackups, h.retainedBackupsGate = retained, gate
}

// mountRetainedBackupRoutes is a no-op while no held-backups handler is wired.
func (h *OrgHandler) mountRetainedBackupRoutes(r chi.Router) {
	if h != nil && h.retainedBackups != nil {
		h.retainedBackups.OrgRoutes(r, h.retainedBackupsGate)
	}
}

// mountPlanBudgetRoutes is a no-op while no plan-budget handler is wired.
func (h *OrgHandler) mountPlanBudgetRoutes(r chi.Router) {
	if h != nil && h.planBudget != nil {
		h.planBudget.OrgRoutes(r, h.planBudgetGate)
	}
}

// orgAllowsChange answers the request and returns false when the org guard
// refuses a change to the org (suspended or otherwise held).
func (h *OrgHandler) orgAllowsChange(w http.ResponseWriter, r *http.Request, orgID string) bool {
	if h.orgGuard == nil {
		writeOrgGuardError(w, orgguard.ErrCheckUnavailable)
		return false
	}
	if err := h.orgGuard.CheckOrg(r.Context(), orgID); err != nil {
		writeOrgGuardError(w, err)
		return false
	}
	return true
}
