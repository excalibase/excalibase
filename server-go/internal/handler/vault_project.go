package handler

import (
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	"github.com/go-chi/chi/v5"
)

// ListProjectSecretNames answers which secrets are stored for one project. Names only: the values
// hold database passwords, which are shown once (EXC-759), so reading them stays on the vault routes.
// The project gate above binds the caller to the project in the path.
func (h *VaultHandler) ListProjectSecretNames(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, projectParam)
	// The trailing slash keeps a project whose id starts with this one out.
	prefix := vaultProjectPrefix + projectID + "/"
	paths, err := h.v.List(prefix)
	if errors.Is(err, vault.ErrSealed) {
		httpError(w, errVaultSealed, http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		httpError(w, safeError(err), http.StatusInternalServerError)
		return
	}
	if paths == nil {
		paths = []string{}
	}
	user := auth.GetUser(r.Context())
	// Platform staff see every path; a customer sees only what the project's own users stored.
	if user == nil || !auth.IsPlatformStaff(user.Role) {
		paths = customerSecretPaths(projectID, paths)
	}
	if user != nil {
		logVaultAccess("vault.secret.list", user.ID, projectID, prefix)
	}
	writeJSON(w, map[string]interface{}{"paths": paths})
}

// customerSecretPaths keeps the paths a project's own users stored (default deny).
func customerSecretPaths(projectID string, paths []string) []string {
	kept := make([]string, 0, len(paths))
	for _, p := range paths {
		if domain.CustomerSecretPath(projectID, p) {
			kept = append(kept, p)
		}
	}
	return kept
}
