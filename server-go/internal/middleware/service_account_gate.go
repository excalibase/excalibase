package middleware

import (
	"encoding/json"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

const errServiceAccountRefused = "a service account may not call this endpoint"

// ServiceAccountGate refuses a service account before any handler runs. It answers 403 on every route whose row
// does not say ServiceAccount and on every request no row matches. A public route answers a service account as
// it answers anyone, with the account taken out of the context. Every other caller passes untouched.
//
// Mount it on the root router right after the authentication middleware, so it covers routes added later.
func ServiceAccountGate(next http.Handler) http.Handler {
	return serviceAccountGateOver(routepolicy.Lookup)(next)
}

// rowLookup finds the row of the route a request reaches.
type rowLookup func(method, path string) (routepolicy.Row, bool)

func serviceAccountGateOver(lookup rowLookup) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler { return serviceAccountGate(lookup, next) }
}

func serviceAccountGate(lookup rowLookup, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := auth.GetServiceAccountPrincipal(r.Context()); !ok {
			next.ServeHTTP(w, r)
			return
		}
		row, found := lookup(r.Method, routedPath(r))
		switch {
		case found && row.Auth == routepolicy.AuthPublic:
			next.ServeHTTP(w, r.WithContext(auth.WithoutServiceAccountPrincipal(r.Context())))
		case found && row.ServiceAccount:
			next.ServeHTTP(w, r)
		default:
			writeServiceAccountRefused(w)
		}
	})
}

// routedPath is the path chi routes on: the escaped form when the request has one, so a path that decodes to a
// public route cannot be served as another.
func routedPath(r *http.Request) string {
	if r.URL.RawPath != "" {
		return r.URL.RawPath
	}
	return r.URL.Path
}

func writeServiceAccountRefused(w http.ResponseWriter) {
	w.Header().Set(headerContentType, jsonContentType)
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]string{jsonErrorKey: errServiceAccountRefused})
}
