package handler

import (
	"errors"
	"io"
	"net/http"
	"os"
)

// readCallBody reads a function call's body, and answers the caller itself when
// it cannot be had.
func readCallBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	// Defense-in-depth: MaxBytesReader enforces the cap for chunked
	// transfer-encoded requests that lack Content-Length.
	r.Body = http.MaxBytesReader(w, r.Body, maxInvokeBodyBytes)
	body, err := io.ReadAll(r.Body)
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		w.Header().Set(headerRetryAfter, lookupRetryAfter)
		httpError(w, "the request body took too long to arrive", http.StatusServiceUnavailable)
	case err != nil:
		httpError(w, "failed to read body", http.StatusBadRequest)
	default:
		return body, true
	}
	return nil, false
}
