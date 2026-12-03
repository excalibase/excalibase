package middleware

import (
	"encoding/json"
	"net/http"
)

const (
	headerContentType = "Content-Type"
	jsonContentType   = "application/json"
	jsonErrorKey      = "error"
)

// FunctionsUnavailableMessage is what every surface says when this install runs no function runtime.
const FunctionsUnavailableMessage = "functions are not available on this install"

// RequireFunctions refuses a function route with a clear 503 when the install offers no runtime
// (a single host without one), instead of letting a deploy fail halfway with a 502 (EXC-965).
func RequireFunctions(available bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if available {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(headerContentType, jsonContentType)
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{jsonErrorKey: FunctionsUnavailableMessage, "code": "functions_unavailable"})
		})
	}
}
