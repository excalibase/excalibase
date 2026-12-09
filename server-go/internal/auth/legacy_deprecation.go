package auth

import "net/http"

// DeprecateLegacyTokens marks a response to a request authenticated by a
// legacy bearer token (excb_), so callers learn to move to access keys. Keys,
// sessions, service tokens and metrics keys are not legacy tokens.
func DeprecateLegacyTokens(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := GetToken(r.Context())
		if token != nil && !token.IsAccessKey() && !IsSessionToken(token) && !IsCapabilityToken(token) && !IsMetricsKey(token) {
			w.Header().Set("Deprecation", "true")
		}
		next.ServeHTTP(w, r)
	})
}
