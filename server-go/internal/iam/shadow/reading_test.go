package shadow

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

// serveAt drives one request through a router the test built, with the shadow check on.
func serveAt(t *testing.T, mount func(chi.Router, http.HandlerFunc), target string) *recorded {
	t.Helper()
	got := &recorded{}
	shadow := shadowOver(true, &directory{}, got, nil)
	defer shadow.Close()
	router := chi.NewRouter()
	router.Use(shadow.Middleware)
	mount(router, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	request := httptest.NewRequest(http.MethodGet, target, nil)
	router.ServeHTTP(httptest.NewRecorder(), request)
	shadow.Idle()
	return got
}

func TestFullPatternMismatchRaisesAnAlert(t *testing.T) {
	got := serveAt(t, func(r chi.Router, h http.HandlerFunc) { r.Get("/api/orgs/{id}/", h) }, aRoute)
	if got.ofKind(KindPatternMismatch) != 1 {
		t.Fatalf("a router that read the route another way raised no alert: %+v", got.all())
	}
	if routed := got.all()[0].Routed; routed != "/api/orgs/{id}" {
		t.Errorf("the alert does not say what the router used: %q", routed)
	}
}

func TestAgreeingPatternsRaiseNoAlert(t *testing.T) {
	got := serveAt(t, func(r chi.Router, h http.HandlerFunc) { r.Get(aPattern, h) }, aRoute)
	if got.ofKind(KindPatternMismatch)+got.ofKind(KindParamsMismatch) != 0 {
		t.Fatalf("an alert for a router that agrees: %+v", got.all())
	}
}

// A gate inside a mounted subtree can answer before the leaf is chosen; chi then
// still reports the subtree, and the table's pattern need only extend it.
func TestARequestAnsweredInsideASubtreeRaisesNoAlert(t *testing.T) {
	got := serveAt(t, func(r chi.Router, h http.HandlerFunc) {
		r.Route("/api/orgs", func(sub chi.Router) {
			sub.Use(func(http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
			})
			sub.Get("/{orgId}/", h)
		})
	}, aRoute)
	if got.ofKind(KindPatternMismatch) != 0 {
		t.Fatalf("an alert for a request a subtree gate answered: %+v", got.all())
	}
}

func TestAgreesNeedsTheSameRouteOrAPartialItExtends(t *testing.T) {
	for _, tc := range []struct {
		looked, routed string
		want           bool
	}{
		{"/api/orgs/{orgId}/", "/api/orgs/{orgId}", true},
		{"/api/orgs/{orgId}/", "/api/orgs/*", true},
		{"/api/orgs/{orgId}/", "/api/admin/*", false},
		{"/api/orgs/{orgId}/", "/api/orgs/{id}/", false},
		{"/api/orgs/{orgId}/", "", false},
		{"/api/orgs/{orgId}/", "/api/orgs/{orgId}/members/*", false},
	} {
		if got := Agrees(tc.looked, tc.routed); got != tc.want {
			t.Errorf("Agrees(%q, %q) = %v, want %v", tc.looked, tc.routed, got, tc.want)
		}
	}
}

func TestParamsTheRouterReadDifferentlyRaiseAnAlert(t *testing.T) {
	if sameParams(map[string]string{"orgId": "org-a"}, map[string]string{"orgId": "org-b"}) {
		t.Fatal("different values compared equal")
	}
	if !sameParams(map[string]string{"orgId": "org-a"}, map[string]string{"orgId": "org-a", "*": "members"}) {
		t.Fatal("a subtree's wildcard made equal params differ")
	}
}

func TestRawPathAndDotSegmentsAreCounted(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		kind         Kind
	}{
		{"an escaped slash in an id", "/api/orgs/org%2Fa/", KindPathEncoded},
		{"a dot segment", "/api/orgs/./org-a/", KindPathDotSegment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := &recorded{}
			shadow := shadowOver(true, &directory{}, got, nil)
			defer shadow.Close()
			router := chi.NewRouter()
			router.Use(shadow.Middleware)
			router.Get("/api/orgs/*", func(http.ResponseWriter, *http.Request) {})
			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, tc.target, nil))
			shadow.Idle()
			if got.ofKind(tc.kind) != 1 {
				t.Fatalf("not counted as %s: %+v", tc.kind, got.all())
			}
		})
	}
}

func TestAnIdNamedByTheRowIsResolvedFromTheStoreNotTheRequest(t *testing.T) {
	dir := &directory{}
	got := &recorded{}
	shadow := shadowOver(true, dir, got, nil)
	defer shadow.Close()
	answerOf(served(shadow, &domain.User{ID: "usr-1", Role: "user"}, func(w http.ResponseWriter, _ *http.Request) {}))
	shadow.Idle()
	if dir.callCount() == 0 {
		t.Fatal("the org the path names was not read from the platform store")
	}
}
