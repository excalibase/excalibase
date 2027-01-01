package handler

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ContainerDatabaseAdder builds the database a project asks for and answers the request. It also deletes a
// project that has none, whose placeholder row only it can tell apart from a database.
type ContainerDatabaseAdder interface {
	AddToContainer(w http.ResponseWriter, r *http.Request, container *domain.Project)
	DeleteWithoutDatabase(w http.ResponseWriter, r *http.Request, services []domain.ProjectService, choice storage.BackupChoice) bool
	// CreateBareProject is Studio's database-less create: the project's row and its namespace.
	CreateBareProject(ctx context.Context, orgID, ownerID, name string) (*domain.ProvisioningResponse, error)
}

// A token limited to one project adds that project's first database, and no other.
const errBoundTokenAddsFirstOnly = "a token bound to one project can only add the project's first database"

const errDatabaseIDOnAdd = "this is a database id; add a database with its project's id"

// SetDatabaseAdder wires the add-database route.
func (h *ContainerProjectHandler) SetDatabaseAdder(adder ContainerDatabaseAdder) { h.databases = adder }

// AddDatabase adds a database to a project (EXC-943). Only the project's own id names it; the caller
// needs the right to create projects in the org, because the database spends the org's budget.
// Behind the IAM gate (always on) a database id never gets here: the gate cannot pin a project to it and answers
// 404 first (decision/scope.go; TestAddDatabaseRoute_IsMountedForTheProjectIdAndRefusesADatabaseId). The 409 below
// is what a router without that gate says.
func (h *ContainerProjectHandler) AddDatabase(w http.ResponseWriter, r *http.Request) {
	if !domain.IsContainerID(chi.URLParam(r, snapshotProjectParam)) {
		httpError(w, errDatabaseIDOnAdd, http.StatusConflict)
		return
	}
	if h.databases == nil {
		httpError(w, errNotFound, http.StatusNotFound)
		return
	}
	container, ok := h.containerForCaller(w, r, authz.DatabaseCreate)
	if !ok {
		return
	}
	h.databases.AddToContainer(w, r, container)
}

// AddToContainer reads the database settings as the legacy add reads them and builds the database in
// the container. A caller that prefers not to wait is answered 202 once the database is PROVISIONING.
func (h *ProvisioningHandler) AddToContainer(w http.ResponseWriter, r *http.Request, container *domain.Project) {
	ctx, bound := firstOnlyForBoundToken(r)
	var req domain.ProvisioningRequest
	statedTier, ok := decodeProvisioningRequest(w, r, &req)
	if !ok || !h.confirmStatedTier(w, r, container.OrgID, statedTier) || !h.settleOwnerPassword(w, &req) {
		return
	}
	notStarted, ok := h.creates.AllowDatabase(w, r, container, h.svc.ContainerIsEmpty(r.Context(), container.ID))
	if !ok {
		return
	}
	ownerID := auth.GetUser(r.Context()).ID
	if prefersRespondAsync(r) {
		resp, err := h.svc.AddContainerDatabaseInBackground(ctx, container.ID, ownerID, req)
		if err != nil {
			notStarted()
			writeContainerAddError(w, container.ID, err, bound)
			return
		}
		writeJSONStatus(w, http.StatusAccepted, shownOnce(r.Context(), resp, req.OwnerPassword))
		return
	}
	resp, err := h.svc.AddContainerDatabase(ctx, container.ID, ownerID, req)
	if err != nil {
		if !errors.Is(err, service.ErrAddStarted) {
			notStarted()
		}
		writeContainerAddError(w, container.ID, err, bound)
		return
	}
	writeJSON(w, shownOnce(r.Context(), resp, req.OwnerPassword))
}

// firstOnlyForBoundToken marks the add of a token limited to one project as one that may only be the project's first
// database, on either route that adds one.
func firstOnlyForBoundToken(r *http.Request) (context.Context, bool) {
	ctx := r.Context()
	if token := auth.GetToken(ctx); token != nil && token.ProjectID != "" {
		return service.WithFirstDatabaseOnly(ctx), true
	}
	return ctx, false
}

// writeContainerAddError answers a refused add; a token limited to one project that met a project already holding a
// database is told why, whatever else the add would say.
func writeContainerAddError(w http.ResponseWriter, containerID string, err error, bound bool) {
	if bound && errors.Is(err, storage.ErrProjectHasDatabase) {
		httpError(w, errBoundTokenAddsFirstOnly, http.StatusForbidden)
		return
	}
	writeAddDatabaseError(w, containerID, err)
}

// ContainerAddFailure is why a project's last add of a database failed, as the caller may read it.
type ContainerAddFailure struct {
	Kind    domain.FailureKind `json:"kind"`
	Message string             `json:"message,omitempty"`
	// Reason is the stored text, for platform staff only.
	Reason string    `json:"reason,omitempty"`
	At     time.Time `json:"at"`
}

func addFailureView(ctx context.Context, project *domain.Project) *ContainerAddFailure {
	if project.AddFailureReason == "" || project.AddFailureAt == nil {
		return nil
	}
	failure := failureForCaller(ctx, project.AddFailureReason, "")
	return &ContainerAddFailure{Kind: failure.Kind, Message: failure.Message, Reason: failure.Reason, At: *project.AddFailureAt}
}
