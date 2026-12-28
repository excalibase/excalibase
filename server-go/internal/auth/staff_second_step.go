package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Platform staff must have two-step sign-in on before they act (EXC-990). On cloud it is always
// required; a self-hosted install opts in. A staff account without it is held at the enrolment step:
// only the calls that set the second step up, read who is signed in, sign out, or open the vault are
// served, and public routes, which take no credential, answer as they would anyone.

// ErrCodeSecondStepEnrolmentRequired is the refusal Studio turns into the enrolment page.
const ErrCodeSecondStepEnrolmentRequired = "mfa_enrollment_required"

const secondStepPendingKey contextKey = "second_step_enrolment_pending"

var errNoEnrolmentReader = errors.New("no enrolment reader is wired")

// SecondStepEnrolment answers whether an account has the second sign-in step on.
type SecondStepEnrolment interface {
	SecondStepEnrolled(ctx context.Context, userID string) (bool, error)
}

// enrolmentPath is one call a held account may still make: exact method and path.
type enrolmentPath struct{ method, path string }

var enrolmentPaths = map[enrolmentPath]bool{
	{http.MethodGet, "/api/config"}:                   true,
	{http.MethodGet, "/api/auth/me"}:                  true,
	{http.MethodPost, "/api/auth/logout"}:             true,
	{http.MethodGet, "/api/auth/mfa"}:                 true,
	{http.MethodGet, "/api/auth/mfa/"}:                true,
	{http.MethodPost, "/api/auth/mfa/enroll"}:         true,
	{http.MethodPost, "/api/auth/mfa/enroll/confirm"}: true,
	// Signing in again with a stale cookie still present acts with no one's authority.
	{http.MethodPost, "/api/auth/login"}:     true,
	{http.MethodPost, "/api/auth/login/mfa"}: true,
	// Enrolment writes its secret to the vault, so a vault that starts sealed must stay openable or no
	// staff account could ever enrol. Both are no-ops on an open vault; seal, rekey and secrets stay held.
	{http.MethodPost, "/api/vault/init"}:   true,
	{http.MethodPost, "/api/vault/unseal"}: true,
}

// signInPrefix is the provider sign-in, which likewise acts with no signed-in authority.
const signInPrefix = "/api/auth/oauth/"

// IsPlatformStaff reports whether a role holds any platform-wide permission.
func IsPlatformStaff(role string) bool {
	return len(rolePermissions[role]) > 0
}

// SecondStepEnrolmentPending reports whether the caller is platform staff held at the enrolment step.
func SecondStepEnrolmentPending(ctx context.Context) bool {
	pending, _ := ctx.Value(secondStepPendingKey).(bool)
	return pending
}

// RequireStaffSecondStep holds platform staff without the second step at enrolment, whatever credential
// they call with. Off, it changes nothing. A lookup that fails, or no reader, refuses: the rule never fails open.
// isPublic names the routes that take no credential; nil treats none as public.
func RequireStaffSecondStep(required bool, enrolment SecondStepEnrolment, isPublic func(*http.Request) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if !required {
			return next
		}
		gate := staffGate{enrolment: enrolment, isPublic: isPublic, next: next}
		return http.HandlerFunc(gate.serve)
	}
}

type staffGate struct {
	enrolment SecondStepEnrolment
	isPublic  func(*http.Request) bool
	next      http.Handler
}

func (g staffGate) serve(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r.Context())
	if user == nil || user.IsService() || !IsPlatformStaff(user.Role) || g.public(r) {
		g.next.ServeHTTP(w, r)
		return
	}
	enrolled, err := g.enrolled(r.Context(), user.ID)
	if err != nil {
		log.Printf("ERROR: staff second step for %s: %v", user.ID, err)
		writeUnavailable(w)
		return
	}
	switch {
	case enrolled:
		g.next.ServeHTTP(w, r)
	case isEnrolmentCall(r):
		g.next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), secondStepPendingKey, true)))
	default:
		writeEnrolmentRequired(w)
	}
}

func (g staffGate) public(r *http.Request) bool {
	return g.isPublic != nil && g.isPublic(r)
}

func (g staffGate) enrolled(ctx context.Context, userID string) (bool, error) {
	if g.enrolment == nil {
		return false, errNoEnrolmentReader
	}
	return storage.Within(ctx, lookupTimeout, func(ctx context.Context) (bool, error) {
		return g.enrolment.SecondStepEnrolled(ctx, userID)
	})
}

// isEnrolmentCall reports whether a held account may still make this call.
func isEnrolmentCall(r *http.Request) bool {
	return enrolmentPaths[enrolmentPath{r.Method, r.URL.Path}] || strings.HasPrefix(r.URL.Path, signInPrefix)
}

func writeEnrolmentRequired(w http.ResponseWriter) {
	w.Header().Set(headerContentType, contentTypeJSON)
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(enrolmentRefusal{
		Error: "platform staff must turn on two-step sign-in first", Code: ErrCodeSecondStepEnrolmentRequired,
	})
}

type enrolmentRefusal struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}
