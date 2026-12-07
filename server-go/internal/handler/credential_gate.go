package handler

import (
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// Some calls mint a credential granting more than a Developer's own rights: it
// bypasses row-level security or gives raw database or storage access. No
// credential may do more than the identity that creates it, so each is its own
// action (database:CreateServiceKey, database:CreateLoginRole,
// storage:CreateAccessKey), held by Admin until a policy grants it (EXC-444).

// errCredentialAdminOnly is the refusal for a call that mints a credential
// above the caller's own rung.
const errCredentialAdminOnly = "creating this credential needs the project Admin role"

// callerMay reports whether the caller holds the action on the path project.
// An unresolved access reads as no.
func callerMay(r *http.Request, action authz.Action) bool {
	return custommw.ProjectAccessFromContext(r.Context()).May(action)
}

// RequireCredentialPermission refuses a write unless the caller holds the
// action. Reads pass: listing keys shows prefixes and dates, never a secret.
func RequireCredentialPermission(action authz.Action) func(http.Handler) http.Handler {
	return requireCredential(func(string) authz.Action { return action })
}

// RequireAccessKeyCreator gates the storage access-key routes: a POST creates
// a key, a DELETE revokes one.
func RequireAccessKeyCreator() func(http.Handler) http.Handler {
	return requireCredential(accessKeyAction)
}

func accessKeyAction(method string) authz.Action {
	if method == http.MethodDelete {
		return authz.StorageRevokeAccessKey
	}
	return authz.StorageCreateAccessKey
}

func requireCredential(actionFor func(method string) authz.Action) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead && !callerMay(r, actionFor(r.Method)) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"insufficient project role"}`))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// callerMayReadAppValues reports whether the caller may read what an app's
// plain variables hold: Developer and above, never a Viewer, and not through a
// token that cannot write, which would otherwise read what it could not set.
func callerMayReadAppValues(r *http.Request) bool {
	return callerMay(r, authz.AppReadEnvValues) && auth.TokenMayRevealSecrets(auth.GetToken(r.Context()))
}

// roleHolds reports whether an org role holds the action today.
func roleHolds(role string, action authz.Action) bool {
	return routepolicy.RoleHolds(role, action)
}
