package handler

import (
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/credgen"
)

const msgTokenCreationFailed = "token creation failed"

// writeSignInFailure answers a sign-in that could not be saved. One overtaken by
// a new password is asked to sign in again.
func writeSignInFailure(w http.ResponseWriter, err error, failure string) {
	if errors.Is(err, credgen.ErrStale) {
		httpError(w, staleSignIn, http.StatusUnauthorized)
		return
	}
	httpError(w, failure, http.StatusInternalServerError)
}
