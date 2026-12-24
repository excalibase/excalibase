package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func postUpgradeBody(r http.Handler, projectID, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/provision/"+projectID+"/upgrade", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

// A body that is not a JSON object is a client mistake, not a no-op upgrade (EXC-1055).
func TestMinorUpgrade_MalformedOrWrongShapedBodyIs400(t *testing.T) {
	for _, body := range []string{`{"x":`, `null`, `[]`, `"a"`, `5`, `{} {}`, `{}x`} {
		r, store, mock := setupUpgradeHandler(t)
		seedUpgradableProject(t, store, mock, activeK8sProject("up-b", "16"))
		w := postUpgradeBody(r, "up-b", body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("body %q: status %d, body=%s", body, w.Code, w.Body.String())
			continue
		}
		if !strings.Contains(w.Body.String(), "JSON object") {
			t.Errorf("body %q: message %q does not say what is wanted", body, w.Body.String())
		}
	}
}

// Control: the bodies that are valid still upgrade (Studio sends none).
func TestMinorUpgrade_EmptyOrObjectBodyStillWorks(t *testing.T) {
	for _, body := range []string{``, `{}`, ` {} `, `{"x":1}`} {
		r, store, mock := setupUpgradeHandler(t)
		seedUpgradableProject(t, store, mock, activeK8sProject("up-c", "16"))
		if w := postUpgradeBody(r, "up-c", body); w.Code != http.StatusOK {
			t.Errorf("body %q: status %d, body=%s", body, w.Code, w.Body.String())
		}
	}
}

// The version is never taken from the request, so asking for one is refused rather than answered 200
// with the database still on the old one (EXC-1241).
func TestMinorUpgrade_ABodyThatAsksForAVersionIs400(t *testing.T) {
	for _, body := range []string{`{"version":"18"}`, `{"postgresVersion":17}`, `{"mysqlVersion":"8.4.10"}`, `{"targetVersion":""}`, `{"Version":"16"}`} {
		r, store, mock := setupUpgradeHandler(t)
		seedUpgradableProject(t, store, mock, activeK8sProject("up-v", "16"))
		w := postUpgradeBody(r, "up-v", body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "cannot be chosen") {
			t.Errorf("body %q: status %d, body=%s", body, w.Code, w.Body.String())
		}
	}
}

func TestMinorUpgrade_UnknownProjectStays404WithABadBody(t *testing.T) {
	r, _, _ := setupUpgradeHandler(t)
	if w := postUpgradeBody(r, "nope", `[]`); w.Code != http.StatusNotFound {
		t.Errorf("status %d", w.Code)
	}
}
