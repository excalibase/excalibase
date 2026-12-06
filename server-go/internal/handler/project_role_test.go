package handler

import (
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
)

// callerWithProjectRole puts a resolved project access holding role on the
// request, as RequireProjectAccess does in production. An empty role leaves
// the request with no resolved access.
func callerWithProjectRole(role string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if role != "" {
				access := &custommw.ProjectAccess{Member: &domain.OrgMember{Role: role}}
				r = r.WithContext(custommw.WithProjectAccess(r.Context(), access))
			}
			// A request may carry the scopes of the token it was made with, as the access middleware leaves them.
			if scopes := r.Header.Get(testScopesHeader); scopes != "" {
				r = r.WithContext(auth.SetToken(r.Context(), &domain.AccessToken{Scopes: scopes}))
			}
			next.ServeHTTP(w, r)
		})
	}
}

const testScopesHeader = "X-Test-Token-Scopes"
