package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/go-chi/chi/v5"
)

func TestAFunctionThatFailsWhileItsProjectIsPausedSaysSo(t *testing.T) {
	const crash = `{"error":"internal error"}`
	for name, c := range map[string]struct {
		status, fn, token string
		answer            edgefn.InvokeResponse
		code              int
		says              string
		paused            bool
	}{
		"signed in, paused, crash":       {"PAUSED", "secure", "own", edgefn.InvokeResponse{Status: 500, Body: crash}, 503, "", true},
		"Studio's own test call":         {"PAUSED", "studio", "", edgefn.InvokeResponse{Status: 500, Body: crash}, 503, "", true},
		"an open function, a stranger":   {"PAUSED", "open", "", edgefn.InvokeResponse{Status: 500, Body: crash}, 500, crash, false},
		"no token":                       {"PAUSED", "secure", "", edgefn.InvokeResponse{Status: 500, Body: crash}, 401, "", false},
		"running project, crash":         {"ACTIVE", "secure", "own", edgefn.InvokeResponse{Status: 500, Body: crash}, 500, crash, false},
		"paused, needs no database":      {"PAUSED", "secure", "own", edgefn.InvokeResponse{Status: 200, Body: `{"ok":1}`}, 200, `{"ok":1}`, false},
		"paused, the function's own 500": {"PAUSED", "secure", "own", edgefn.InvokeResponse{Status: 500, Body: `{"error":"mine"}`}, 500, `{"error":"mine"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			r, req := pausedProjectCall(t, c.status, c.fn, c.token, c.answer)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			body := w.Body.String()
			if w.Code != c.code || (c.says != "" && body != c.says) || strings.Contains(body, "paused") != c.paused {
				t.Errorf("%d %s", w.Code, body)
			}
		})
	}
}

// pausedProjectCall is a call of a function whose project has this status and whose runtime gives this answer.
func pausedProjectCall(t *testing.T, status, fn, token string, answer edgefn.InvokeResponse) (http.Handler, *http.Request) {
	t.Helper()
	rt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(answer) }))
	t.Cleanup(rt.Close)
	v, priv := setupVaultWithSigningKey(t)
	store := edgefn.NewFunctionStore(t.TempDir())
	h := NewFunctionHandler(store, edgefn.NewSecretsStore(v), edgefn.NewRuntimeClient(rt.URL, ""),
		&inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{audTestProject: {ProjectID: audTestProject, OrgID: "default", Status: status}}}, nil, "")
	h.SetVault(v)
	open := false
	for id, verify := range map[string]*bool{"secure": nil, "open": &open} {
		if err := store.Save(&edgefn.Function{ProjectID: audTestProject, ID: id, Name: id, Active: true, VerifyJwt: verify, Files: []edgefn.File{{Path: testIndexTS, Content: testDefaultHandler}}}); err != nil {
			t.Fatal(err)
		}
	}
	r := chi.NewRouter()
	r.HandleFunc(testPublicInvokeRoute, h.PublicInvoke)
	r.Post("/studio/{projectId}/{fnId}", h.Invoke)
	url := "/functions/v1/" + audTestProject + "/" + fn
	if fn == "studio" {
		url = "/studio/" + audTestProject + "/secure"
	}
	req := httptest.NewRequest("POST", url, nil)
	if token == "own" {
		claims := baseAudClaims()
		claims["aud"] = []string{audTestCorrect}
		req.Header.Set("Authorization", sharedBearerPrefix+signES256(t, priv, claims))
	}
	return r, req
}

// A project that cannot be read leaves the function's own answer: nothing is claimed that is not known.
func TestAFunctionCrashIsLeftAloneWhenTheProjectCannotBeRead(t *testing.T) {
	h := &FunctionHandler{instanceStore: &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}}}
	w := httptest.NewRecorder()
	if h.writePausedCrash(w, audTestProject, authVerified, &edgefn.InvokeResponse{Status: 500, Body: `{"error":"internal error"}`}) || w.Body.Len() != 0 {
		t.Errorf("answered %d %s", w.Code, w.Body)
	}
}
