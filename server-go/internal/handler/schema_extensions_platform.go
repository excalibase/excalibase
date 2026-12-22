package handler

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

// platformExtensions installs and removes, as the superuser, the extensions a
// customer's login cannot (EXC-1083).
type platformExtensions interface {
	InstallPlatformExtension(ctx context.Context, projectID, database, name string) error
	RemovePlatformExtension(ctx context.Context, projectID, database, name string, cascade bool) error
}

// SetPlatformExtensions wires the superuser path; without it those extensions
// are not offered.
func (h *SchemaHandler) SetPlatformExtensions(p platformExtensions) {
	h.extensions = p
	h.introspector.OfferPlatformExtensions()
}

func (h *SchemaHandler) installPlatformExtension(w http.ResponseWriter, r *http.Request, db *sql.DB, name, extSchema string) bool {
	if extSchema != "" && extSchema != schema.PlatformExtensionSchema {
		httpError(w, "this extension is installed in the extensions schema only", http.StatusBadRequest)
		return false
	}
	database, err := databaseName(r.Context(), db)
	if err == nil {
		err = h.extensions.InstallPlatformExtension(r.Context(), chi.URLParam(r, projectParam), database, name)
	}
	if err != nil {
		platformExtensionError(w, err)
		return false
	}
	// The database's search_path reaches new sessions only.
	h.pools.Evict(chi.URLParam(r, projectParam))
	return true
}

func (h *SchemaHandler) removePlatformExtension(w http.ResponseWriter, r *http.Request, db *sql.DB, name string, cascade bool) {
	database, err := databaseName(r.Context(), db)
	if err == nil {
		err = h.extensions.RemovePlatformExtension(r.Context(), chi.URLParam(r, projectParam), database, name, cascade)
	}
	if err != nil {
		platformExtensionError(w, err)
		return
	}
	writeJSON(w, map[string]string{statusKey: keyDropped})
}

// databaseName asks the customer's own connection which database it is in, so
// the superuser works in the same one.
func databaseName(ctx context.Context, db *sql.DB) (string, error) {
	var name string
	err := db.QueryRowContext(ctx, "SELECT current_database()").Scan(&name)
	return name, err
}

func platformExtensionError(w http.ResponseWriter, err error) {
	if errors.Is(err, service.ErrExtensionInUse) {
		httpError(w, "other objects depend on this extension: disable it with cascade", http.StatusConflict)
		return
	}
	if errors.Is(err, service.ErrExtensionSchemaTaken) {
		httpError(w, "a schema named extensions is already in use in this database: rename or drop it, then enable again", http.StatusConflict)
		return
	}
	if errors.Is(err, service.ErrExtensionBusy) {
		httpError(w, "the database is busy: try again in a moment", http.StatusConflict)
		return
	}
	schemaError(w, err, http.StatusInternalServerError)
}
