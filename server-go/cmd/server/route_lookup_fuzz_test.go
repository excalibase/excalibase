package main

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/iam/shadow"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/go-chi/chi/v5"
)

var (
	fuzzMuxOnce sync.Once
	fuzzMux     *chi.Mux
	fuzzMounted map[string]bool
)

// routerMux is the real router's own matcher, built once for the process, and the routes it mounts
// (chi's Find answers a partial pattern for a path that reaches a subtree and no route in it).
func routerMux(t *testing.T) (*chi.Mux, map[string]bool) {
	fuzzMuxOnce.Do(func() {
		silenceRecovererStacks(t)
		harness, _ := policyRouter(t)
		fuzzMux = harness.router.(*chi.Mux)
		fuzzMounted = map[string]bool{}
		err := chi.Walk(fuzzMux, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			fuzzMounted[method+" "+route] = true
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	return fuzzMux, fuzzMounted
}

var fuzzRouteMethods = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead}

func findInRouter(mux *chi.Mux, mounted map[string]bool, method, path string) (*chi.Context, string) {
	routing := chi.NewRouteContext()
	pattern := mux.Find(routing, method, path)
	if !mounted[method+" "+pattern] {
		pattern = ""
	}
	return routing, pattern
}

// routePathOf is the path chi routes on: the raw one when the request carries one, as chi's own ServeHTTP reads it.
func routePathOf(target *url.URL) string {
	if target.RawPath != "" {
		return target.RawPath
	}
	return target.Path
}

// Whatever the path, the row the table finds is the route chi finds, with the same ids. Where they differ
// the request carries an escape or a dot segment, which the shadow check counts and a refusal is for.
func FuzzLookupAgreesWithChi(f *testing.F) {
	for _, seed := range []string{
		"/api/projects/prj-abcdefghijkl/services", "/api/projects/prj-abcdefghijkl/services/", "/api/projects//services",
		"/api/projects/a%2Fb/services", "/api/projects/a%2fb/services/", "/api/projects/%2e%2e/services", "/api/projects/./services",
		"/api/projects/x/storage/buckets/b/objects/a%2Fb", "/api/projects/x/storage/buckets/b/objects/a/../b",
		"/api/orgs/o/projects/p/members/", "/api/orgs//members/", "/api/provision/x/", "/api/provision/x", "/api/provision//cluster",
		"/api/provision/x/cluster/", "/api//provision/x/", "/api/admin/orgs", "/api/admin/", "/metrics", "//api/orgs/", "/api/orgs/o%00/",
		"/functions/v1/x/y/", "/storage/v1/x/tus/", "/storage/v1/x/tus",
	} {
		for method := range fuzzRouteMethods {
			f.Add(seed, uint8(method))
		}
	}
	f.Fuzz(func(t *testing.T, target string, methodPick uint8) {
		if !strings.HasPrefix(target, "/") {
			return
		}
		parsed, err := url.ParseRequestURI(target)
		if err != nil {
			return
		}
		method := fuzzRouteMethods[int(methodPick)%len(fuzzRouteMethods)]
		mux, mounted := routerMux(t)
		checkLookupAgainstChi(t, mux, mounted, method, parsed)
	})
}

func checkLookupAgainstChi(t *testing.T, mux *chi.Mux, mounted map[string]bool, method string, target *url.URL) {
	routing, chiPattern := findInRouter(mux, mounted, method, routePathOf(target))
	if chiPattern == "" && !strings.HasSuffix(routePathOf(target), "/") {
		// Find does not follow a mount's root without its slash, which the router itself serves.
		routing, chiPattern = findInRouter(mux, mounted, method, routePathOf(target)+"/")
	}
	match, found := routepolicy.LookupMatch(method, target.Path)
	switch {
	case chiPattern == "" && !found, isBareTusPath(target.Path):
		return
	case chiPattern != "" && found && agreeOnRoute(match, chiPattern, routing):
		return
	}
	row := &match.Row
	if !found {
		row = nil
	}
	if decision.CheckPath(target.Path, target.RawPath, row) == decision.PathClean {
		t.Fatalf("%s %q: chi reads %q (%v), the table reads %q (%v) and the path is plain", method, target.String(), chiPattern, routing.URLParams, match.Row.Pattern, match.Params)
	}
}

// agreeOnRoute is whether the table's row is chi's route, with the ids chi read.
func agreeOnRoute(match routepolicy.Match, chiPattern string, routing *chi.Context) bool {
	if !shadow.SamePattern(match.Row.Pattern, chiPattern) {
		return false
	}
	chiParams := map[string]string{}
	for i, key := range routing.URLParams.Keys {
		if key != "*" {
			chiParams[key] = routing.URLParams.Values[i]
		}
	}
	for key, value := range match.Params {
		if key != "*" && chiParams[key] != value {
			return false
		}
		delete(chiParams, key)
	}
	return len(chiParams) == 0
}
