package handler

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1375: a read that failed says nothing about what was asked for. A handler
// whose read stopped a request ends it with writeReadRefusal, which cannot turn a
// failure into 401, 403 or 404. failed_read_check_test.go holds every handler to it.

// goneOrg are the errors with which the stores say an organization is not there.
var goneOrg = []error{sql.ErrNoRows, storage.ErrOrgNotFound}

// writeReadRefusal answers a request a read stopped. status and message are for
// a record that is not there: err is nil (nothing came back, or what came back
// does not allow the request) or one of gone, the errors with which the store
// says so. Any other err is 503 with Retry-After.
func writeReadRefusal(w http.ResponseWriter, err error, status int, message string, gone ...error) {
	if err != nil && !slices.ContainsFunc(gone, func(absent error) bool { return errors.Is(err, absent) }) {
		writeNotJudged(w, err)
		return
	}
	httpError(w, message, status)
}

// writeNotJudged tells the caller to try again; only the log says what failed.
func writeNotJudged(w http.ResponseWriter, err error) {
	log.Printf("ERROR: request not judged: %s", safeLog(err.Error()))
	w.Header().Set(headerRetryAfter, lookupRetryAfter)
	httpError(w, msgNotJudged, http.StatusServiceUnavailable)
}

// awaited is a read a request waits on, given up on after callLookupTimeout: a
// database that stops talking never fails a read by itself.
func awaited[T any](ctx context.Context, read func(context.Context) (T, error)) (T, error) {
	return storage.Within(ctx, callLookupTimeout, read)
}
