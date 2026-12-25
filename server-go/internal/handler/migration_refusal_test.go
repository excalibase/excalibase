package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

func TestMigrationFailure_RefusalsAre409AndABadRequestIs400(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
	}{
		{fmt.Errorf("%w: V1", service.ErrMigrationApplied), http.StatusConflict},
		{fmt.Errorf("%w: V1", service.ErrMigrationDrift), http.StatusConflict},
		{service.ErrMigrationBusy, http.StatusConflict},
		{fmt.Errorf("%w: V1", service.ErrMigrationOutcomeUnknown), http.StatusConflict},
		{fmt.Errorf("%w: needs a version", service.ErrMigrationInvalid), http.StatusBadRequest},
		{fmt.Errorf("dial tcp 10.0.0.7:5432: refused"), http.StatusInternalServerError},
	} {
		w := httptest.NewRecorder()
		migrationFailure(w, tc.err)
		if w.Code != tc.code {
			t.Errorf("%v: got %d want %d", tc.err, w.Code, tc.code)
		}
	}
}

func TestMigrationApply_AnEmptyOrBrokenBodyIs400(t *testing.T) {
	router := chi.NewRouter()
	router.Route("/m", NewMigrationHandler(service.NewMigrationService(nil, nil, nil)).Routes)
	for _, body := range []string{`{"version":"V1"}`, `not json`} {
		if w := doRequest(router, "POST", "/m/", body); w.Code != http.StatusBadRequest {
			t.Errorf("%q: got %d", body, w.Code)
		}
	}
}

func TestMigrationPending_AListWithoutAVersionIs400(t *testing.T) {
	router := chi.NewRouter()
	router.Route("/m", NewMigrationHandler(service.NewMigrationService(nil, nil, nil)).Routes)
	w := doRequest(router, "POST", "/m/pending", `{"migrations":[{"sql":"select 1"}]}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "version") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

func TestMigrationFailure_AnUnrecordedMigrationIs500AndSaysSo(t *testing.T) {
	w := httptest.NewRecorder()
	migrationFailure(w, fmt.Errorf("%w: version \"V1\", checksum abc123; do not run it again", service.ErrMigrationNotRecorded))
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "applied but was not recorded") || !strings.Contains(w.Body.String(), "abc123") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

func TestMigrationFailure_AnUnrecordedMigrationKeepsItsChecksumAndWarningWithALongVersion(t *testing.T) {
	checksum := strings.Repeat("ab12", 16)
	w := httptest.NewRecorder()
	migrationFailure(w, service.NotRecordedError(strings.Repeat("v", 100), checksum))
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), checksum) || !strings.Contains(w.Body.String(), "do not run it again") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}
