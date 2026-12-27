package middleware

import "net/http"

// RefuseQueryMethod answers 405 to the QUERY method. The router would hand it to every route that takes all
// methods, and none of them, nor the route policy, is written for it.
func RefuseQueryMethod(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "QUERY" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}
