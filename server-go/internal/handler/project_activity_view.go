package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// projectView is the project payload the GET / list endpoints return: the
// stored instance plus the last-seen marker from project_activity. The
// marker is joined at read time rather than persisted on the instance so the
// throttled activity writes never touch database_instances.
type projectView struct {
	*domain.DatabaseInstance
	LastSeenAt *domain.FlexTime `json:"lastSeenAt,omitempty"`
	// IdleWarnedAt is set while an idle-pause warning is outstanding.
	IdleWarnedAt *domain.FlexTime `json:"idleWarnedAt,omitempty"`
	// CanAddDatabase says whether this caller may add a database to the
	// project now (EXC-426). The Studio shows the control only on true; the
	// route's own Admin rule still decides.
	CanAddDatabase bool `json:"canAddDatabase"`
	// OwnerSuspended is set while the project's org owner is suspended, so the
	// Studio shows "Suspended" instead of the database's own status (EXC-757).
	OwnerSuspended bool `json:"ownerSuspended,omitempty"`
	// DatabaseState is set while no copy of the database is up, or none can be
	// read: the status then still reads what it was asked to be (EXC-1202).
	DatabaseState string `json:"databaseState,omitempty"`
}

// platformNames are the project fields that say how the platform names, places or runs a project.
// No caller of the project routes reads them: a platform admin reaches other customers' projects through
// the admin console, and Studio reads none of these but the single host's mode (EXC-1070).
var platformNames = []string{namespaceField, "infra", "storageClass"}

// namespaceField is the project field that names its cluster namespace.
const namespaceField = "namespace"

// MarshalJSON answers a project without the platform's own names. A single host's mode stays, because
// Studio hides what a single host lacks by it; a cluster's mode is the platform's business.
func (v projectView) MarshalJSON() ([]byte, error) {
	type shown projectView
	raw, err := json.Marshal(shown(v))
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	for _, name := range platformNames {
		delete(fields, name)
	}
	if v.DatabaseInstance == nil || v.DeploymentMode != domain.ModeDocker {
		delete(fields, "deploymentMode")
	}
	return json.Marshal(fields)
}

// SuspendedOrgsLookup names the orgs whose owner is suspended.
type SuspendedOrgsLookup func(ctx context.Context) (map[string]bool, error)

// SetSuspendedOrgs wires the suspended-owner lookup. Optional.
func (h *ProvisioningHandler) SetSuspendedOrgs(lookup SuspendedOrgsLookup) { h.suspendedOrgs = lookup }

// suspendedOrgSet reads the set once per response; a failure is logged and the
// projects stay unmarked rather than failing the listing.
func (h *ProvisioningHandler) suspendedOrgSet(ctx context.Context) map[string]bool {
	if h.suspendedOrgs == nil {
		return nil
	}
	orgs, err := h.suspendedOrgs(ctx)
	if err != nil {
		log.Printf("WARN: suspended owners lookup failed: %v", err)
		return nil
	}
	return orgs
}

// SetActivityStore wires the last-seen lookup. Optional: without it the
// endpoints return the bare instance.
func (h *ProvisioningHandler) SetActivityStore(s storage.ProjectActivityStore) { h.activity = s }

// projectResponse decorates one instance with its last-seen marker.
func (h *ProvisioningHandler) projectResponse(ctx context.Context, inst *domain.DatabaseInstance) projectView {
	inst = visibleTo(ctx, inst)
	view := projectView{DatabaseInstance: inst}
	if h.activity != nil {
		activity, ok, err := h.activity.GetProjectActivity(ctx, inst.ProjectID)
		if err != nil {
			log.Printf("WARN: project activity lookup failed: %v", err)
		}
		view = withActivity(inst, activity, ok)
	}
	view.OwnerSuspended = h.suspendedOrgSet(ctx)[inst.OrgID]
	view.DatabaseState = shownState(readDatabaseStates(ctx, h.databaseStates), inst)
	return view
}

// projectListResponse decorates a list with one activity read, not one per row.
func (h *ProvisioningHandler) projectListResponse(ctx context.Context, insts []*domain.DatabaseInstance) any {
	visible := make([]*domain.DatabaseInstance, len(insts))
	for i, inst := range insts {
		visible[i] = visibleTo(ctx, inst)
	}
	insts = visible
	if h.activity == nil && h.suspendedOrgs == nil && h.databaseStates == nil {
		plain := make([]projectView, 0, len(insts))
		for _, inst := range insts {
			plain = append(plain, projectView{DatabaseInstance: inst})
		}
		return plain
	}
	var byProject map[string]domain.ProjectActivity
	if h.activity != nil {
		var err error
		if byProject, err = h.activity.ListProjectActivity(ctx); err != nil {
			log.Printf("WARN: project activity list failed: %v", err)
		}
	}
	suspended, states := h.suspendedOrgSet(ctx), readDatabaseStates(ctx, h.databaseStates)
	out := make([]projectView, 0, len(insts))
	for _, inst := range insts {
		activity, ok := byProject[inst.ProjectID]
		view := withActivity(inst, activity, ok)
		view.OwnerSuspended = suspended[inst.OrgID]
		view.DatabaseState = shownState(states, inst)
		out = append(out, view)
	}
	return out
}

func withActivity(inst *domain.DatabaseInstance, activity domain.ProjectActivity, seen bool) projectView {
	view := projectView{DatabaseInstance: inst}
	if !seen {
		return view
	}
	view.LastSeenAt = &domain.FlexTime{Time: activity.LastSeenAt}
	if activity.IdleWarnedAt != nil {
		view.IdleWarnedAt = &domain.FlexTime{Time: *activity.IdleWarnedAt}
	}
	return view
}

// shownFailureReason words the reason of a failed add for a project that stayed.
func shownFailureReason(inst *domain.DatabaseInstance) string {
	if inst.NoDatabase && inst.Status != string(domain.StageFailed) {
		return domain.ForAddedDatabase(inst.FailureReason)
	}
	return inst.FailureReason
}

// visibleTo is the project as the caller may see it. The cluster's internal
// addresses and namespace are for platform admins and the console; a customer
// reaches the database through its public endpoint (EXC-759).
func visibleTo(ctx context.Context, inst *domain.DatabaseInstance) *domain.DatabaseInstance {
	shown := *inst
	shown.SavedCopies = service.SavedCopies(inst.RollbackLog)
	shown.EventsToCheck = service.EventsToCheck(inst.RollbackLog, time.Now())
	shown.CanResume = service.ResumeOffered(inst)
	failure := failureForCaller(ctx, shownFailureReason(inst), inst.RollbackLog)
	shown.FailureKind, shown.FailureMessage, shown.FailureReason, shown.RollbackLog = failure.Kind, failure.Message, failure.Reason, failure.RollbackLog
	if user := auth.GetUser(ctx); user != nil && auth.HasPermission(user.Role, auth.PermManageUsers) {
		return &shown
	}
	customer := shown
	customer.SavedCopies = shownSavedCopies(shown.SavedCopies)
	customer.RestoredFromBackupID = domain.ShownBackupID(shown.RestoredFromBackupID)
	customer.PauseBackupID = domain.ShownBackupID(shown.PauseBackupID)
	customer.CurrentStep, customer.FailureStep = customerStep(inst.CurrentStep), customerStep(inst.FailureStep)
	customer.DeletionError = deletionErrorForCaller(ctx, inst.DeletionError, inst.Namespace)
	customer.Host, customer.ReadOnlyHost, customer.Namespace = "", "", ""
	customer.PoolerHost, customer.MetricsEndpoint = "", ""
	return &customer
}

// SetServingGuard makes /info refuse a project whose owner is suspended (EXC-845).
func (h *ProvisioningHandler) SetServingGuard(guard *orgguard.Guard) { h.servingGuard = guard }

// refuseSuspendedProject answers 404 for a project the platform must stop
// serving because its owner is suspended, and 503 when that could not be
// checked, so a caller keeps its last good copy rather than a wrong one.
func (h *ProvisioningHandler) refuseSuspendedProject(w http.ResponseWriter, r *http.Request, projectID string) bool {
	err := h.servingGuard.CheckServingFresh(r.Context(), projectID)
	switch {
	case err == nil:
		return false
	case errors.Is(err, orgguard.ErrOrgSuspended):
		httpError(w, "project not found", http.StatusNotFound)
	default:
		writeNotJudged(w, fmt.Errorf("suspension check for /info of %s: %w", projectID, err))
	}
	return true
}

// resolveInfoOrg looks up the org metadata GetProjectInfo embeds in its
// response, writing the error response itself when it can't. Refuses to
// forge a slug from the raw org id — the auth service mints JWTs from this
// payload and a UUID-as-slug feeds downstream verification with the wrong
// `iss` claim, so any lookup failure is a 503 telling the caller to retry
// rather than caching a poisoned value.
func (h *ProvisioningHandler) resolveInfoOrg(w http.ResponseWriter, r *http.Request, orgID string) (*domain.Org, bool) {
	if h.orgStore == nil {
		httpError(w, "org store not configured", http.StatusServiceUnavailable)
		return nil, false
	}
	if orgID == "" {
		httpError(w, "project has no org assignment", http.StatusServiceUnavailable)
		return nil, false
	}
	org, err := awaited(r.Context(), func(ctx context.Context) (*domain.Org, error) {
		return h.orgStore.FindOrgByID(ctx, orgID)
	})
	if err != nil || org == nil {
		writeNotJudged(w, fmt.Errorf("org %s of a project: %w", orgID, err))
		return nil, false
	}
	return org, true
}
