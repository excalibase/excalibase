package shadow

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/go-chi/chi/v5"
)

// partialSeen is the pattern chi reports from a middleware at each depth of a
// nested mount, which is only the part of the route matched so far.
func partialSeen(t *testing.T, path string) []string {
	t.Helper()
	var seen []string
	probe := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, chi.RouteContext(r.Context()).RoutePattern())
			next.ServeHTTP(w, r)
		})
	}
	router := chi.NewRouter()
	router.Route("/api/provision", func(r chi.Router) {
		r.Use(probe)
		r.Route("/{projectId}", func(r chi.Router) {
			r.Use(probe)
			r.Route("/backup", func(r chi.Router) {
				r.Use(probe)
				r.Get("/list", func(http.ResponseWriter, *http.Request) {})
			})
		})
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	return seen
}

func TestLookupPatternExtendsChiPartialPattern(t *testing.T) {
	const target = "/api/provision/{projectId}/backup/list"
	seen := partialSeen(t, "/api/provision/proj-a/backup/list")
	if len(seen) != 3 {
		t.Fatalf("expected a partial pattern at each of 3 depths, got %q", seen)
	}
	for _, partial := range seen {
		if !PatternExtends(partial, target) {
			t.Errorf("chi's partial %q is not extended by %q", partial, target)
		}
	}
	for _, other := range []string{"/api/provision/{projectId}/credentials", "/api/projects/{projectId}/backup/list", "/api/provisionx/{projectId}/backup/list"} {
		if PatternExtends(seen[2], other) {
			t.Errorf("%q wrongly extends chi's partial %q", other, seen[2])
		}
	}
}

func TestPatternExtendsAtTheRootAndAtAWildcardTail(t *testing.T) {
	for partial, want := range map[string]bool{
		"": true, "/": true, "/api/*": true, "/api/auth/me": true,
		"/api/auth": true, "/api/aut": false, "/other/*": false,
	} {
		if got := PatternExtends(partial, "/api/auth/me"); got != want {
			t.Errorf("PatternExtends(%q) = %v, want %v", partial, got, want)
		}
	}
}

func TestEveryRowPatternExtendsEveryPrefixOfItself(t *testing.T) {
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	for key := range index {
		for end := 1; end < len(key.Pattern); end++ {
			if key.Pattern[end] != '/' {
				continue
			}
			if partial := key.Pattern[:end] + "/*"; !PatternExtends(partial, key.Pattern) {
				t.Fatalf("%q does not extend %q", key.Pattern, partial)
			}
		}
	}
}

func TestSamePatternIgnoresTheTrailingSlashChiDrops(t *testing.T) {
	for _, tc := range []struct {
		looked, routed string
		same           bool
	}{
		{"/api/orgs/{orgId}/", "/api/orgs/{orgId}", true},
		{"/api/orgs/{orgId}", "/api/orgs/{orgId}/", true},
		{"/api/orgs/{orgId}", "/api/orgs/{orgId}", true},
		{"/api/auth/me", "/api/auth/{thing}", false},
		{"/api/auth/me", "", false},
		{"/", "/", true},
	} {
		if got := SamePattern(tc.looked, tc.routed); got != tc.same {
			t.Errorf("SamePattern(%q, %q) = %v, want %v", tc.looked, tc.routed, got, tc.same)
		}
	}
}
