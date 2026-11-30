package middleware

import (
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
)

// RequireNavigationOrTrustedOriginForCookieGet guards a GET that does heavy or
// sensitive work, such as a whole-database dump. The Strict session cookie
// still rides along from same-site pages like hosted customer apps, and the
// origin check skips GET, so an <img> there could start the work. A
// cookie-authenticated GET passes only as a top-level navigation or from a
// trusted origin. A bearer token cannot be set by a foreign page.
func RequireNavigationOrTrustedOriginForCookieGet(trusted []string) func(http.Handler) http.Handler {
	allowed := make(map[string]bool, len(trusted))
	for _, o := range trusted {
		allowed[o] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cookieAuthenticatedGet(r) &&
				r.Header.Get("Sec-Fetch-Dest") != "document" &&
				!trustedOrigin(allowed, requestOrigin(r)) {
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
