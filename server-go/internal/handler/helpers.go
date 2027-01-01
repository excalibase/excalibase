package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"github.com/excalibase/provisioning-poc/internal/trust"
	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

// validPathID allows only alphanumeric, hyphens, underscores, max 64 chars.
// Used to validate orgId and projectId path parameters to prevent path traversal.
var validPathID = regexp.MustCompile(`^[a-zA-Z0-9_\-]{1,64}$`)

// validSlug allows lowercase alphanumeric and hyphens, 2-50 chars.
var validSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9\-]{1,49}$`)

func isValidID(id string) bool {
	return validPathID.MatchString(id)
}

// validEmail basic email format check
var validEmail = regexp.MustCompile(`^[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}$`)

// maxEmailBytes is the longest address there is (RFC 5321); a sign-in by address caps names above it.
const maxEmailBytes = 254

func isValidEmail(email string) bool {
	return len(email) <= maxEmailBytes && validEmail.MatchString(email)
}

// validUsername is the rule for a new account's name; Studio's sign-up form
// uses the same pattern. Accounts named before the rule keep signing in.
var validUsername = regexp.MustCompile(`^[A-Za-z0-9_]{3,32}$`)

const usernameRule = "Use 3–32 letters, numbers or underscores"

func isValidUsername(username string) bool {
	return validUsername.MatchString(username)
}

func isValidPassword(password string) string {
	if len(password) < 8 {
		return "password must be at least 8 characters"
	}
	hasUpper := false
	hasLower := false
	hasDigit := false
	for _, c := range password {
		switch {
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= 'a' && c <= 'z':
			hasLower = true
		case c >= '0' && c <= '9':
			hasDigit = true
		}
	}
	if !hasUpper || !hasLower || !hasDigit {
		return "password must contain uppercase, lowercase, and a digit"
	}
	return ""
}

func isValidSlug(slug string) bool {
	return validSlug.MatchString(slug)
}

// safeLog makes a request-derived value safe to write to the log.
func safeLog(s string) string {
	return logsafe.Value(s)
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set(hdrContentType, mimeJSON)
	json.NewEncoder(w).Encode(v)
}

func writeJSONStatus(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set(hdrContentType, mimeJSON)
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// errNotPossibleNow is what a delete, a restore or a delete taken back is answered while our own database may be older than
// the work done outside it (EXC-1479). Nothing is deleted meanwhile, and staff have been told.
const errNotPossibleNow = "this is not possible right now; nothing was changed and nothing is deleted meanwhile, try again later"

// writeIfPoolBusy answers 503 with Retry-After when err says the platform
// database could not give the operation a connection in time; the request was
// not judged, so it is neither a conflict nor a server fault.
//
// It also answers a step the org's plan budget has no room for (EXC-901): every
// handler that grows a service checks this first, so the 409 that names what
// is left is one answer in one place.
func writeIfPoolBusy(w http.ResponseWriter, err error) bool {
	if writePlanBudgetRefusal(w, err) {
		return true
	}
	if writeIfCountFailed(w, err) {
		return true
	}
	if errors.Is(err, service.ErrPlatformDatabaseOlder) || errors.Is(err, service.ErrOlderNotKnown) {
		httpError(w, errNotPossibleNow, http.StatusServiceUnavailable)
		return true
	}
	if !errors.Is(err, storage.ErrPoolBusy) {
		return false
	}
	w.Header().Set("Retry-After", "5")
	httpError(w, domain.MsgPlatformBusy, http.StatusServiceUnavailable)
	return true
}

// writeStoreOutage answers 503 with Retry-After when err says the platform database could not answer, which
// no caller may read as a verdict; it reports whether it wrote.
func writeStoreOutage(w http.ResponseWriter, err error) bool {
	if !storage.IsUnavailable(err) {
		return false
	}
	w.Header().Set("Retry-After", "5")
	httpError(w, "the platform could not check access right now; retry shortly", http.StatusServiceUnavailable)
	return true
}

// writeOrgGuardError answers a refusal from the suspended-owner check: 403 and
// the plain message for a suspension, 503 when it could not be read.
func writeOrgGuardError(w http.ResponseWriter, err error) {
	if errors.Is(err, orgguard.ErrOrgSuspended) {
		httpError(w, orgguard.Message, http.StatusForbidden)
		return
	}
	log.Printf("ERROR: suspended-owner check: %v", err)
	w.Header().Set(headerRetryAfter, lookupRetryAfter)
	httpError(w, orgguard.ErrCheckUnavailable.Error(), http.StatusServiceUnavailable)
}

// writeIfPortRefusal answers the service's own refusals of a database port change: the suspended-owner check
// (403, or 503 when it could not be read) and a restore that is still running (503). It reports whether it wrote.
func writeIfPortRefusal(w http.ResponseWriter, err error) bool {
	switch {
	case orgguard.IsRefusal(err):
		writeOrgGuardError(w, err)
	case errors.Is(err, service.ErrPortWaitsForRestore):
		w.Header().Set(headerRetryAfter, lookupRetryAfter)
		httpError(w, service.ErrPortWaitsForRestore.Error(), http.StatusServiceUnavailable)
	default:
		return false
	}
	return true
}

// isStartRefusal is a refusal of the checks that run before compute starts:
// a suspended owner, or an owner who is not verified (EXC-899).
func isStartRefusal(err error) bool {
	return orgguard.IsRefusal(err) || trust.IsRefusal(err)
}

// writeStartRefusal answers a refusal isStartRefusal named.
func writeStartRefusal(w http.ResponseWriter, err error) {
	if trust.IsRefusal(err) {
		if !errors.Is(err, trust.ErrVerificationRequired) {
			log.Printf("ERROR: verification check: %v", err)
		}
		trust.WriteRefusal(w, err)
		return
	}
	writeOrgGuardError(w, err)
}

func httpError(w http.ResponseWriter, msg string, code int) {
	// A failed storage count is ours and passes: 503 and our sentence, whichever writer carries it (EXC-1198).
	for _, passing := range []error{storagebudget.ErrCountFailed, storagebudget.ErrBudgetBusy} {
		if strings.Contains(msg, passing.Error()) {
			msg, code = passing.Error(), http.StatusServiceUnavailable
			w.Header().Set("Retry-After", "60")
		}
	}
	msg = domain.ShownBackupID(msg)
	w.Header().Set(hdrContentType, mimeJSON)
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"error":  msg,
		"status": code,
	})
}

// safeError returns a sanitized error message safe for client responses.
// It strips PG internals and truncates to 200 chars.
func safeError(err error) string { return safeErrorIn(err) }

// safeErrorIn is safeError that also scrubs the namespaces the caller knows.
func safeErrorIn(err error, namespaces ...string) string {
	msg := err.Error()
	// Strip common PG detail prefixes that leak schema info
	// The driver prefix also appears after our own wrapping ("create table: pq: ...").
	msg = strings.ReplaceAll(msg, "pq: ", "")
	msg = strings.TrimPrefix(msg, "ERROR: ")
	// Remove DETAIL/HINT lines
	if idx := strings.Index(msg, "\nDETAIL:"); idx >= 0 {
		msg = msg[:idx]
	}
	if idx := strings.Index(msg, "\nHINT:"); idx >= 0 {
		msg = msg[:idx]
	}
	// Scrub before truncating so a half-cut host cannot slip through; the raw error is in the log.
	msg = domain.ShownBackupID(domain.ScrubClusterText(msg, namespaces...))
	if len(msg) > 200 {
		msg = msg[:200]
	}
	return msg
}

// roomText is what a refusal for lack of room reads as: the one that names what was asked for, the
// restore's sentence for a restore, else the refusal's own.
func roomText(err, refusal error) string {
	var asked *service.RoomRefusal
	if errors.As(err, &asked) {
		return asked.Error()
	}
	if errors.Is(err, service.ErrNoRoomToRestore) {
		return service.ErrNoRoomToRestore.Error()
	}
	return refusal.Error()
}

// writeProjectCreationError answers the refusals every path that creates a
// project shares, and reports whether it wrote the response. A full
// organisation conflicts with the caller's current state (409) and is told the
// fixed refusal; a platform database that could not answer is ours to own
// (500) and the caller learns nothing more than that. Anything else is left to
// the caller's own mapping.
// errBackupsUnavailable is all a caller learns when its project's backup
// credentials could not be issued; the cause is in the log.
const errBackupsUnavailable = "backups cannot be set up right now; try again later"

// capacityRefusalStatus is the status of a full cluster. Creating a project
// has always answered it so, and every path that needs room answers the same.
const capacityRefusalStatus = http.StatusBadRequest

// writeNotEnoughCapacity answers a full cluster with the short public reason
// alone: the numbers and the nodes are in the server log only.
func writeNotEnoughCapacity(w http.ResponseWriter) {
	httpError(w, service.ErrNotEnoughCapacity.Error(), capacityRefusalStatus)
}

func writeProjectCreationError(w http.ResponseWriter, err error) bool {
	if writeIfCountFailed(w, err) {
		return true
	}
	var limitErr *service.OrgProjectLimitError
	switch {
	case writePlanBudgetRefusal(w, err):
	case orgguard.IsRefusal(err):
		writeOrgGuardError(w, err)
	case errors.As(err, &limitErr):
		httpError(w, limitErr.Error(), http.StatusConflict)
	case errors.Is(err, storagebudget.ErrExceeded):
		httpError(w, roomText(err, storagebudget.ErrExceeded), http.StatusConflict)
	case errors.Is(err, service.ErrNoPodSlots):
		httpError(w, roomText(err, service.ErrNoPodSlots), http.StatusServiceUnavailable)
	case errors.Is(err, service.ErrNotEnoughCapacity):
		httpError(w, roomText(err, service.ErrNotEnoughCapacity), capacityRefusalStatus)
	case isCopiesConflict(err):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrInvalidCopies), errors.Is(err, service.ErrCopiesNotEnabled):
		httpError(w, safeError(err), http.StatusBadRequest)
	case isReplicaRefusal(err):
		httpError(w, safeError(err), http.StatusConflict)
	case errors.Is(err, service.ErrDocumentDBNotInstalled):
		httpError(w, service.ErrDocumentDBNotInstalled.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrProjectStoreUnavailable):
		log.Printf("project creation refused: %v", err)
		httpError(w, service.ErrProjectStoreUnavailable.Error(), http.StatusInternalServerError)
	case errors.Is(err, service.ErrOrgTierUnresolved):
		log.Printf("project creation refused: %v", err)
		httpError(w, service.ErrOrgTierUnresolved.Error(), http.StatusInternalServerError)
	case errors.Is(err, service.ErrBackupTargetNotConfigured):
		log.Printf("project creation refused: %v", err)
		httpError(w, service.ErrBackupTargetNotConfigured.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, service.ErrBackupCredentialsNotConfigured),
		errors.Is(err, service.ErrBackupCredentialsUnavailable),
		errors.Is(err, service.ErrBackupPrefixInUse):
		log.Printf("project creation refused: %v", err)
		httpError(w, errBackupsUnavailable, http.StatusServiceUnavailable)
	default:
		return writeNodePlacementError(w, err)
	}
	return true
}

// schemaError logs the full error server-side and returns a sanitized message.
// A Postgres refusal is answered with Postgres's own message (no DETAIL/HINT)
// and, when the caller passed the 500 default, a status saying whose mistake
// it was: a duplicate is 409, a bad statement or value 400, a missing grant 403.
func schemaError(w http.ResponseWriter, err error, code int) {
	log.Printf("schema error: %v", err)
	var busy *schema.LockBusyError
	if errors.As(err, &busy) {
		writeLockBusy(w, busy)
		return
	}
	var nameErr *schema.InvalidNameError
	if errors.As(err, &nameErr) {
		httpError(w, nameErr.Error(), http.StatusBadRequest)
		return
	}
	var inputErr *schema.InputError
	if errors.As(err, &inputErr) {
		httpError(w, truncate(err.Error(), 200), http.StatusBadRequest)
		return
	}
	if writeIfDatabaseUnable(w, err, code) {
		return
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Message != "" {
		if code == http.StatusInternalServerError {
			code = postgresRefusalStatus(pqErr.Code)
		}
		httpError(w, schema.ExplainNotOwner(truncate(pqErr.Message, 200)), code)
		return
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Message != "" {
		if code == http.StatusInternalServerError {
			code = mysqlRefusalStatus(mysqlErr.Number)
		}
		httpError(w, truncate(schema.ScrubMySQLClientHost(mysqlErr.Number, mysqlErr.Message), 200), code)
		return
	}
	if code >= http.StatusInternalServerError {
		writePublicError(w, err, code)
		return
	}
	httpError(w, safeError(err), code)
}

// writeLockBusy answers a schema change a lock stopped: 409, as the table's
// current state refuses it, with the guide in the text and as its own field.
func writeLockBusy(w http.ResponseWriter, busy *schema.LockBusyError) {
	w.Header().Set(hdrContentType, mimeJSON)
	w.WriteHeader(http.StatusConflict)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"error":  busy.Error(),
		"guide":  busy.Guide,
		"status": http.StatusConflict,
	})
}

// mysqlRefusalStatus sorts MySQL's server errors as postgresRefusalStatus
// sorts SQLSTATEs (EXC-619).
func mysqlRefusalStatus(number uint16) int {
	switch number {
	case 1050, 1060, 1061, 1062, 1586, 1826:
		return http.StatusConflict
	case 1044, 1142, 1143, 1227:
		return http.StatusForbidden
	case 1205, 1213, 2013, 3024:
		return http.StatusInternalServerError
	}
	if number >= 1000 && number < 2000 || number >= 3000 && number < 5000 {
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

func postgresRefusalStatus(code pq.ErrorCode) int {
	switch code {
	case "42P07", "42701", "42710", "42P06", "42723", "42P04", "23505":
		return http.StatusConflict
	case "42501":
		return http.StatusForbidden
	}
	switch code.Class() {
	case "22", "23", "42", "2B", "0A":
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// refuseWhileNotServable writes 409 and reports true when the project must
// not be served — under teardown, or restored but not yet confirmed. Routes
// that carry a project id but sit outside RequireProjectAccess call it
// themselves: the gate cannot see them.
func refuseWhileNotServable(w http.ResponseWriter, instances storage.InstanceStore, projectID string) bool {
	if instances == nil {
		return false
	}
	inst, err := instances.FindByProjectID(projectID)
	if err != nil || inst == nil || !domain.IsNotServable(inst.Status) {
		return false
	}
	httpError(w, domain.NotServableReason(inst.Status), http.StatusConflict)
	return true
}

// isReplicaRefusal is a request a read replica, or the database it would stream from, cannot take as asked
// (EXC-956): the caller changes what it asks, so it is a conflict and never a server fault.
func isReplicaRefusal(err error) bool {
	return errors.Is(err, service.ErrReplicaReadOnly) || errors.Is(err, service.ErrReplicaNeedsReaderLogin) ||
		errors.Is(err, service.ErrReplicaNotPublic) || errors.Is(err, service.ErrSourceStreams)
}
