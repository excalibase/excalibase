// Package handler — API permissions (EXC-370 step C, docs/features/permissions.md).
//
// Mounted under /api/provision/{projectId}/ as permissions/, tracked-functions/
// and function-permissions/. The project sub-router already checks auth,
// project access and the Developer role; the engine reads GET permissions/
// with its policies:read capability and may write nothing here.
//
// Every successful write publishes "policies.{projectId}.changed" so every
// engine replica drops the project's cached permissions and schemas.
package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/docperm"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/permissions"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// maxPermissionBody bounds one permission object; 200 expression nodes fit
// many times over.
const maxPermissionBody = 64 << 10

const (
	routeTablePermission    = "/tables/{table}/roles/{role}/{operation}"
	routeTrackedFunction    = "/{function}"
	routeFunctionPermission = "/{function}/roles/{role}"

	errPermissionsUnavailable = "permissions could not be read"
	errPermissionsNotSaved    = "the change could not be saved"
)

// FunctionInspector reads a function's live definition, and a schema's
// tables, columns and relationships, from the project's own database.
type FunctionInspector interface {
	FunctionDetails(ctx context.Context, projectID, schemaName, name string) ([]schema.FunctionDetail, error)
	LiveSchema(ctx context.Context, projectID, schemaName string) (*permissions.LiveSchema, error)
}

// DocumentPermissionGuard judges a permission of a DocumentDB project against
// the collections it declared, with the engine's own rules (EXC-930).
type DocumentPermissionGuard interface {
	// SaveDocumentPermission checks the permission and, if the engine would
	// accept it, runs save, under the project's lease. A DocumentDB project the
	// document engine does not serve yet runs fallback under the lease instead
	// (applies false); any other project runs neither.
	SaveDocumentPermission(ctx context.Context, perm domain.TablePermission,
		save, fallback func() error) (applies bool, err error)
}

// PermissionHandler serves a project's API permissions.
type PermissionHandler struct {
	store     storage.PermissionStore
	projects  ProjectFinder
	inspector FunctionInspector
	publisher PolicyChangePublisher   // optional
	documents DocumentPermissionGuard // optional
}

func NewPermissionHandler(store storage.PermissionStore, projects ProjectFinder, inspector FunctionInspector) *PermissionHandler {
	return &PermissionHandler{store: store, projects: projects, inspector: inspector}
}

// SetPublisher wires the NATS publisher after construction.
func (h *PermissionHandler) SetPublisher(p PolicyChangePublisher) { h.publisher = p }

// SetDocumentGuard wires the check a DocumentDB project's permissions get.
func (h *PermissionHandler) SetDocumentGuard(g DocumentPermissionGuard) { h.documents = g }

// PermissionRoutes mounts under /permissions.
func (h *PermissionHandler) PermissionRoutes(r chi.Router) {
	r.Get("/", h.Document)
	r.Put(routeTablePermission, h.PutPermission)
	r.Delete(routeTablePermission, h.DeletePermission)
}

// TrackedFunctionRoutes mounts under /tracked-functions.
func (h *PermissionHandler) TrackedFunctionRoutes(r chi.Router) {
	r.Post("/", h.TrackFunction)
	r.Delete(routeTrackedFunction, h.UntrackFunction)
}

// FunctionPermissionRoutes mounts under /function-permissions.
func (h *PermissionHandler) FunctionPermissionRoutes(r chi.Router) {
	r.Put(routeFunctionPermission, h.PutFunctionPermission)
	r.Delete(routeFunctionPermission, h.DeleteFunctionPermission)
}

// Document is the engine's read: the project's whole permission set.
func (h *PermissionHandler) Document(w http.ResponseWriter, r *http.Request) {
	projectID, ok := knownProjectFromPath(w, r, h.projects)
	if !ok {
		return
	}
	doc, err := h.store.Document(r.Context(), projectID)
	if err != nil {
		log.Printf("permissions: read document of %s: %v", projectID, err)
		httpError(w, errPermissionsUnavailable, http.StatusInternalServerError)
		return
	}
	writeJSON(w, doc)
}

// tablePermissionFromPath validates the table, role and operation segments.
func tablePermissionFromPath(w http.ResponseWriter, r *http.Request) (domain.TablePermission, bool) {
	projectID, ok := projectIDFromPath(w, r)
	if !ok {
		return domain.TablePermission{}, false
	}
	perm := domain.TablePermission{
		ProjectID: projectID, Table: chi.URLParam(r, "table"),
		Role: chi.URLParam(r, "role"), Operation: chi.URLParam(r, "operation"),
	}
	for _, err := range []error{
		validateRuledName(perm.Table), permissions.ValidateRole(perm.Role),
		permissions.ValidateOperation(perm.Operation),
	} {
		if err != nil {
			httpError(w, err.Error(), http.StatusBadRequest)
			return domain.TablePermission{}, false
		}
	}
	return perm, true
}

// validateRuledName accepts a table's name, or a document collection's.
func validateRuledName(name string) error {
	if permissions.IsCollectionName(name) {
		return nil
	}
	return permissions.ValidateQualifiedName(name)
}

func (h *PermissionHandler) PutPermission(w http.ResponseWriter, r *http.Request) {
	perm, ok := tablePermissionFromPath(w, r)
	if !ok {
		return
	}
	body, ok := readPermissionBody(w, r)
	if !ok {
		return
	}
	definition, err := permissions.NormalizePermission(perm.Operation, body)
	if err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	perm.Definition = definition
	created, ok := h.checkAndSave(w, r, perm)
	if !ok {
		return
	}
	op := domain.OpChangeUpdate
	if created {
		op = domain.OpChangeCreate
	}
	h.publish(r.Context(), perm.ProjectID, domain.PermissionChangeKind, perm.Table, perm.Role+"/"+perm.Operation, op)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(definition)
}

func (h *PermissionHandler) DeletePermission(w http.ResponseWriter, r *http.Request) {
	perm, ok := tablePermissionFromPath(w, r)
	if !ok {
		return
	}
	err := h.store.DeletePermission(r.Context(), perm.ProjectID, perm.Table, perm.Role, perm.Operation)
	if errors.Is(err, storage.ErrPermissionNotFound) {
		httpError(w, errNotFound, http.StatusNotFound)
		return
	}
	if err != nil {
		h.saveFailed(w, perm.ProjectID, err)
		return
	}
	h.publish(r.Context(), perm.ProjectID, domain.PermissionChangeKind, perm.Table, perm.Role+"/"+perm.Operation,
		domain.OpChangeDelete)
	w.WriteHeader(http.StatusNoContent)
}

// checkAndSave judges a permission against what the project's engine serves
// and stores it: the declared collections of a DocumentDB project (checked and
// stored under the project lease), else the live schema.
func (h *PermissionHandler) checkAndSave(w http.ResponseWriter, r *http.Request, perm domain.TablePermission) (created, ok bool) {
	var saveErr error
	save := func() error {
		created, saveErr = h.store.PutPermission(r.Context(), perm)
		return saveErr
	}
	liveRan, liveRefused := false, false
	live := func() error {
		liveRan = true
		// Only a served collection may be ruled with capitals; an SQL table may not.
		if permissions.ValidateQualifiedName(perm.Table) != nil {
			httpError(w, "a table is schema.name in lower-case identifiers", http.StatusBadRequest)
			liveRefused = true
			return nil
		}
		if !h.matchesLiveSchema(w, r, perm, perm.Definition) {
			liveRefused = true
			return nil
		}
		return save()
	}
	var applies bool
	var err error
	if h.documents != nil {
		applies, err = h.documents.SaveDocumentPermission(r.Context(), perm, save, live)
	}
	if !liveRan && !applies && err == nil {
		err = live()
	}
	switch {
	case saveErr != nil:
		h.saveFailed(w, perm.ProjectID, saveErr)
		return false, false
	case liveRefused:
		return false, false
	}
	return created, documentVerdict(w, perm.ProjectID, err)
}

// documentVerdict answers a refused or failed document check; nil is a pass.
func documentVerdict(w http.ResponseWriter, projectID string, err error) bool {
	var refused *docperm.RuleError
	switch {
	case err == nil:
		return true
	case errors.As(err, &refused):
		httpError(w, refused.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, service.ErrMongoUsersUnavailable):
		httpError(w, err.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, service.ErrProjectOperationRunning) || unsettledOr(err, 0) != 0:
		httpError(w, safeError(err), http.StatusConflict)
	default:
		log.Printf("permissions: check against the declared collections of %s: %v", projectID, err)
		httpError(w, "the permission could not be checked against the declared collections", http.StatusInternalServerError)
	}
	return false
}

// matchesLiveSchema refuses what the engine would drop as permission_invalid
// (EXC-649): saved, it would hide the table from the role with no error.
func (h *PermissionHandler) matchesLiveSchema(w http.ResponseWriter, r *http.Request, perm domain.TablePermission,
	definition json.RawMessage) bool {
	source := func(ctx context.Context, schemaName string) (*permissions.LiveSchema, error) {
		return h.inspector.LiveSchema(ctx, perm.ProjectID, schemaName)
	}
	err := permissions.CheckLive(r.Context(), source, perm.Table, perm.Operation, definition)
	var refused *permissions.InvalidPermissionError
	switch {
	case err == nil:
		return true
	case errors.As(err, &refused):
		httpError(w, refused.Error(), http.StatusBadRequest)
	case errors.Is(err, projectdb.ErrNotServable):
		httpError(w, "project is not running; a permission is checked against its database", http.StatusConflict)
	case errors.Is(err, domain.ErrNoDatabase):
		httpError(w, domain.ErrNoDatabase.Error(), http.StatusConflict)
	default:
		log.Printf("permissions: read schema of %s for %s: %v", perm.ProjectID, perm.Table, err)
		databaseReadFailed(w, err, "could not read the project database's schema")
	}
	return false
}

// databaseReadFailed answers a read of the project's database that failed before anything was saved: as the SQL
// editor does when it cannot be reached, else with otherwise. 503, not 502: a proxy in front replaces the body of
// a 502 with its own page.
func databaseReadFailed(w http.ResponseWriter, err error, otherwise string) {
	if !writeIfDatabaseUnable(w, err, http.StatusServiceUnavailable) {
		httpError(w, otherwise, http.StatusServiceUnavailable)
	}
}

func readPermissionBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPermissionBody))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		httpError(w, "request body too large", http.StatusRequestEntityTooLarge)
		return nil, false
	}
	if err != nil {
		httpError(w, errInvalidBody, http.StatusBadRequest)
		return nil, false
	}
	return body, true
}

type trackFunctionRequest struct {
	Function         string  `json:"function"`
	InferPermissions *bool   `json:"inferPermissions"`
	SessionArgument  *string `json:"sessionArgument"`
}

type trackedFunctionAnswer struct {
	domain.TrackedFunction
	SecurityDefiner bool `json:"securityDefiner"`
}

// TrackFunction judges the function on its live definition: exposure follows
// volatility and is never taken from the request.
func (h *PermissionHandler) TrackFunction(w http.ResponseWriter, r *http.Request) {
	projectID, ok := projectIDFromPath(w, r)
	if !ok {
		return
	}
	req, ok := decodeTrackRequest(w, r)
	if !ok {
		return
	}
	schemaName, name, _ := strings.Cut(req.Function, ".")
	details, err := h.inspector.FunctionDetails(r.Context(), projectID, schemaName, name)
	if err != nil {
		inspectFailed(w, projectID, req.Function, err)
		return
	}
	decision, err := permissions.Trackable(details, req.SessionArgument)
	if errors.Is(err, permissions.ErrFunctionNotFound) {
		httpError(w, "function "+req.Function+" not found in the project database", http.StatusBadRequest)
		return
	}
	if err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	fn := domain.TrackedFunction{ProjectID: projectID, Function: req.Function, ExposedAs: decision.ExposedAs,
		InferPermissions: req.InferPermissions == nil || *req.InferPermissions, SessionArgument: req.SessionArgument}
	if err := h.store.TrackFunction(r.Context(), fn); err != nil {
		if errors.Is(err, storage.ErrFunctionAlreadyTracked) {
			httpError(w, "function "+req.Function+" is already tracked", http.StatusConflict)
			return
		}
		h.saveFailed(w, projectID, err)
		return
	}
	h.publish(r.Context(), projectID, domain.FunctionChangeKind, fn.Function, "", domain.OpChangeCreate)
	writeJSONStatus(w, http.StatusCreated, trackedFunctionAnswer{TrackedFunction: fn, SecurityDefiner: decision.SecurityDefiner})
}

func decodeTrackRequest(w http.ResponseWriter, r *http.Request) (trackFunctionRequest, bool) {
	var req trackFunctionRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPermissionBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		httpError(w, `body must be {"function": "schema.name", "inferPermissions": bool, "sessionArgument": `+
			`name or null}; exposedAs follows the function's volatility`, http.StatusBadRequest)
		return req, false
	}
	if err := validFunctionKey(req.Function); err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return req, false
	}
	return req, true
}

func validFunctionKey(function string) error {
	if err := permissions.ValidateQualifiedName(function); err != nil {
		return err
	}
	if schemaName, _, _ := strings.Cut(function, "."); !permissions.IsServedSchema(schemaName) {
		return errors.New("schema " + schemaName + " is not served by the API")
	}
	return nil
}

func inspectFailed(w http.ResponseWriter, projectID, function string, err error) {
	switch {
	case errors.Is(err, projectdb.ErrNotServable):
		httpError(w, "project is not running", http.StatusConflict)
	case errors.Is(err, domain.ErrNoDatabase):
		httpError(w, domain.ErrNoDatabase.Error(), http.StatusConflict)
	default:
		log.Printf("permissions: inspect function %s in %s: %v", function, projectID, err)
		databaseReadFailed(w, err, "could not inspect the function in the project database")
	}
}

func (h *PermissionHandler) UntrackFunction(w http.ResponseWriter, r *http.Request) {
	projectID, ok := projectIDFromPath(w, r)
	if !ok {
		return
	}
	function := chi.URLParam(r, "function")
	if err := permissions.ValidateQualifiedName(function); err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	err := h.store.UntrackFunction(r.Context(), projectID, function)
	if errors.Is(err, storage.ErrFunctionNotTracked) {
		httpError(w, errNotFound, http.StatusNotFound)
		return
	}
	if err != nil {
		h.saveFailed(w, projectID, err)
		return
	}
	h.publish(r.Context(), projectID, domain.FunctionChangeKind, function, "", domain.OpChangeDelete)
	w.WriteHeader(http.StatusNoContent)
}

// functionPermissionFromPath validates the function and role segments.
func functionPermissionFromPath(w http.ResponseWriter, r *http.Request) (string, domain.FunctionPermission, bool) {
	projectID, ok := projectIDFromPath(w, r)
	if !ok {
		return "", domain.FunctionPermission{}, false
	}
	fp := domain.FunctionPermission{Function: chi.URLParam(r, "function"), Role: chi.URLParam(r, "role")}
	for _, err := range []error{permissions.ValidateQualifiedName(fp.Function), permissions.ValidateRole(fp.Role)} {
		if err != nil {
			httpError(w, err.Error(), http.StatusBadRequest)
			return "", domain.FunctionPermission{}, false
		}
	}
	return projectID, fp, true
}

func (h *PermissionHandler) PutFunctionPermission(w http.ResponseWriter, r *http.Request) {
	projectID, fp, ok := functionPermissionFromPath(w, r)
	if !ok {
		return
	}
	err := h.store.PutFunctionPermission(r.Context(), projectID, fp.Function, fp.Role)
	if errors.Is(err, storage.ErrFunctionNotTracked) {
		httpError(w, "function "+fp.Function+" is not tracked", http.StatusBadRequest)
		return
	}
	if err != nil {
		h.saveFailed(w, projectID, err)
		return
	}
	h.publish(r.Context(), projectID, domain.FunctionChangeKind, fp.Function, fp.Role, domain.OpChangeUpdate)
	writeJSON(w, fp)
}

func (h *PermissionHandler) DeleteFunctionPermission(w http.ResponseWriter, r *http.Request) {
	projectID, fp, ok := functionPermissionFromPath(w, r)
	if !ok {
		return
	}
	err := h.store.DeleteFunctionPermission(r.Context(), projectID, fp.Function, fp.Role)
	if errors.Is(err, storage.ErrFunctionPermissionNotFound) {
		httpError(w, errNotFound, http.StatusNotFound)
		return
	}
	if err != nil {
		h.saveFailed(w, projectID, err)
		return
	}
	h.publish(r.Context(), projectID, domain.FunctionChangeKind, fp.Function, fp.Role, domain.OpChangeDelete)
	w.WriteHeader(http.StatusNoContent)
}

func (h *PermissionHandler) saveFailed(w http.ResponseWriter, projectID string, err error) {
	log.Printf("permissions: write for %s: %v", projectID, err)
	httpError(w, errPermissionsNotSaved, http.StatusInternalServerError)
}

func (h *PermissionHandler) publish(ctx context.Context, projectID, kind, resource, id, op string) {
	if h.publisher == nil {
		return
	}
	h.publisher.PublishPolicyChange(ctx, domain.PolicyChangeEvent{
		ProjectID: projectID, Kind: kind, Resource: resource, PolicyID: id, Op: op,
	})
}
