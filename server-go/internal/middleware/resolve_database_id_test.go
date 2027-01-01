package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/lookuplimit"
)

type fakeKeys struct {
	keys  map[string]string
	err   error
	asked []string
}

func (f *fakeKeys) Resolve(_ context.Context, alias string) (string, bool, error) {
	f.asked = append(f.asked, alias)
	if f.err != nil {
		return "", false, f.err
	}
	key, found := f.keys[alias]
	return key, found, nil
}

// Held is false: every id is looked up, as on a server that just started.
func (f *fakeKeys) Held(string) bool { return false }

func legacyKeys() *fakeKeys {
	return &fakeKeys{keys: map[string]string{"db-abc": "proj-abc", "proj-abc": "proj-abc", "db-new1": "db-new1"}}
}

// serveResolved routes through chi like the platform does, with the rewrite mounted
// first, and answers what the route handler saw.
func serveResolved(keys KeyResolver, target string) (code int, seen string) {
	router := chi.NewRouter()
	router.Use(ResolveDatabaseID(keys, lookuplimit.New(nil)))
	handler := func(w http.ResponseWriter, r *http.Request) {
		seen = chi.URLParam(r, "projectId")
		w.WriteHeader(http.StatusOK)
	}
	router.Get("/api/projects/{projectId}/schema", handler)
	router.Get("/projects/{projectId}/info", handler)
	router.Get("/internal/runtime/projects/{projectId}/status", handler)
	router.HandleFunc("/functions/v1/{projectId}/http/*", handler)
	router.HandleFunc("/functions/v1/{projectId}/{fnId}", handler)
	router.Route("/storage/v1/{projectId}", func(r chi.Router) {
		r.Get("/buckets/{bucket}/objects", handler)
		r.Get("/", handler)
	})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	return recorder.Code, seen
}

func TestChiPathValuesAreInternalKeyAfterRewrite(t *testing.T) {
	for _, target := range []string{
		"/api/projects/db-abc/schema", "/projects/db-abc/info", "/internal/runtime/projects/db-abc/status",
	} {
		if code, seen := serveResolved(legacyKeys(), target); code != http.StatusOK || seen != "proj-abc" {
			t.Errorf("GET %s: %d, handler saw %q, want proj-abc", target, code, seen)
		}
	}
}

func TestResolveDatabaseIdRunsBeforeRouting(t *testing.T) {
	// The route pattern has no {projectId} for a db- id unless the path was rewritten
	// before chi matched it, so a 200 here proves the rewrite precedes routing.
	if code, _ := serveResolved(legacyKeys(), "/api/projects/db-abc/schema"); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
}

func TestOldProjIdStillServes(t *testing.T) {
	if code, seen := serveResolved(legacyKeys(), "/api/projects/proj-abc/schema"); code != http.StatusOK || seen != "proj-abc" {
		t.Errorf("%d %q", code, seen)
	}
}

func TestANewDatabaseWhoseKeyIsItsPublicIdResolvesToItself(t *testing.T) {
	if _, seen := serveResolved(legacyKeys(), "/api/projects/db-new1/schema"); seen != "db-new1" {
		t.Errorf("saw %q", seen)
	}
}

func TestAliasAndCanonicalGiveSame404ForUnknown(t *testing.T) {
	keys := legacyKeys()
	codes := map[string]int{}
	for _, id := range []string{"db-zzz", "proj-zzz"} {
		code, seen := serveResolved(keys, "/api/projects/"+id+"/schema")
		codes[id] = code
		if seen != id {
			t.Errorf("unknown %s must reach the handler unchanged, saw %q", id, seen)
		}
	}
	if codes["db-zzz"] != codes["proj-zzz"] {
		t.Errorf("unknown ids answer differently: %v", codes)
	}
}

func TestContainerAndOtherIDsAreNeverLookedUp(t *testing.T) {
	keys := legacyKeys()
	serveResolved(keys, "/api/projects/prj-container1/schema")
	serveResolved(keys, "/api/projects/proj-abc/schema")
	serveResolved(keys, "/api/orgs/org-1/projects")
	if len(keys.asked) != 0 {
		t.Errorf("only db- ids are looked up, asked %v", keys.asked)
	}
}

func TestALookupFailureRefusesTheRequest(t *testing.T) {
	keys := &fakeKeys{err: errors.New("platform db down")}
	code, seen := serveResolved(keys, "/api/projects/db-abc/schema")
	if code != http.StatusServiceUnavailable || seen != "" {
		t.Errorf("%d, handler saw %q; want 503 and no handler", code, seen)
	}
}

func TestAnEncodedPathIsRefusedNotGuessed(t *testing.T) {
	code, seen := serveResolved(legacyKeys(), "/api/projects/db%2Dabc/schema")
	if seen == "proj-abc" {
		t.Errorf("an escaped id must not be rewritten, handler saw %q (code %d)", seen, code)
	}
}

func TestOnlyTheProjectSegmentIsRewritten(t *testing.T) {
	router := chi.NewRouter()
	router.Use(ResolveDatabaseID(legacyKeys(), lookuplimit.New(nil)))
	var tail string
	router.Get("/api/projects/{projectId}/tables/{table}", func(w http.ResponseWriter, r *http.Request) {
		tail = chi.URLParam(r, "table")
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/projects/db-abc/tables/db-abc", nil))
	if tail != "db-abc" {
		t.Errorf("a later segment was rewritten: %q", tail)
	}
}

// A metrics key bound to the legacy key reads the metrics of its database under either spelling.
func TestMetricsKeyBoundToProjMatchesDbPath(t *testing.T) {
	for _, target := range []string{"/api/projects/db-abc/metrics", "/api/projects/proj-abc/metrics"} {
		reached := false
		router := chi.NewRouter()
		router.Use(ResolveDatabaseID(legacyKeys(), lookuplimit.New(nil)))
		router.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !metricsKeyMayCall(r, "proj-abc") {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		router.Get("/api/projects/{projectId}/metrics", func(http.ResponseWriter, *http.Request) { reached = true })
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, target, nil))
		if !reached {
			t.Errorf("GET %s: the metrics key was refused", target)
		}
	}
}

// The public per-project routes name the database in the path too (functions and app storage).
var publicProjectTargets = []string{
	"/functions/v1/%s/hello",
	"/functions/v1/%s/http/orders/1",
	"/storage/v1/%s/buckets/avatars/objects",
	"/storage/v1/%s",
}

func TestPublicFunctionAndStoragePathsSeeTheInternalKey(t *testing.T) {
	for _, pattern := range publicProjectTargets {
		target := fmt.Sprintf(pattern, "db-abc")
		if code, seen := serveResolved(legacyKeys(), target); code != http.StatusOK || seen != "proj-abc" {
			t.Errorf("GET %s: %d, handler saw %q, want proj-abc", target, code, seen)
		}
	}
}

func TestPublicPathsKeepProjIDsAndAnswerUnknownDbIDLikeUnknownProjID(t *testing.T) {
	for _, pattern := range publicProjectTargets {
		for _, id := range []string{"proj-abc", "db-zzz", "proj-zzz"} {
			target := fmt.Sprintf(pattern, id)
			if code, seen := serveResolved(legacyKeys(), target); code != http.StatusOK || seen != id {
				t.Errorf("GET %s: %d, handler saw %q, want %q untouched", target, code, seen, id)
			}
		}
	}
}

func TestPublicPathsRewriteOnlyTheIDSegment(t *testing.T) {
	router := chi.NewRouter()
	router.Use(ResolveDatabaseID(legacyKeys(), lookuplimit.New(nil)))
	var fn string
	router.HandleFunc("/functions/v1/{projectId}/{fnId}", func(w http.ResponseWriter, r *http.Request) {
		fn = chi.URLParam(r, "fnId")
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/functions/v1/db-abc/db-abc", nil))
	if fn != "db-abc" {
		t.Errorf("function id was rewritten: %q", fn)
	}
}

func TestPublicPathsRefuseWhenTheLookupFails(t *testing.T) {
	keys := &fakeKeys{err: errors.New("platform db down")}
	for _, pattern := range publicProjectTargets {
		target := fmt.Sprintf(pattern, "db-abc")
		if code, seen := serveResolved(keys, target); code != http.StatusServiceUnavailable || seen != "" {
			t.Errorf("GET %s: %d, handler saw %q; want 503", target, code, seen)
		}
	}
}

func TestEscapedTailsAreKeptWhileTheIDIsRewritten(t *testing.T) {
	for _, tc := range []struct{ target, wantSplat string }{
		{"/storage/v1/db-abc/buckets/avatars/objects/a%40b.png", "a%40b.png"},
		{"/storage/v1/db-abc/buckets/avatars/objects/me%2B2x.png", "me%2B2x.png"},
		{"/storage/v1/db-abc/buckets/avatars/objects/dir%2Ffile.png", "dir%2Ffile.png"},
		{"/functions/v1/db-abc/http/a%2Fb", "a%2Fb"},
		{"/api/projects/db-abc/files/a%40b", "a%40b"},
	} {
		var seen, splat string
		router := chi.NewRouter()
		router.Use(ResolveDatabaseID(legacyKeys(), lookuplimit.New(nil)))
		handler := func(w http.ResponseWriter, r *http.Request) {
			seen = chi.URLParam(r, "projectId")
			splat = chi.URLParam(r, "*")
		}
		router.Get("/storage/v1/{projectId}/buckets/{bucket}/objects/*", handler)
		router.HandleFunc("/functions/v1/{projectId}/http/*", handler)
		router.Get("/api/projects/{projectId}/files/*", handler)
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, tc.target, nil))
		if seen != "proj-abc" || splat != tc.wantSplat {
			t.Errorf("GET %s: project %q splat %q, want proj-abc and %q", tc.target, seen, splat, tc.wantSplat)
		}
	}
}

func TestProjIDsNeverReachTheLookupOnAnyPublicPattern(t *testing.T) {
	keys := &fakeKeys{err: errors.New("platform db down")}
	for _, pattern := range publicProjectTargets {
		target := fmt.Sprintf(pattern, "proj-abc")
		if code, seen := serveResolved(keys, target); code != http.StatusOK || seen != "proj-abc" {
			t.Errorf("GET %s: %d saw %q, want 200 proj-abc", target, code, seen)
		}
	}
	if len(keys.asked) != 0 {
		t.Errorf("proj- ids were looked up: %v", keys.asked)
	}
}

func TestMalformedDatabaseIDsAreNeverLookedUp(t *testing.T) {
	keys := legacyKeys()
	for _, id := range []string{"db-" + strings.Repeat("a", 65), "db-" + strings.Repeat("a", 62), "db-a.b", "db-a:b", "db-a$b"} {
		serveResolved(keys, "/functions/v1/"+id+"/hello")
	}
	if len(keys.asked) != 0 {
		t.Errorf("malformed ids reached the lookup: %v", keys.asked)
	}
	serveResolved(keys, "/functions/v1/db-"+strings.Repeat("a", 61)+"/hello")
	if len(keys.asked) != 1 {
		t.Errorf("a 64-char id (db- and 61 more) must be looked up, asked %v", keys.asked)
	}
}

func TestAnEscapedIDSegmentIsNeverLookedUp(t *testing.T) {
	keys := legacyKeys()
	serveResolved(keys, "/storage/v1/db%2Dabc/buckets/avatars/objects")
	serveResolved(keys, "/api/projects/db%2Dabc/schema")
	if len(keys.asked) != 0 {
		t.Errorf("an escaped id reached the lookup: %v", keys.asked)
	}
}
