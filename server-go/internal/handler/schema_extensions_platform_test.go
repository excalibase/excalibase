package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

// EXC-1083: vector and postgis are installed and removed by the platform; no
// other name ever reaches it.

type recordingExtensions struct {
	calls []string
	err   error
}

func (r *recordingExtensions) InstallPlatformExtension(_ context.Context, projectID, database, name string) error {
	r.calls = append(r.calls, "install "+projectID+" "+database+" "+name)
	return r.err
}

func (r *recordingExtensions) RemovePlatformExtension(_ context.Context, projectID, database, name string, cascade bool) error {
	cascaded := "plain"
	if cascade {
		cascaded = "cascade"
	}
	r.calls = append(r.calls, "remove "+projectID+" "+database+" "+name+" "+cascaded)
	return r.err
}

func extensionRouter(t *testing.T, platform platformExtensions) (chi.Router, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := NewSchemaHandler(&mockedPools{fakeProjectDB: &fakeProjectDB{}, app: db, owner: db}, time.Second)
	if platform != nil {
		h.SetPlatformExtensions(platform)
	}
	r := chi.NewRouter()
	r.Route("/{projectId}", h.RoutesInner)
	return r, mock
}

func extensionRequest(r chi.Router, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func expectDatabaseName(mock sqlmock.Sqlmock) {
	mock.ExpectQuery("current_database").WillReturnRows(sqlmock.NewRows([]string{"current_database"}).AddRow("appdb"))
}

func TestCreateExtensionSendsVectorThroughThePlatform(t *testing.T) {
	platform := &recordingExtensions{}
	router, mock := extensionRouter(t, platform)
	expectDatabaseName(mock)

	w := extensionRequest(router, http.MethodPost, "/proj-1/extensions", `{"name":"vector"}`)

	if w.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if want := []string{"install proj-1 appdb vector"}; !slices.Equal(platform.calls, want) {
		t.Errorf("calls %v, want %v", platform.calls, want)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestCreateExtensionRefusesANameOffTheListBeforeAnything(t *testing.T) {
	platform := &recordingExtensions{}
	router, mock := extensionRouter(t, platform)

	for _, name := range []string{"dblink", "documentdb", "pg_cron", "vector; DROP ROLE x"} {
		w := extensionRequest(router, http.MethodPost, "/proj-1/extensions", `{"name":"`+name+`"}`)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d: %s", name, w.Code, w.Body.String())
		}
	}
	if len(platform.calls) != 0 {
		t.Errorf("the platform path ran for a refused name: %v", platform.calls)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestCreatePlatformExtensionRefusesAnotherSchema(t *testing.T) {
	platform := &recordingExtensions{}
	router, _ := extensionRouter(t, platform)

	w := extensionRequest(router, http.MethodPost, "/proj-1/extensions", `{"name":"vector","schema":"public"}`)

	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "extensions schema") {
		t.Errorf("status %d: %s", w.Code, w.Body.String())
	}
	if len(platform.calls) != 0 {
		t.Errorf("calls %v", platform.calls)
	}
}

// The database search_path reaches new sessions only, so Studio's own pool is
// closed after an install, and only after one that happened.
func TestInstallingAPlatformExtensionClosesTheProjectPool(t *testing.T) {
	for name, c := range map[string]struct {
		err     error
		evicted []string
	}{"installed": {nil, []string{"proj-1"}}, "failed": {errors.New("exec: boom"), nil}} {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		pools := &mockedPools{fakeProjectDB: &fakeProjectDB{}, app: db, owner: db}
		h := NewSchemaHandler(pools, time.Second)
		h.SetPlatformExtensions(&recordingExtensions{err: c.err})
		router := chi.NewRouter()
		router.Route("/{projectId}", h.RoutesInner)
		expectDatabaseName(mock)

		extensionRequest(router, http.MethodPost, "/proj-1/extensions", `{"name":"vector","schema":"extensions"}`)

		if !slices.Equal(pools.evicted, c.evicted) {
			t.Errorf("%s: evicted %v, want %v", name, pools.evicted, c.evicted)
		}
	}
}

func TestDropExtensionSendsPostgisThroughThePlatform(t *testing.T) {
	platform := &recordingExtensions{}
	router, mock := extensionRouter(t, platform)
	expectDatabaseName(mock)

	w := extensionRequest(router, http.MethodDelete, "/proj-1/extensions/postgis?cascade=true", "")

	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if want := []string{"remove proj-1 appdb postgis cascade"}; !slices.Equal(platform.calls, want) {
		t.Errorf("calls %v, want %v", platform.calls, want)
	}
}

func TestDropExtensionLeavesOtherNamesToTheCustomerLogin(t *testing.T) {
	platform := &recordingExtensions{}
	router, mock := extensionRouter(t, platform)
	mock.MatchExpectationsInOrder(false)

	extensionRequest(router, http.MethodDelete, "/proj-1/extensions/citext", "")

	if len(platform.calls) != 0 {
		t.Errorf("calls %v", platform.calls)
	}
}

func TestPlatformExtensionFailures(t *testing.T) {
	cases := map[string]struct {
		err  error
		code int
		text string
	}{
		"in use": {service.ErrExtensionInUse, http.StatusConflict, "cascade"},
		"busy":   {service.ErrExtensionBusy, http.StatusConflict, "try again"},
		"taken":  {service.ErrExtensionSchemaTaken, http.StatusConflict, "rename or drop"},
		"other":  {errors.New("exec: boom"), http.StatusInternalServerError, ""},
	}
	for name, c := range cases {
		platform := &recordingExtensions{err: c.err}
		router, mock := extensionRouter(t, platform)
		expectDatabaseName(mock)
		w := extensionRequest(router, http.MethodDelete, "/proj-1/extensions/vector", "")
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.text) {
			t.Errorf("%s: status %d: %s", name, w.Code, w.Body.String())
		}
	}
}
