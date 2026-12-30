package handler

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
)

// writePasswordBusy answers a password check the gate refused with a fast 503
// and Retry-After; any other error is an internal one.
func writePasswordBusy(w http.ResponseWriter, err error) {
	if errors.Is(err, auth.ErrBusy) {
		overbreak.NothingRan(w)
		w.Header().Set(headerRetryAfter, strconv.Itoa(passwordBusyRetrySeconds))
		httpError(w, "server is busy; try again shortly", http.StatusServiceUnavailable)
		return
	}
	httpError(w, msgInternalError, http.StatusInternalServerError)
}
