package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	statusPartial        = "partial"
	auditResourceProject = "project"
	serviceKindApp       = "app"
	serviceKindSite      = "site"
)

// ContainerTeardownStore is what finishing a stuck container reads and sweeps.
type ContainerTeardownStore interface {
	FindProject(ctx context.Context, id string) (*domain.Project, error)
	// StuckServices lists the apps and sites still hanging on a container.
	StuckServices(ctx context.Context, containerID string) ([]domain.StuckService, error)
	// ClearDerivedRows deletes a marked container's metric samples and pause records: derived
	// data and bookkeeping that nothing needs once the services are gone. It never touches backups.
	ClearDerivedRows(ctx context.Context, containerID string) error
	// HoldingBackups lists the ids of the service backups that still hold the container.
	HoldingBackups(ctx context.Context, containerID string) ([]string, error)
	// SweepContainer removes this one container if nothing holds it any more, and says whether it did.
	SweepContainer(ctx context.Context, containerID string) (bool, error)
}

// StuckServiceRemover removes an app or a site through its normal teardown.
type StuckServiceRemover interface {
	DeleteApp(ctx context.Context, projectID, appID string, confirmDeleteDisk bool) error
	DeleteSite(ctx context.Context, projectID, siteID string) error
}

// SetContainerTeardown wires the finish-teardown action; without it the route answers 503.
func (h *AdminHandler) SetContainerTeardown(store ContainerTeardownStore, remover StuckServiceRemover) {
	h.teardownStore, h.teardownRemover = store, remover
}

type finishTeardownBody struct {
	Reason            string `json:"reason"`
	ConfirmDeleteDisk bool   `json:"confirmDeleteDisk"`
}

// reasonDiskUnconfirmed and reasonFailed are the fixed codes a failed removal is reported with, so an
// admin knows a retry with confirmDeleteDisk is what an app with a disk needs, without internal text.
const (
	reasonDiskUnconfirmed = "disk_unconfirmed"
	reasonFailed          = "failed"
	reusedNote            = "the project was reused and is active again; nothing more was removed"
)

type stuckFailure struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type finishTeardownResult struct {
	Status           string         `json:"status"`
	ContainerID      string         `json:"containerId"`
	RemovedApps      int            `json:"removedApps"`
	RemovedSites     int            `json:"removedSites"`
	Failed           []stuckFailure `json:"failed"`
	ContainerRemoved bool           `json:"containerRemoved"`
	// HoldingBackups are service backups this action never deletes: they go only through the
	// normal retention and delete path, because deleting a backup for good is a person's choice.
	HoldingBackups []string `json:"holdingBackups"`
	Note           string   `json:"note,omitempty"`
}

const backupsHoldNote = "service backups still hold this project; the sweep removes it once their retention clears them or they are deleted through the normal backup path"

// FinishTeardown removes the apps and sites a container marked DELETED still holds, through
// their normal teardown, then lets the sweep remove the container. It is the way out of a
// container the old binary's delete left behind (EXC-764 plan section 4). Always audited.
func (h *AdminHandler) FinishTeardown(w http.ResponseWriter, r *http.Request) {
	if h.teardownStore == nil || h.teardownRemover == nil {
		httpError(w, "finish teardown is not available", http.StatusServiceUnavailable)
		return
	}
	containerID := chi.URLParam(r, snapshotProjectParam)
	if !domain.IsContainerID(containerID) {
		httpError(w, errNotFound, http.StatusNotFound)
		return
	}
	body, ok := decodeFinishTeardown(w, r)
	if !ok {
		return
	}
	container, err := h.teardownStore.FindProject(r.Context(), containerID)
	if errors.Is(err, storage.ErrContainerNotFound) {
		httpError(w, errNotFound, http.StatusNotFound)
		return
	}
	if err != nil {
		log.Printf("ERROR: finish teardown of %s: %v", containerID, err)
		httpError(w, errContainerFailed, http.StatusInternalServerError)
		return
	}
	if container.Status != domain.ProjectDeleted {
		httpError(w, "this project is not stuck in deletion; delete it through its own routes", http.StatusConflict)
		return
	}
	if err := h.refuseRemoving(r.Context()); err != nil {
		writeIfPoolBusy(w, err)
		return
	}
	result, err := h.finishContainer(r.Context(), containerID, body.ConfirmDeleteDisk)
	h.auditFireAndForget(r, &domain.AuditEntry{
		UserID: auditUserID(r), Action: "admin.finish_teardown", Resource: auditResourceProject, ResourceID: containerID,
		Details: fmt.Sprintf("org=%s apps=%d sites=%d failed=%d error=%t reason=%q", container.OrgID, result.RemovedApps, result.RemovedSites, len(result.Failed), err != nil, cleanAdminReason(body.Reason)),
	})
	if err != nil {
		log.Printf("ERROR: finish teardown of %s: %v", containerID, err)
		httpError(w, errContainerFailed, http.StatusInternalServerError)
		return
	}
	writeJSON(w, result)
}

// refuseRemoving asks whether our rows may be older than what stands outside; a server wired without the service removes nothing by them.
func (h *AdminHandler) refuseRemoving(ctx context.Context) error {
	if h.provSvc == nil {
		return nil
	}
	return h.provSvc.RefuseRemoving(ctx)
}

func decodeFinishTeardown(w http.ResponseWriter, r *http.Request) (finishTeardownBody, bool) {
	var body finishTeardownBody
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
	if err != nil && !errors.Is(err, io.EOF) {
		httpError(w, errInvalidRequest, http.StatusBadRequest)
		return body, false
	}
	if cleanAdminReason(body.Reason) == "" {
		httpError(w, errAdminReasonRequired, http.StatusBadRequest)
		return body, false
	}
	return body, true
}

// finishContainer removes what it can, in order, and reports what would not go. The result is
// never nil, so the caller can audit what was done even when a later step failed.
func (h *AdminHandler) finishContainer(ctx context.Context, containerID string, confirmDisk bool) (*finishTeardownResult, error) {
	result := &finishTeardownResult{Status: "finished", ContainerID: containerID, Failed: []stuckFailure{}, HoldingBackups: []string{}}
	stillMarked, err := h.removeStuckServices(ctx, containerID, confirmDisk, result)
	if err != nil {
		return result, err
	}
	if !stillMarked {
		result.Status, result.Note = statusPartial, reusedNote
		return result, nil
	}
	if err := h.teardownStore.ClearDerivedRows(ctx, containerID); err != nil {
		return result, err
	}
	if result.ContainerRemoved, err = h.teardownStore.SweepContainer(ctx, containerID); err != nil {
		return result, err
	}
	if !result.ContainerRemoved {
		if h.reused(ctx, containerID) {
			result.Status, result.Note = statusPartial, reusedNote
			return result, nil
		}
		if result.HoldingBackups, err = h.teardownStore.HoldingBackups(ctx, containerID); err != nil {
			return result, err
		}
		if len(result.HoldingBackups) > 0 {
			result.Note = backupsHoldNote
		}
	}
	if len(result.Failed) > 0 || !result.ContainerRemoved {
		result.Status = statusPartial
	}
	return result, nil
}

// reused says whether the container is no longer marked DELETED: a reuse made it active again
// before the sweep, so what is left is live and not stuck.
func (h *AdminHandler) reused(ctx context.Context, containerID string) bool {
	container, err := h.teardownStore.FindProject(ctx, containerID)
	if err != nil {
		log.Printf("WARN: finish teardown of %s could not look the container up again: %v", containerID, err)
		return false
	}
	return container.Status != domain.ProjectDeleted
}

// removeStuckServices removes the apps and sites one at a time and carries on past a failure. It
// looks at the container again before each removal and stops, saying so, when a reuse made it
// active: its apps and sites are then live, not stuck.
func (h *AdminHandler) removeStuckServices(ctx context.Context, containerID string, confirmDisk bool, result *finishTeardownResult) (bool, error) {
	services, err := h.teardownStore.StuckServices(ctx, containerID)
	if err != nil {
		return true, err
	}
	for _, service := range services {
		container, err := h.teardownStore.FindProject(ctx, containerID)
		if err != nil {
			return true, err
		}
		if container.Status != domain.ProjectDeleted {
			return false, nil
		}
		if err := h.removeStuck(ctx, service, confirmDisk); err != nil {
			log.Printf("ERROR: finish teardown of %s: remove %s %s: %v", containerID, service.Kind, service.ID, err)
			result.Failed = append(result.Failed, stuckFailure{Kind: service.Kind, ID: service.ID, Reason: failureReason(err)})
			continue
		}
		if service.Kind == serviceKindApp {
			result.RemovedApps++
		} else {
			result.RemovedSites++
		}
	}
	return true, nil
}

func failureReason(err error) string {
	if errors.Is(err, service.ErrAppDiskDeleteUnconfirmed) {
		return reasonDiskUnconfirmed
	}
	return reasonFailed
}

func (h *AdminHandler) removeStuck(ctx context.Context, service domain.StuckService, confirmDisk bool) error {
	if service.Kind == serviceKindApp {
		return h.teardownRemover.DeleteApp(ctx, service.ProjectID, service.ID, confirmDisk)
	}
	return h.teardownRemover.DeleteSite(ctx, service.ProjectID, service.ID)
}

func auditUserID(r *http.Request) string {
	if user := auth.GetUser(r.Context()); user != nil {
		return user.ID
	}
	return ""
}
