// Package overbreak lets the code that writes an answer say what stays true of it when a connection to
// the platform database broke during the request (EXC-1447).
package overbreak

import "net/http"

// Marker is the writer that would otherwise replace an error given over a break.
type Marker interface {
	// Keep keeps the answer whatever its status.
	Keep()
	// NothingRan keeps a 503 with Retry-After: it may be sent again as it says.
	NothingRan()
}

// Keep is for a sentence of ours that names what is left for the caller to clean up or check.
func Keep(w http.ResponseWriter) { mark(w, Marker.Keep) }

// NothingRan is for a refusal given before anything of the request was sent or saved. It says nothing
// about an answer of another status, so it may be called ahead of a writer that chooses one.
func NothingRan(w http.ResponseWriter) { mark(w, Marker.NothingRan) }

func mark(w http.ResponseWriter, set func(Marker)) {
	for {
		if marker, ok := w.(Marker); ok {
			set(marker)
			return
		}
		wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = wrapped.Unwrap()
	}
}
