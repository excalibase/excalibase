package handler

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

// collectionParam is the route's {collection} segment.
const collectionParam = "collection"

// maxCollectionsBody bounds a declaration: 200 collections of a few fields fit well inside it.
const maxCollectionsBody = 256 << 10

// DocumentCollectionRoutes mounts a DocumentDB project's declared collections
// under /documentdb/collections (EXC-930).
func (h *ProvisioningHandler) DocumentCollectionRoutes(r chi.Router) {
	h.SplitDocumentCollectionRoutes(r, r)
}

// SplitDocumentCollectionRoutes mounts reading and changing apart: any member
// reads which collections are live, so SQL switches that do nothing are not
// shown to them (EXC-1372, EXC-1399).
func (h *ProvisioningHandler) SplitDocumentCollectionRoutes(read, change chi.Router) {
	read.Get("/", h.GetDocumentCollections)
	change.Put("/", h.PutDocumentCollections)
	change.Put("/{collection}", h.PutDocumentCollection)
	change.Patch("/{collection}", h.PatchDocumentCollection)
	change.Delete("/{collection}", h.DeleteDocumentCollection)
}

// DocumentReaderRoutes mounts who reads one collection. It is a rule change, so
// it takes the role the rule routes take, not the switch's.
func (h *ProvisioningHandler) DocumentReaderRoutes(r chi.Router) {
	r.Put("/", h.PutDocumentReaders)
}

// PutDocumentReaders sets who reads one live collection (EXC-1372).
func (h *ProvisioningHandler) PutDocumentReaders(w http.ResponseWriter, r *http.Request) {
	body, ok := readCollectionsBody(w, r)
	if !ok {
		return
	}
	var choice struct {
		Readers string `json:"readers"`
	}
	if json.Unmarshal(body, &choice) != nil {
		httpError(w, errInvalidRequestBody, http.StatusBadRequest)
		return
	}
	err := h.svc.SetDocumentReaders(r.Context(), chi.URLParam(r, snapshotProjectParam), chi.URLParam(r, collectionParam), choice.Readers)
	if err != nil {
		writeCollectionsError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// PutDocumentCollection switches one collection on (EXC-1372).
func (h *ProvisioningHandler) PutDocumentCollection(w http.ResponseWriter, r *http.Request) {
	body, ok := readCollectionsBody(w, r)
	if !ok {
		return
	}
	err := h.svc.SetDocumentCollection(r.Context(), chi.URLParam(r, snapshotProjectParam), chi.URLParam(r, collectionParam), body)
	if err != nil {
		writeCollectionsError(w, err)
		return
	}
	h.GetDocumentCollections(w, r)
}

// PatchDocumentCollection changes the fields of a live collection (EXC-1399).
func (h *ProvisioningHandler) PatchDocumentCollection(w http.ResponseWriter, r *http.Request) {
	body, ok := readCollectionsBody(w, r)
	if !ok {
		return
	}
	err := h.svc.ChangeDocumentFields(r.Context(), chi.URLParam(r, snapshotProjectParam), chi.URLParam(r, collectionParam), body)
	if err != nil {
		writeCollectionsError(w, err)
		return
	}
	h.GetDocumentCollections(w, r)
}

// DeleteDocumentCollection switches one collection off and removes its rules.
func (h *ProvisioningHandler) DeleteDocumentCollection(w http.ResponseWriter, r *http.Request) {
	err := h.svc.RemoveDocumentCollection(r.Context(), chi.URLParam(r, snapshotProjectParam), chi.URLParam(r, collectionParam))
	if err != nil {
		writeCollectionsError(w, err)
		return
	}
	h.GetDocumentCollections(w, r)
}

// GetDocumentLiveCheck says what stands in the way of live collections.
func (h *ProvisioningHandler) GetDocumentLiveCheck(w http.ResponseWriter, r *http.Request) {
	check, err := h.svc.DocumentLiveCheck(r.Context(), chi.URLParam(r, snapshotProjectParam))
	if err != nil {
		writeCollectionsError(w, err)
		return
	}
	writeJSON(w, check)
}

func (h *ProvisioningHandler) GetDocumentCollections(w http.ResponseWriter, r *http.Request) {
	collections, err := h.svc.DeclaredDocumentCollections(chi.URLParam(r, snapshotProjectParam))
	if err != nil {
		writeCollectionsError(w, err)
		return
	}
	if collections == "" {
		collections = "[]"
	}
	writeJSON(w, map[string]json.RawMessage{"collections": json.RawMessage(collections)})
}

func (h *ProvisioningHandler) PutDocumentCollections(w http.ResponseWriter, r *http.Request) {
	body, ok := readCollectionsBody(w, r)
	if !ok {
		return
	}
	if err := h.svc.DeclareDocumentCollections(r.Context(), chi.URLParam(r, snapshotProjectParam), string(body)); err != nil {
		writeCollectionsError(w, err)
		return
	}
	h.GetDocumentCollections(w, r)
}

func readCollectionsBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCollectionsBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			httpError(w, "the declaration is too large", http.StatusRequestEntityTooLarge)
			return nil, false
		}
		httpError(w, errInvalidRequestBody, http.StatusBadRequest)
		return nil, false
	}
	return body, true
}

func writeCollectionsError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrDocumentCollectionsInvalid):
		httpError(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, service.ErrOrphanedPermissions):
		httpError(w, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, service.ErrDocumentPermissionsUnavailable):
		log.Printf("DocumentDB collections: %s", safeLog(err.Error()))
		httpError(w, service.ErrDocumentPermissionsUnavailable.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, service.ErrNotDocumentDBProject), errors.Is(err, service.ErrSQLStillServed),
		errors.Is(err, service.ErrCollectionAlreadyLive), errors.Is(err, service.ErrFieldDeclaredOtherwise):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrCollectionNotLive):
		httpError(w, service.ErrCollectionNotLive.Error(), http.StatusNotFound)
	case errors.Is(err, service.ErrMongoUsersUnavailable):
		httpError(w, err.Error(), http.StatusServiceUnavailable)
	default:
		if status := unsettledOr(err, 0); status != 0 {
			httpError(w, safeError(err), status)
			return
		}
		log.Printf("DocumentDB collections: %s", safeLog(err.Error()))
		httpError(w, "the collections could not be saved; try again", http.StatusInternalServerError)
	}
}
