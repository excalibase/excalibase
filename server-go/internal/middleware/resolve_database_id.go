package middleware

import (
	"context"
	"log"
	"net/http"
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/lookuplimit"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
)

// KeyResolver turns a public database id into the internal key.
type KeyResolver interface {
	Resolve(ctx context.Context, alias string) (key string, found bool, err error)
	// Held is true when alias has an answer here that needs no new lookup to be trusted.
	Held(alias string) bool
}

// databasePathPrefixes are the routes whose next segment names a database: the
// console and runtime routes, plus the public per-project functions and app storage.
var databasePathPrefixes = []string{
	"/api/projects/", "/projects/", "/internal/runtime/projects/", "/functions/v1/", "/storage/v1/",
}

const (
	errDatabaseIDUnavailable = "database lookup unavailable"
	errTooManyLookups        = "too many requests, retry shortly"
)

// ResolveDatabaseID rewrites a db- id in the project segment of the path to the
// internal key before chi routes, so every gate and handler behind it, the metrics
// key and egress-cap checks included, sees one spelling. An unknown id is left as it
// is and gets the same 404 an unknown proj- id gets; a failed lookup refuses the
// request rather than serving it under an id nothing recognises. An id not held here
// is looked up only when limits admits its caller; a found id gives that back.
func ResolveDatabaseID(keys KeyResolver, limits *lookuplimit.Limits) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			segment, prefix, ok := databaseSegment(r)
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			ticket, ok := admitLookup(w, r, keys, limits, segment)
			if !ok {
				return
			}
			key, found, err := resolveAdmitted(r.Context(), keys, segment, ticket)
			if err != nil {
				log.Printf("ERROR: resolve database id %s: %v", segment, err)
				overbreak.NothingRan(w)
				w.Header().Set(headerRetryAfter, "5")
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

// admitLookup lets the lookup of an id not held here through while its caller has
// allowance left, and otherwise answers the request itself. A held id needs no ticket.
func admitLookup(w http.ResponseWriter, r *http.Request, keys KeyResolver, limits *lookuplimit.Limits, segment string) (*lookuplimit.Ticket, bool) {
	if keys.Held(segment) {
		return nil, true
	}
	internal := IsInternalListener(r)
	ticket, ok := limits.Admit(internal, clientaddr.FromRequest(r))
	if !ok {
		metrics.CountLookupRefusal(listenerName(internal))
		overbreak.NothingRan(w)
		w.Header().Set(headerRetryAfter, "1")
		writeGateError(w, http.StatusTooManyRequests, errTooManyLookups)
		return nil, false
	}
	return ticket, true
}

// resolveAdmitted looks segment up; a found id gives back what its ticket spent.
func resolveAdmitted(ctx context.Context, keys KeyResolver, segment string, ticket *lookuplimit.Ticket) (string, bool, error) {
	key, found, err := keys.Resolve(ctx, segment)
	if err == nil && found {
		ticket.Found()
	}
	return key, found, err
}

func listenerName(internal bool) string {
	if internal {
		return "internal"
	}
	return "public"
}

// databaseIDShape is what a database id may look like: "db-" and 1 to 61 more characters, 64 in all,
// the bound the handlers' validPathID puts on any project id, so a longer or odder segment never costs a lookup.
var databaseIDShape = regexp.MustCompile(`^db-[a-zA-Z0-9_-]{1,61}$`)

// databaseSegment finds a db- id in the project segment. The id itself must travel
// unescaped, as the router would read it; an escaped tail after it is left as sent.
func databaseSegment(r *http.Request) (segment, prefix string, ok bool) {
	escaped := r.URL.EscapedPath()
	for _, candidate := range databasePathPrefixes {
		rest, matched := strings.CutPrefix(r.URL.Path, candidate)
		if !matched {
			continue
		}
		segment, _, _ = strings.Cut(rest, "/")
		escapedRest, _ := strings.CutPrefix(escaped, candidate)
		escapedSegment, _, _ := strings.Cut(escapedRest, "/")
		if segment == escapedSegment && databaseIDShape.MatchString(segment) {
			return segment, candidate, true
		}
		return "", "", false
	}
	return "", "", false
}

func withDatabasePath(r *http.Request, prefix, segment, key string) *http.Request {
	rewritten := r.Clone(r.Context())
	head := prefix + segment
	rewritten.URL.Path = prefix + key + strings.TrimPrefix(r.URL.Path, head)
	if r.URL.RawPath != "" {
		rewritten.URL.RawPath = prefix + key + strings.TrimPrefix(r.URL.RawPath, head)
	}
	return rewritten
}
