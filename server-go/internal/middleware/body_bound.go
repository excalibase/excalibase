package middleware

import (
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/excalibase/provisioning-poc/internal/tableimport"
)

// The limits of the routes that honestly take more than SchemaBodyLimit (EXC-1457).
const (
	// MigrationBodyLimit is what the edge passes: a migration may carry rows.
	MigrationBodyLimit int64 = 10 << 20
	// TusPartBodyLimit is one part of a resumable upload.
	TusPartBodyLimit int64 = 10 << 20
	// WebhookBodyLimit is a GitHub delivery.
	WebhookBodyLimit int64 = 5 << 20
	// ScheduleBodyLimit is what a function hands the scheduler at once.
	ScheduleBodyLimit int64 = 8 << 20
	// importBodyLimit is the largest import file and the form around it.
	importBodyLimit = tableimport.MaxUploadBytes + 1<<20
	// siteBodyBackstop stands behind the handler's own limit, which is the plan's and at most about 1.2 GiB.
	siteBodyBackstop int64 = 2 << 30
)

type largeBody struct {
	longRoute
	limit int64
	// readHere is a route whose handler has no limit of its own: a signed-in caller's body is read here.
	readHere bool
}

func large(limit int64, pattern string, methods ...string) largeBody {
	return largeBody{longRoute: route(pattern, methods...), limit: limit}
}

// largeBodies is the whole list of routes that may take more than SchemaBodyLimit.
var largeBodies = []largeBody{
	// Table import: the file itself.
	large(importBodyLimit, `/api/schema/`+seg+`/import(/preview)?`, http.MethodPost),
	// Site deploy: the built site.
	large(siteBodyBackstop, `/api/projects/`+seg+`/sites/`+seg+`/deploy`, http.MethodPost),
	// Upload link: one file.
	large(storagesvc.MaxOwnHostPutBytes, `/storage/v1/object/upload/`+seg+`/`+seg+`/`+seg, http.MethodPut),
	// Resumable upload, from Studio and from apps: one part.
	large(TusPartBodyLimit, `/api/projects/`+seg+`/storage/tus(/.*)?`),
	large(TusPartBodyLimit, `/storage/v1/`+seg+`/buckets/`+seg+`/tus(/.*)?`),
	// GitHub's push and pull request deliveries.
	large(WebhookBodyLimit, `/api/sites/github/webhook`, http.MethodPost),
	// ctx.scheduler: a mutation's calls and their arguments.
	large(ScheduleBodyLimit, `/internal/runtime/projects/`+seg+`/scheduler`, http.MethodPost),
	// Migrations: SQL files, sent one or many at a time.
	{longRoute: route(`/api/provision/`+seg+`/migrations/(pending)?`, http.MethodPost), limit: MigrationBodyLimit, readHere: true},
}

func largeBodyFor(method, path string) (largeBody, bool) {
	for _, candidate := range largeBodies {
		if matches([]longRoute{candidate.longRoute}, method, path) {
			return candidate, true
		}
	}
	return largeBody{}, false
}

// answersOwnOrigins are the end-user routes: they answer a browser with their own CORS and their own, smaller,
// limits, so this leaves the answering to them.
func answersOwnOrigins(path string) bool {
	return strings.HasPrefix(path, "/functions/v1/") || strings.HasPrefix(path, "/storage/v1/")
}

// BoundBody holds every route to SchemaBodyLimit, or to its own limit in largeBodies. A signed-in caller's body
// is read here, so a handler never acts on a cut one; anybody else's is capped and read only if the route reads
// it. A route's own smaller limit still applies behind this.
func BoundBody(signedIn func(*http.Request) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		// One wrapper for each limit that is read here.
		read := map[int64]http.Handler{SchemaBodyLimit: LimitBody(SchemaBodyLimit)(next)}
		for _, listed := range largeBodies {
			if listed.readHere {
				read[listed.limit] = LimitBody(listed.limit)(next)
			}
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body == nil || r.Body == http.NoBody {
				next.ServeHTTP(w, r)
				return
			}
			listed, isLarge := largeBodyFor(r.Method, r.URL.Path)
			limit := SchemaBodyLimit
			if isLarge {
				limit = listed.limit
			}
			own := answersOwnOrigins(r.URL.Path)
			if !own && r.ContentLength > limit {
				refuseOversizedBody(w, limit)
				return
			}
			if !own && (!isLarge || listed.readHere) && signedIn(r) {
				read[limit].ServeHTTP(w, r)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			next.ServeHTTP(w, r)
		})
	}
}
