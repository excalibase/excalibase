package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/sharedvars"
)

const (
	auditSharedVariableCreate = "project.shared_variable.create"
	auditSharedVariableUpdate = "project.shared_variable.update"
	auditSharedVariableDelete = "project.shared_variable.delete"
)

// SharedVariablesAPI is the slice of the shared-variable store this handler uses.
type SharedVariablesAPI interface {
	Names(projectID string) ([]string, error)
	Get(projectID, name string) (string, error)
	Put(projectID, name, value string) (created bool, err error)
	Delete(projectID, name string) error
}

// SharedVariablesHandler serves /api/projects/{projectId}/shared-variables (EXC-868): values the
// project's apps take by writing ${{ shared.NAME }} in a variable. A value is secret-grade: it is
// stored in the vault, shown only to a Developer or above on a token that can write, never
// returned by a write, and never logged. Every change is audited by name.
type SharedVariablesHandler struct {
	store SharedVariablesAPI
	audit auditWriter
}

func NewSharedVariablesHandler(store SharedVariablesAPI, audit auditWriter) *SharedVariablesHandler {
	return &SharedVariablesHandler{store: store, audit: audit}
}

func (h *SharedVariablesHandler) Routes(r chi.Router) {
	r.Get("/", h.list)
	r.Put(routeNameParam, h.put)
	r.Delete(routeNameParam, h.remove)
}

type sharedVariableView struct {
	Name  string `json:"name"`
	Value string `json:"value,omitempty"`
}

// sharedVariableWrite is what a write answers: the name and whether it was new, never the value.
type sharedVariableWrite struct {
	Name    string `json:"name"`
	Created bool   `json:"created"`
}

type sharedVariableRemoval struct {
	Name    string `json:"name"`
	Deleted bool   `json:"deleted"`
}

type sharedVariablesResponse struct {
	ProjectID string `json:"projectId"`
	// ValuesVisible is whether values are in this answer; a Viewer, or a token that cannot write, gets names only.
	ValuesVisible bool                 `json:"valuesVisible"`
	CanChange     bool                 `json:"canChange"`
	Max           int                  `json:"max"`
	Variables     []sharedVariableView `json:"variables"`
}

// callerMayReadSharedValues is the rule for app variables too: Developer and above, and never through a
// token that could not write what it reads.
func callerMayReadSharedValues(r *http.Request) bool {
	return callerMay(r, authz.ProjectReadSharedVariableValues) && auth.TokenMayRevealSecrets(auth.GetToken(r.Context()))
}

func (h *SharedVariablesHandler) list(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	names, err := h.store.Names(projectID)
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	showValues := callerMayReadSharedValues(r)
	variables := make([]sharedVariableView, 0, len(names))
	for _, name := range names {
		view := sharedVariableView{Name: name}
		if showValues {
			view.Value, err = h.store.Get(projectID, name)
			if errors.Is(err, sharedvars.ErrNotFound) {
				continue // deleted since the names were read
			}
			if err != nil {
				h.fail(w, projectID, err)
				return
			}
		}
		variables = append(variables, view)
	}
	writeJSON(w, sharedVariablesResponse{
		ProjectID: projectID, ValuesVisible: showValues, CanChange: callerMay(r, authz.ProjectUpdateSharedVariables),
		Max: sharedvars.MaxVariables, Variables: variables,
	})
}

func (h *SharedVariablesHandler) put(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	value, ok := readSecretValue(w, r)
	if !ok {
		return
	}
	name := chi.URLParam(r, "name")
	created, err := h.store.Put(projectID, name, value)
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	action, status := auditSharedVariableUpdate, http.StatusOK
	if created {
		action, status = auditSharedVariableCreate, http.StatusCreated
	}
	h.record(r, projectID, action, name)
	writeJSONStatus(w, status, sharedVariableWrite{Name: name, Created: created})
}

func (h *SharedVariablesHandler) remove(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	name := chi.URLParam(r, "name")
	if err := h.store.Delete(projectID, name); err != nil {
		h.fail(w, projectID, err)
		return
	}
	h.record(r, projectID, auditSharedVariableDelete, name)
	writeJSON(w, sharedVariableRemoval{Name: name, Deleted: true})
}

// ready fails closed while no store is wired.
func (h *SharedVariablesHandler) ready(w http.ResponseWriter, r *http.Request) (string, bool) {
	projectID, ok := projectIDFromPath(w, r)
	if !ok {
		return "", false
	}
	// A project container keeps no shared variables: apps resolve them by their database's id, so a value
	// filed under a container id could never be read and nothing would remove it.
	if domain.IsContainerID(projectID) {
		httpError(w, errNotFound, http.StatusNotFound)
		return "", false
	}
	if h.store == nil {
		httpError(w, "shared variables are unavailable: no vault is configured", http.StatusServiceUnavailable)
		return "", false
	}
	return projectID, true
}

// fail answers from the store's named failures; anything else is logged without detail a caller could
// use and answered as an opaque error. No value is ever part of an error.
func (h *SharedVariablesHandler) fail(w http.ResponseWriter, projectID string, err error) {
	switch {
	case errors.Is(err, sharedvars.ErrInvalidName):
		httpError(w, "a name starts with a letter or underscore and holds letters, digits and underscores", http.StatusBadRequest)
	case errors.Is(err, sharedvars.ErrNotFound):
		httpError(w, errNotFound, http.StatusNotFound)
	case errors.Is(err, edgefn.ErrSecretsBusy):
		httpError(w, "another change to this project's variables is running; retry in a moment", http.StatusServiceUnavailable)
	case errors.Is(err, sharedvars.ErrLimitReached):
		httpError(w, err.Error(), http.StatusConflict)
	default:
		log.Printf("ERROR: shared variables of %s: %v", safeLog(projectID), err)
		httpError(w, "the shared variables could not be read or saved", http.StatusInternalServerError)
	}
}

func (h *SharedVariablesHandler) record(r *http.Request, projectID, action, name string) {
	if h.audit == nil {
		return
	}
	details, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		log.Printf(auditFailureFormat, action, safeLog(projectID), err)
		return
	}
	now := time.Now()
	entry := &domain.AuditEntry{UserID: actorID(r), Action: action, Resource: auditResourceProject, ResourceID: projectID, ProjectID: projectID,
		Details: string(details), IPAddress: clientIP(r), Timestamp: &now}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf(auditFailureFormat, action, safeLog(projectID), err)
	}
}
