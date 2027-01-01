package middleware

import (
	"net/http"
	"strings"
)

var (
	corsAllowMethods = strings.Join([]string{"GET", "POST", "PUT", "DELETE", "OPTIONS", "PATCH"}, ", ")
	corsAllowHeaders = strings.Join([]string{"Authorization", headerContentType, "X-Request-ID", "X-CSRF-Token", "If-Match", "If-None-Match", "Prefer"}, ", ")
)

// CORS returns middleware that validates Origin against allowed origins
// and sets appropriate CORS response headers.
func CORS(allowedOrigins []string) func(http.Handler) http.Handler {
	wildcard := len(allowedOrigins) == 1 && allowedOrigins[0] == "*"
	originSet := buildOriginSet(allowedOrigins)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			originAllowed := origin != "" && (wildcard || originSet[origin])

			if originAllowed {
				setCORSOriginHeaders(w, origin, originSet[origin])
			}

			if r.Method == http.MethodOptions {
				handlePreflight(w, originAllowed)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

func buildOriginSet(origins []string) map[string]bool {
	set := make(map[string]bool, len(origins))
	for _, o := range origins {
		set[o] = true
	}
	return set
}

// setCORSOriginHeaders grants credentials only to an origin named in the
// allowlist; the wildcard would otherwise hand the session cookie to any page.
func setCORSOriginHeaders(w http.ResponseWriter, origin string, withCredentials bool) {
	w.Header().Set("Access-Control-Allow-Origin", origin)
	if withCredentials {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	}
	w.Header().Set("Access-Control-Expose-Headers", FunctionResponseHeader)
	w.Header().Set("Vary", "Origin")
}

// FunctionResponseHeader marks a response that is a user function's answer
// relayed as-is, not the platform's own; Studio reads it to tell a function's
// 401 from its session ending.
const FunctionResponseHeader = "X-Excalibase-Function-Response"

func handlePreflight(w http.ResponseWriter, originAllowed bool) {
	if originAllowed {
		w.Header().Set("Access-Control-Allow-Methods", corsAllowMethods)
		w.Header().Set("Access-Control-Allow-Headers", corsAllowHeaders)
		w.Header().Set("Access-Control-Max-Age", "3600")
	}
	w.WriteHeader(http.StatusNoContent)
}

// ExceptPathPrefix applies mw to every request whose path does not start with
// prefix; requests under prefix go straight to the next handler.
func ExceptPathPrefix(prefix string, mw func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		wrapped := mw(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, prefix) {
				next.ServeHTTP(w, r)
				return
			}
			wrapped.ServeHTTP(w, r)
		})
	}
}
