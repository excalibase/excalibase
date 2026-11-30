package middleware

import (
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
)

// RequireTrustedOriginForCookieGet guards a GET that does heavy or sensitive
// work, such as a whole-database dump. The Strict session cookie still rides
// along from same-site pages like hosted customer apps, whether by <img>,
// fetch, a link or location changes, and the origin check skips GET. So a
// cookie-authenticated GET passes only with a trusted Origin or Referer.
// Studio's own link carries its origin as Referer. A bearer token cannot be
// set by a foreign page.
func RequireTrustedOriginForCookieGet(trusted []string) func(http.Handler) http.Handler {
	allowed := make(map[string]bool, len(trusted))
	for _, o := range trusted {
		allowed[o] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cookieAuthenticatedGet(r) && !trustedOrigin(allowed, requestOrigin(r)) {
				http.Error(w, `{"error":"cross-origin request refused"}`, http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func cookieAuthenticatedGet(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if carriesBearerToken(r) {
		return false
	}
	return auth.HasCookie(r, auth.LegacySessionCookieName)
}
