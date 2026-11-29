package middleware

import (
	"context"
	"net/http"
	"strings"
)

// EndStreamsOnShutdown ends a long-lived stream, an event stream or an
// upgraded connection, when done closes. A shutdown waits for every request to
// finish, and a stream never does; ending it at the start of the drain frees
// its client to reconnect to another pod while ordinary requests still get the
// whole grace period. Pass the channel an http.Server's RegisterOnShutdown
// closes. A nil done changes nothing.
func EndStreamsOnShutdown(done <-chan struct{}) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if done == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !isStream(r) {
				next.ServeHTTP(w, r)
				return
			}
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			go func() {
				select {
				case <-done:
					cancel()
				case <-ctx.Done():
				}
			}()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func isStream(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/event-stream") || r.Header.Get("Upgrade") != ""
}
