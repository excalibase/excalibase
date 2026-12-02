package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/go-chi/chi/v5"
)

// EXC-730: a caller who cannot pass the JWT gate must get the same answer
// whether or not the function exists, or the public route becomes an oracle
// for function names. Existing, missing and internal-only all answer alike.

func existenceProbe(r *chi.Mux, fn, token string) (int, string) {
	req := httptest.NewRequest(http.MethodPost, "/functions/v1/"+audTestProject+"/"+fn, nil)
	if token != "" {
		req.Header.Set("Authorization", sharedBearerPrefix+token)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func TestPublicInvoke_AMissingFunctionAnswersAnUnauthenticatedCallerLikeAGatedOne(t *testing.T) {
	r, _, sign := newMarkerTestRouter(t)
	foreign := sign(map[string]interface{}{"projectId": "proj_other", "aud": []string{audTestPrefix + "proj_other"}})
	for name, token := range map[string]string{"no credential": "", "junk token": "not.a.jwt", "another project's token": foreign} {
		wantCode, wantBody := existenceProbe(r, "secure", token)
		if wantCode != http.StatusUnauthorized {
			t.Fatalf("%s: the gated function answered %d, want 401", name, wantCode)
		}
		gotCode, gotBody := existenceProbe(r, "no_such_function", token)
		if gotCode != wantCode || gotBody != wantBody {
			t.Errorf("%s: a missing function answered %d %q, a gated one %d %q", name, gotCode, gotBody, wantCode, wantBody)
		}
	}
}

func TestPublicInvoke_AMissingFunctionStillSaysNotFoundToTheProjectsOwnCaller(t *testing.T) {
	r, _, sign := newMarkerTestRouter(t)
	if code, _ := existenceProbe(r, "no_such_function", sign(nil)); code != http.StatusNotFound {
		t.Fatalf("a valid project token on a missing function: got %d, want 404", code)
	}
}

func TestPublicHttpInvoke_AMissingRouteAnswersAnUnauthenticatedCallerWith401(t *testing.T) {
	v, _ := setupVaultWithSigningKey(t)
	store := edgefn.NewFunctionStore(t.TempDir())
	h := NewFunctionHandler(store, edgefn.NewSecretsStore(v), nil,
		&inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{audTestProject: {ProjectID: audTestProject, OrgID: "default"}}}, nil, "")
	h.SetVault(v)
	r := chi.NewRouter()
	r.HandleFunc("/functions/v1/{projectId}/http/*", h.PublicHttpInvoke)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/functions/v1/"+audTestProject+"/http/no_such_route", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("an unknown http route for an anonymous caller: got %d %q, want 401", w.Code, w.Body.String())
	}
}
