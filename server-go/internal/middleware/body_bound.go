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
	// siteBodyBackstop stands behind the handler's own limit, which is the plan's and at most about 1.3 GiB.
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
	{longRoute: route(`/api/provision/`+seg+`/migrations(/(pending)?)?`, http.MethodPost), limit: MigrationBodyLimit, readHere: true},
}

func largeBodyFor(method, path string) (largeBody, bool) {
	for _, candidate := range largeBodies {
		if matches([]longRoute{candidate.longRoute}, method, path) {
			return candidate, true
		}
	}
	return largeBody{}, false
}

// The end-user routes answer a browser with their own CORS and their own, smaller, limits, so BoundBody only
// caps them and leaves the answering to them.
const (
	publicFunctionsPrefix = "/functions/v1/"
	appStoragePrefix      = "/storage/v1/"
)

// bodyRule is what one request's body is held to.
type bodyRule struct {
	limit int64
	// readHere is whether a signed-in caller's body is read before the handler runs.
	readHere bool
	// ownAnswer is a route that writes its own refusal.
	ownAnswer bool
}

func bodyRuleFor(method, path string) bodyRule {
	own := strings.HasPrefix(path, publicFunctionsPrefix) || strings.HasPrefix(path, appStoragePrefix)
	rule := bodyRule{limit: SchemaBodyLimit, readHere: true, ownAnswer: own}
	if listed, ok := largeBodyFor(method, path); ok {
		rule.limit, rule.readHere = listed.limit, listed.readHere
	}
	return rule
}

// readers holds, for each limit that is read ahead, the handler that reads the whole body first.
func readers(next http.Handler) map[int64]http.Handler {
	read := map[int64]http.Handler{SchemaBodyLimit: LimitBody(SchemaBodyLimit)(next)}
	for _, listed := range largeBodies {
		if listed.readHere {
			read[listed.limit] = LimitBody(listed.limit)(next)
		}
	}
	return read
}

// BoundBody holds every route to SchemaBodyLimit, or to its own limit in largeBodies. A signed-in caller's body
// is read here, so a handler never acts on a cut one; anybody else's is capped and read only if the route reads
// it. A route's own smaller limit still applies behind this.
func BoundBody(signedIn func(*http.Request) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		read := readers(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body == nil || r.Body == http.NoBody {
				next.ServeHTTP(w, r)
				return
			}
			rule := bodyRuleFor(r.Method, r.URL.Path)
			if !rule.ownAnswer && r.ContentLength > rule.limit {
				refuseOversizedBody(w, rule.limit)
				return
			}
			if !rule.ownAnswer && rule.readHere && signedIn(r) {
				read[rule.limit].ServeHTTP(w, r)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, rule.limit)
			next.ServeHTTP(w, r)
		})
	}
}

// readAhead is whether a signed-in caller's body is read here, before the route's own handler.
func readAhead(method, path string) bool {
	rule := bodyRuleFor(method, path)
	return rule.readHere && !rule.ownAnswer
}
