package handler

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/dbconn"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagedigest"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The error boundary (EXC-1070 slice B). A customer reads what this file lets through: the sentence of
// a sentinel on the table below, or one generic sentence. The cause is in the server log under the
// reference the customer is given in the X-Error-Ref header. A handler never writes a local error's
// text to a 500 or 502; TestNoServerFailureIsAnsweredWithAnErrorsOwnText fails when one does.

// publicSentinels are the errors a customer may read. Their own sentence, and only that, is answered,
// however much an error wrapping them carries (a node, a store's error, a figure). An entry is added
// only when its sentence names nothing of the platform; TestEveryTableEntryReadsAsCustomerText screens
// each one, and the 521 sentinels counted for this slice are in the PR description.
var publicSentinels = []error{
	// The state of the customer's own project: what lifecycle_status.go answers 409 or 503.
	storage.ErrProjectBusy,
	storage.ErrProjectStatusChanged,
	service.ErrProjectNotActive,
	service.ErrCopiesNotReady,
	service.ErrCopiesNotPrepared,
	service.ErrReplicaReadOnly,
	service.ErrReplicaNeedsReaderLogin,
	service.ErrSourceStreams,
	service.ErrDatabaseUnavailable,
	provisioner.ErrStatementUnconfirmed,
	provisioner.ErrPrimaryNotAnswering,
	// A refusal the customer can act on at a status that used to carry the error's own text.
	errRotationIncomplete,
	errMFAKeyWrite,
	imagedigest.ErrUnavailable,
	// A backup, restore or copy refused for want of disk room (EXC-1108): the sentences are written for customers.
	service.ErrNoRoomForBackup,
	service.ErrNoRoomForRestoreBackup,
	service.ErrBackupRoomUnknown,
}

// publicText is the sentence an error may be answered with, and whether it has one.
func publicText(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	// A refusal that names what was asked for is written for the customer.
	var noRoom *service.RoomRefusal
	if errors.As(err, &noRoom) {
		return noRoom.Error(), true
	}
	var event *service.MySQLEventRefusal
	if errors.As(err, &event) {
		return event.Error(), true
	}
	for _, sentinel := range publicSentinels {
		if errors.Is(err, sentinel) {
			return sentinel.Error(), true
		}
	}
	return "", false
}

// genericText is the answer to an error the customer cannot act on.
func genericText(status int) string {
	switch status {
	case http.StatusNotFound:
		return "Not found."
	case http.StatusForbidden:
		return "You do not have access to this."
	case http.StatusUnauthorized:
		return "Sign in again to continue."
	case http.StatusTooManyRequests:
		return "Too many requests. Try again in a little while."
	}
	return domain.MsgTryAgain
}

// logDetail is what the log keeps of an error: its text, and the detail an error holds back from customers.
func logDetail(err error) string {
	var detailed interface{ Detail() string }
	if errors.As(err, &detailed) {
		return err.Error() + " | " + detailed.Detail()
	}
	return err.Error()
}

// errorRefHeader carries the reference of a failure the customer was not told the cause of.
const errorRefHeader = "X-Error-Ref"

// randRead fills the reference's bytes; a test replaces it to reach the case where the system has no randomness.
var randRead = rand.Read

// errorRef is the reference a customer quotes to support and the log carries.
func errorRef() string {
	raw := make([]byte, 4)
	if _, err := randRead(raw); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(raw)
}

// writePublicError answers err at status with what a customer may read. An error that is not
// written for customers is answered with one generic sentence, and its cause is logged under a reference.
func writePublicError(w http.ResponseWriter, err error, status int) {
	if writeIfCountFailed(w, err) {
		return
	}
	if text, ok := publicText(err); ok {
		httpError(w, text, status)
		return
	}
	ref := errorRef()
	log.Printf("ERROR: ref %s: answered %d with a generic sentence: %s", ref, status, safeLog(logDetail(err)))
	// The reference is a header, not a field: the same refusal reads the same body however often it is asked.
	w.Header().Set(errorRefHeader, ref)
	httpError(w, genericText(status), status)
}

// outsideRetryAfter is when a caller may ask again after something outside of this server failed.
const outsideRetryAfter = "10"

// outsideFailed is the status of an answer about something outside of this server that failed and may pass, and
// sets when to ask again. Never 502 or 504: the proxy in front of us replaces the body of those with a page of its
// own, so the caller would not read why (EXC-1553). What the caller can correct is a 422.
func outsideFailed(w http.ResponseWriter) int {
	w.Header().Set(headerRetryAfter, outsideRetryAfter)
	return http.StatusServiceUnavailable
}

// statusMayBeDone answers for work that may have been done. It names no time to ask again: a request
// that is simply sent again would do the work twice.
const statusMayBeDone = http.StatusServiceUnavailable

// writeIfDatabaseUnable answers for a project's database when the trouble is not the caller's
// statement (EXC-1070); code is the status the caller would answer with. The caller logs the error.
func writeIfDatabaseUnable(w http.ResponseWriter, err error, code int) bool {
	text, status, ok := dbconn.Unable(err, code)
	if ok {
		httpError(w, text, status)
	}
	return ok
}

// writeCustomerWords answers an error our own code built from the caller's own input (a migration's
// version and checksum), where the caller needs those words to act. Scrubbed; nothing else may use it.
func writeCustomerWords(w http.ResponseWriter, err error, status int) {
	httpError(w, safeError(err), status)
}

// httpSQLFailure answers a failure of the customer's own SQL (a function's schema migration):
// the database's words about their statement are the answer, scrubbed.
func httpSQLFailure(w http.ResponseWriter, what string, err error, status int) {
	if writeIfDatabaseUnable(w, err, status) {
		log.Printf("%s: %s", safeLog(what), safeLog(err.Error()))
		return
	}
	httpError(w, what+": "+safeError(err), status)
}
