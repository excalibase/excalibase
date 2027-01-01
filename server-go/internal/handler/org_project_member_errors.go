package handler

import (
	"errors"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// writeProjectMemberAddError answers a refused project member add with its reason.
func writeProjectMemberAddError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, credgen.ErrStale):
		httpError(w, staleSignIn, http.StatusUnauthorized)
	case errors.Is(err, storage.ErrActorNotAllowed):
		httpError(w, errRoleChangeNotAllowed, http.StatusForbidden)
	case errors.Is(err, storage.ErrProjectMemberExists):
		httpError(w, "that person is already a member of this project; change their role in the list instead", http.StatusConflict)
	case errors.Is(err, storage.ErrUserNotFound):
		httpError(w, errNotOrgMember, http.StatusNotFound)
	case errors.Is(err, storage.ErrProjectNotFound), errors.Is(err, storage.ErrOrgNotFound):
		httpError(w, errMemberProjectGone, http.StatusNotFound)
	default:
		log.Printf("add project member: %v", err)
		httpError(w, errAddMemberFailed, http.StatusInternalServerError)
	}
}

// writeProjectRoleError answers a project role change that failed.
func writeProjectRoleError(w http.ResponseWriter, err error) {
	if errors.Is(err, credgen.ErrStale) {
		httpError(w, staleSignIn, http.StatusUnauthorized)
		return
	}
	log.Printf("update project member role: %v", err)
	httpError(w, "failed to update role", http.StatusInternalServerError)
}
