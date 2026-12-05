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

// maxCollectionsBody bounds a declaration: 200 collections of a few fields fit well inside it.
const maxCollectionsBody = 256 << 10

// DocumentCollectionRoutes mounts a DocumentDB project's declared collections
// under /documentdb/collections (EXC-930).
func (h *ProvisioningHandler) DocumentCollectionRoutes(r chi.Router) {
	r.Get("/", h.GetDocumentCollections)
	r.Put("/", h.PutDocumentCollections)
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
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCollectionsBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			httpError(w, "the declaration is too large", http.StatusRequestEntityTooLarge)
			return
		}
		httpError(w, errInvalidRequestBody, http.StatusBadRequest)
		return
	}
	if err := h.svc.DeclareDocumentCollections(r.Context(), chi.URLParam(r, snapshotProjectParam), string(body)); err != nil {
		writeCollectionsError(w, err)
		return
	}
	h.GetDocumentCollections(w, r)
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
	case errors.Is(err, service.ErrNotDocumentDBProject):
		httpError(w, err.Error(), http.StatusConflict)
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
