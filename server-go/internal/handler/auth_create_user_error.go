package handler

import (
	"errors"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// writeCreateUserError answers a refused account in words: a name or address in use is the caller's to
// fix; anything else is ours, answered plainly and kept in the log, never a constraint or a table (EXC-1069, EXC-1070).
func writeCreateUserError(w http.ResponseWriter, err error) {
	if errors.Is(err, storage.ErrUserExists) {
		httpError(w, storage.ErrUserExists.Error(), http.StatusConflict)
		return
	}
	log.Printf("ERROR: create user: %v", err)
	httpError(w, "the account could not be created", http.StatusInternalServerError)
}
