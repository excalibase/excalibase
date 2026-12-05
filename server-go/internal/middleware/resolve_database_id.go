package middleware

import (
	"context"
	"log"
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// KeyResolver turns a public database id into the internal key.
type KeyResolver interface {
	Resolve(ctx context.Context, alias string) (key string, found bool, err error)
}

// databasePathPrefixes are the routes whose next segment names a database: the
// console and runtime routes, plus the public per-project functions and app storage.
var databasePathPrefixes = []string{
	"/api/projects/", "/projects/", "/internal/runtime/projects/", "/functions/v1/", "/storage/v1/",
}

const errDatabaseIDUnavailable = "database lookup unavailable"

// ResolveDatabaseID rewrites a db- id in the project segment of the path to the
// internal key before chi routes, so every gate and handler behind it, the metrics
// key and egress-cap checks included, sees one spelling. An unknown id is left as it
// is and gets the same 404 an unknown proj- id gets; a failed lookup refuses the
// request rather than serving it under an id nothing recognises.
func ResolveDatabaseID(keys KeyResolver) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			segment, prefix, ok := databaseSegment(r)
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			key, found, err := keys.Resolve(r.Context(), segment)
			if err != nil {
				log.Printf("ERROR: resolve database id %s: %v", segment, err)
				writeGateError(w, http.StatusServiceUnavailable, errDatabaseIDUnavailable)
				return
			}
			if !found || key == segment {
				next.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, withDatabasePath(r, prefix, segment, key))
		})
	}
}

// databaseSegment finds a db- id in the project segment. A path with an escaped
// form is left alone: rewriting what the router would read differently is a guess.
func databaseSegment(r *http.Request) (segment, prefix string, ok bool) {
	if r.URL.RawPath != "" {
		return "", "", false
	}
	for _, candidate := range databasePathPrefixes {
		rest, matched := strings.CutPrefix(r.URL.Path, candidate)
		if !matched {
			continue
		}
		segment, _, _ = strings.Cut(rest, "/")
		if domain.IsCanonicalDatabaseID(segment) {
			return segment, candidate, true
		}
		return "", "", false
	}
	return "", "", false
}

func withDatabasePath(r *http.Request, prefix, segment, key string) *http.Request {
	rewritten := r.Clone(r.Context())
	rewritten.URL.Path = prefix + key + strings.TrimPrefix(r.URL.Path, prefix+segment)
	return rewritten
}
