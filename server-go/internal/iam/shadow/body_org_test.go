package shadow

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/orgreport"
	"github.com/go-chi/chi/v5"
)

// bodyOrgRoute is a route whose org the request body names, which the handler reads.
const bodyOrgRoute = "/api/projects"

func postBodyOrg(t *testing.T, on bool, handler http.HandlerFunc) (*recorded, int) {
	t.Helper()
	return postBodyOrgWith(t, on, &domain.AccessToken{Scopes: auth.ScopeSession}, handler)
}

func postBodyOrgWith(t *testing.T, on bool, token *domain.AccessToken, handler http.HandlerFunc) (*recorded, int) {
	t.Helper()
	got := &recorded{}
	check := shadowOver(on, &directory{}, got, nil)
	defer check.Close()
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := auth.SetToken(auth.SetUser(r.Context(), aMember()), token)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	router.Use(check.Middleware)
	router.Post(bodyOrgRoute, handler)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, bodyOrgRoute, strings.NewReader(`{"orgId":"org-a"}`)))
	check.Idle()
	return got, recorder.Code
}

func TestARouteThatReportsItsOrgIsComparedNotSkipped(t *testing.T) {
	got, status := postBodyOrg(t, true, func(w http.ResponseWriter, r *http.Request) {
		orgreport.Resolved(r.Context(), "org-a")
		http.Error(w, "no", http.StatusForbidden)
	})
	if status != http.StatusForbidden || got.ofKind(KindCompared) != 1 || got.ofKind(KindSkippedBodyOrg) != 0 {
		t.Fatalf("status %d, results %+v", status, got.all())
	}
	if result := got.all()[0]; result.Reason != "not-a-member" || result.Direction != DirectionBothRefuse {
		t.Errorf("the org the handler named was not the one decided on: %+v", result)
	}
}

func TestARouteThatReportsNothingStaysSkipped(t *testing.T) {
	got, _ := postBodyOrg(t, true, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) })
	if got.ofKind(KindSkippedBodyOrg) != 1 || got.ofKind(KindCompared) != 0 {
		t.Fatalf("results %+v", got.all())
	}
}

func TestAReportedOrgThatDoesNotExistIsRefusedNotGuessed(t *testing.T) {
	got := &recorded{}
	dir := &directory{noOrg: true}
	check := shadowOver(true, dir, got, nil)
	defer check.Close()
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.SetToken(auth.SetUser(r.Context(), aMember()), &domain.AccessToken{Scopes: auth.ScopeSession})))
		})
	})
	router.Use(check.Middleware)
	router.Post(bodyOrgRoute, func(w http.ResponseWriter, r *http.Request) {
		orgreport.Resolved(r.Context(), "org-nowhere")
		w.WriteHeader(http.StatusNotFound)
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, bodyOrgRoute, nil))
	check.Idle()
	if got.ofKind(KindCompared) != 1 || got.all()[0].Reason != "unresolved-resource" {
		t.Fatalf("results %+v", got.all())
	}
}

func TestTheBodyIsLeftToTheHandler(t *testing.T) {
	var read string
	postBodyOrg(t, true, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		read = string(body)
		orgreport.Resolved(r.Context(), "org-a")
		w.WriteHeader(http.StatusNotFound)
	})
	if read != `{"orgId":"org-a"}` {
		t.Errorf("the handler read %q", read)
	}
}

func TestWithTheFlagOffTheHandlerFindsNoReport(t *testing.T) {
	collecting := true
	got, _ := postBodyOrg(t, false, func(w http.ResponseWriter, r *http.Request) {
		collecting = orgreport.Collecting(r.Context())
		orgreport.Resolved(r.Context(), "org-a")
		w.WriteHeader(http.StatusNotFound)
	})
	if collecting || len(got.all()) != 0 {
		t.Errorf("collecting=%v results %+v", collecting, got.all())
	}
}

// A gate refuses before the handler reads the body, so no org is reported; the decision answers such a
// request from the credential alone, and that answer is still compared.
func TestAGateRefusalBeforeTheHandlerIsStillCompared(t *testing.T) {
	got, status := postBodyOrgWith(t, true, &domain.AccessToken{Scopes: auth.ScopeRead}, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	if status != http.StatusForbidden || got.ofKind(KindCompared) != 1 {
		t.Fatalf("status %d, results %+v", status, got.all())
	}
	if result := got.all()[0]; result.Reason != "token-limit" || result.Direction != DirectionBothRefuse {
		t.Errorf("%+v", result)
	}
}
