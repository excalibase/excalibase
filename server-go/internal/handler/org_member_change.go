package handler

import (
	"errors"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// writeOrgMemberChangeError answers a refused membership change with its
// reason and anything else with a plain failure.
func writeOrgMemberChangeError(w http.ResponseWriter, err error, failure string) {
	switch {
	case errors.Is(err, storage.ErrOrgMemberNotFound):
		httpError(w, storage.ErrOrgMemberNotFound.Error(), http.StatusNotFound)
	case errors.Is(err, storage.ErrLastOwner):
		httpError(w, storage.ErrLastOwner.Error(), http.StatusConflict)
	case errors.Is(err, storage.ErrOwnerOnly):
		httpError(w, storage.ErrOwnerOnly.Error(), http.StatusForbidden)
	default:
		log.Printf("org member change: %v", err)
		httpError(w, failure, http.StatusInternalServerError)
	}
}
