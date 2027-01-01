package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
)

func TestAppStoreReadFailuresAnswerTheGenericSentence(t *testing.T) {
	r, store := setupAppRouter(t)
	store.failWith = errLeaky
	target := "/api/projects/" + appTestProject + "/apps/app-one"
	for _, method := range []string{"GET", "PATCH"} {
		req := httptest.NewRequest(method, target+"/", strings.NewReader(`{"replicas":1}`))
		req.Header.Set("If-Match", "1")
		var rec *httptest.ResponseRecorder
		logs := captureLogs(t, func() {
			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, req)
		})
		assertGenericFailure(t, method, rec, logs)
	}
}

// The refusal writers answer an error they know the kind of, but not the words, with the generic sentence.
func TestKnownKindsOfAppFailureNeverCarryTheirCause(t *testing.T) {
	rollout := fmt.Errorf("%w: %v", k8s.ErrAppRollout, errLeaky)
	diskJob := fmt.Errorf("%w: %v", k8s.ErrAppDiskJob, errLeaky)
	cases := map[string]func(http.ResponseWriter){
		"canary":      func(w http.ResponseWriter) { writeCanaryError(w, "promote", rollout) },
		"deploy":      func(w http.ResponseWriter) { writeAppDeployRefusal(w, rollout) },
		"disk job":    func(w http.ResponseWriter) { writeAppDeployRefusal(w, diskJob) },
		"store error": func(w http.ResponseWriter) { (&AppHandler{}).writeStoreError(w, errLeaky) },
	}
	for name, write := range cases {
		var rec *httptest.ResponseRecorder
		logs := captureLogs(t, func() {
			rec = httptest.NewRecorder()
			write(rec)
		})
		if rec.Code != http.StatusServiceUnavailable && rec.Code != http.StatusInternalServerError {
			t.Fatalf("%s: status %d (%s)", name, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), domain.MsgTryAgain) || strings.Contains(rec.Body.String(), leakMarker) {
			t.Fatalf("%s: body %q", name, rec.Body.String())
		}
		if ref := rec.Header().Get(errorRefHeader); len(ref) != 8 || !strings.Contains(logs, ref) || !strings.Contains(logs, leakMarker) {
			t.Fatalf("%s: reference %q and cause must be in the log: %q", name, ref, logs)
		}
	}
}

func TestInstanceListThatCannotBeReadAnswersTheGenericSentence(t *testing.T) {
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}, findAllErr: errLeaky}
	h := NewProvisioningHandler(service.NewProvisioningService(store, provisioner.NewFactory(), nil), &adminOrgStore{})
	rec, logs := serveLogged(adminOnly(http.HandlerFunc(h.ListInstances)), "GET", "/api/provision", "")
	assertGenericFailure(t, "list instances", rec, logs)
}

func TestAFailedKeyRotationAnswersTheGenericSentence(t *testing.T) {
	var rec *httptest.ResponseRecorder
	logs := captureLogs(t, func() {
		rec = httptest.NewRecorder()
		(&AuthHandler{}).writeRotationFailure(rec, errLeaky)
	})
	assertGenericFailure(t, "unknown", rec, logs)
}

// A rotation that stopped half way says so in its own sentence, never in the wrapping's words.
func TestAnIncompleteKeyRotationSaysSoAloneWithoutTheWrapping(t *testing.T) {
	rec := httptest.NewRecorder()
	(&AuthHandler{}).writeRotationFailure(rec, fmt.Errorf("%w: %v", errRotationIncomplete, errLeaky))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), errRotationIncomplete.Error()) ||
		strings.Contains(rec.Body.String(), leakMarker) {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}
