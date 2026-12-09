package main

import "net/http"

// requireMySQLServed answers 404 where MySQL projects cannot be created, so the
// catalogue is not offered for an engine this installation lacks.
func requireMySQLServed(served bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !served {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
