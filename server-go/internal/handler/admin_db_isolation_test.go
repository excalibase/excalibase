package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

const (
	isolationBase    = "/api/admin/db-isolation"
	isolationProject = "proj-victim"
	isolationReason  = `{"reason":"SYN flood on 30111"}`
)

type fakeIsolation struct {
	calls []string
	err   error
}

func (f *fakeIsolation) Status(context.Context) (service.DBIsolationStatus, error) {
	f.calls = append(f.calls, "status")
	return service.DBIsolationStatus{Mode: service.DBIsolationModeCluster, Available: true, Isolated: []string{isolationProject}}, f.err
}

func (f *fakeIsolation) result(projectID string, pool domain.DBAddressPool) (service.DBIsolationResult, error) {
	if f.err != nil {
		return service.DBIsolationResult{}, f.err
	}
	return service.DBIsolationResult{ProjectID: projectID, Host: projectID + ".db.example.com", Pool: pool, ServiceAddress: "203.0.113.20", DNSAddress: "203.0.113.20"}, nil
}

func (f *fakeIsolation) Isolate(_ context.Context, projectID string) (service.DBIsolationResult, error) {
	f.calls = append(f.calls, "isolate:"+projectID)
	return f.result(projectID, domain.DBAddressPoolQuarantine)
}

func (f *fakeIsolation) Restore(_ context.Context, projectID string) (service.DBIsolationResult, error) {
	f.calls = append(f.calls, "restore:"+projectID)
	return f.result(projectID, domain.DBAddressPoolDefault)
}

type isolationAudit struct {
	mu      sync.Mutex
	entries []domain.AuditEntry
}

func (a *isolationAudit) LogAudit(_ context.Context, entry *domain.AuditEntry) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.entries = append(a.entries, *entry)
	return nil
}

func isolationRouter(api service.DBIsolationAPI, audit *isolationAudit, flags features.Flags) http.Handler {
	h := NewAdminDBIsolationHandler(api, audit, flags)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := auth.SetUser(req.Context(), &domain.User{ID: "boss", Role: "platform_admin", Active: true})
			ctx = auth.SetToken(ctx, &domain.AccessToken{Scopes: auth.ScopeSession})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route(isolationBase, func(r chi.Router) { h.Routes(r) })
	return r
}

func isolationCall(router http.Handler, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func TestAdminDBIsolation_StatusIsServed(t *testing.T) {
	api := &fakeIsolation{}
	w := isolationCall(isolationRouter(api, &isolationAudit{}, features.NewStatic(features.DBIsolate)), http.MethodGet, isolationBase, "")
	var got service.DBIsolationStatus
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || !got.Available || got.Isolated[0] != isolationProject {
		t.Fatalf("status = %d %s", w.Code, w.Body.String())
	}
}

func TestAdminDBIsolation_FlagOffIsUnmounted(t *testing.T) {
	api := &fakeIsolation{}
	router := isolationRouter(api, &isolationAudit{}, features.NewStatic())
	for _, call := range [][2]string{{http.MethodGet, isolationBase}, {http.MethodPost, isolationBase + "/" + isolationProject + "/isolate"}} {
		if w := isolationCall(router, call[0], call[1], isolationReason); w.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d", call[0], call[1], w.Code)
		}
	}
	if len(api.calls) != 0 {
		t.Fatalf("calls = %v", api.calls)
	}
}

func TestAdminDBIsolation_IsolateAndRestoreAreAuditedWithTheReasonAndWhatWasReadBack(t *testing.T) {
	api := &fakeIsolation{}
	audit := &isolationAudit{}
	router := isolationRouter(api, audit, features.NewStatic(features.DBIsolate))
	for _, action := range []string{"isolate", "restore"} {
		w := isolationCall(router, http.MethodPost, fmt.Sprintf("%s/%s/%s", isolationBase, isolationProject, action), isolationReason)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"serviceAddress":"203.0.113.20"`) {
			t.Fatalf("%s = %d %s", action, w.Code, w.Body.String())
		}
	}
	if len(audit.entries) != 2 {
		t.Fatalf("audit = %+v", audit.entries)
	}
	for i, action := range []string{"admin.db_isolate", "admin.db_restore"} {
		entry := audit.entries[i]
		if entry.Action != action || entry.UserID != "boss" || entry.Resource != "project" || entry.ResourceID != isolationProject || entry.ProjectID != isolationProject {
			t.Errorf("entry %d = %+v", i, entry)
		}
		if !strings.Contains(entry.Details, `reason="SYN flood on 30111"`) || !strings.Contains(entry.Details, "outcome=done") || !strings.Contains(entry.Details, "service=203.0.113.20") {
			t.Errorf("details %d = %q", i, entry.Details)
		}
	}
}

func TestAdminDBIsolation_AReasonIsRequiredAndNothingRunsWithout(t *testing.T) {
	api := &fakeIsolation{}
	audit := &isolationAudit{}
	router := isolationRouter(api, audit, features.NewStatic(features.DBIsolate))
	for _, body := range []string{"", "{}", `{"reason":"   "}`, `{"reason":"` + strings.Repeat("x", 501) + `"}`, "not json"} {
		if w := isolationCall(router, http.MethodPost, isolationBase+"/"+isolationProject+"/isolate", body); w.Code != http.StatusBadRequest {
			t.Errorf("body %.20q = %d", body, w.Code)
		}
	}
	if len(api.calls) != 0 || len(audit.entries) != 0 {
		t.Fatalf("calls %v audit %v", api.calls, audit.entries)
	}
}

func TestAdminDBIsolation_FailuresAreMappedAndAuditedWithoutInternals(t *testing.T) {
	cases := []struct {
		err      error
		code     int
		contains string
	}{
		{fmt.Errorf("%w: %w", service.ErrDBIsolationUnavailable, errors.New("no DNS token is configured")), http.StatusConflict, "no DNS token is configured"},
		{service.ErrDBIsolationNotPublic, http.StatusConflict, service.ErrDBIsolationNotPublic.Error()},
		{service.ErrDBIsolationNotServable, http.StatusConflict, "resume it first"},
		{fmt.Errorf("%w (proj)", service.ErrProjectOperationRunning), http.StatusConflict, ""},
		{service.ErrDBIsolationProjectNotFound, http.StatusNotFound, "project not found"},
		{fmt.Errorf("%w: proj-postgres-public answers on \"\"", service.ErrDBIsolationNotObserved), http.StatusServiceUnavailable, service.ErrDBIsolationNotObserved.Error()},
		{fmt.Errorf("%w: %w", service.ErrDBIsolationAddressInUse, errors.New("storage detail")), http.StatusConflict, "restore it first"},
		{errors.Join(fmt.Errorf("%w: put the DNS record back: 10.0.0.5", service.ErrDBIsolationPutBackFailed), service.ErrDBIsolationNotObserved), http.StatusInternalServerError, "retry restore"},
		{errors.New("dial tcp 10.0.0.5:6443: connection refused"), http.StatusInternalServerError, "isolation failed"},
	}
	for _, tc := range cases {
		audit := &isolationAudit{}
		router := isolationRouter(&fakeIsolation{err: tc.err}, audit, features.NewStatic(features.DBIsolate))
		w := isolationCall(router, http.MethodPost, isolationBase+"/"+isolationProject+"/isolate", isolationReason)
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.contains) {
			t.Errorf("%v = %d %s, want %d containing %q", tc.err, w.Code, w.Body.String(), tc.code, tc.contains)
		}
		if strings.Contains(w.Body.String(), "10.0.0.5") || strings.Contains(w.Body.String(), "proj-postgres-public") {
			t.Errorf("internals leaked: %s", w.Body.String())
		}
		if len(audit.entries) != 1 || !strings.Contains(audit.entries[0].Details, "outcome=failed") {
			t.Errorf("%v audit = %+v", tc.err, audit.entries)
		}
	}
}

func TestAdminDBIsolation_AProjectIdThatIsNotALabelIsRefusedBeforeAnythingRuns(t *testing.T) {
	api := &fakeIsolation{}
	audit := &isolationAudit{}
	router := isolationRouter(api, audit, features.NewStatic(features.DBIsolate))
	for _, id := range []string{"Proj_X", "-proj", "proj-", "a%0Ab", "..", strings.Repeat("a", 64)} {
		for _, action := range []string{"isolate", "restore"} {
			if w := isolationCall(router, http.MethodPost, isolationBase+"/"+id+"/"+action, isolationReason); w.Code != http.StatusBadRequest {
				t.Errorf("%s %q = %d", action, id, w.Code)
			}
		}
	}
	if len(api.calls) != 0 || len(audit.entries) != 0 {
		t.Fatalf("calls %v audit %v", api.calls, audit.entries)
	}
}
