package handler

import (
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// writeReservedEnvRefusal answers a variable name the store refused, which says which and why.
func writeReservedEnvRefusal(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, apphost.ErrReservedEnvName) {
		return false
	}
	// Built from the name the caller sent: they need it to know which variable to rename.
	writeCustomerWords(w, err, http.StatusBadRequest)
	return true
}
