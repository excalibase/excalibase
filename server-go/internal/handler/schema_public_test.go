package handler

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1077: the step that puts a dropped public schema back never blocks the
// request it runs before, and never shows a database error to the caller.

const nextAnswer = "next ran"

type mockedPools struct {
	*fakeProjectDB
	app, owner       *sql.DB
	appErr, ownerErr error
	ownerOpened      int
	appOpened        int
}

func (m *mockedPools) Open(context.Context, string) (*sql.DB, error) {
	m.appOpened++
	return m.app, m.appErr
}
func (m *mockedPools) OpenOwner(context.Context, string) (*sql.DB, error) {
	m.ownerOpened++
	return m.owner, m.ownerErr
}

type publicStep struct {
	pools   *mockedPools
	appMock sqlmock.Sqlmock
	ownMock sqlmock.Sqlmock
	handler *SchemaHandler
	logged  *bytes.Buffer
}

func newPublicStep(t *testing.T) *publicStep {
	t.Helper()
	app, appMock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	owner, ownMock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close(); owner.Close() })
	pools := &mockedPools{fakeProjectDB: &fakeProjectDB{}, app: app, owner: owner}
	logged := &bytes.Buffer{}
	log.SetOutput(logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &publicStep{pools: pools, appMock: appMock, ownMock: ownMock, handler: NewSchemaHandler(pools, time.Second), logged: logged}
}

// serve runs the middleware in front of a handler that answers 200.
func (s *publicStep) serve(method, projectID string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	r.Route("/{projectId}", func(r chi.Router) {
		r.Use(s.handler.RestorePublicSchema)
		r.HandleFunc("/x", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(nextAnswer)) })
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, "/"+projectID+"/x", nil))
	return w
}

func (s *publicStep) state(gone, unshared bool) {
	s.appMock.ExpectQuery(pgroles.PublicSchemaStateSQL).WillReturnRows(sqlmock.NewRows([]string{"gone", "unshared"}).AddRow(gone, unshared))
}

// requestStillRuns pins that a failed step is logged and invisible to the caller.
func (s *publicStep) requestStillRuns(t *testing.T, w *httptest.ResponseRecorder, wantLog string) {
	t.Helper()
	if w.Code != http.StatusOK || w.Body.String() != nextAnswer {
		t.Fatalf("the request did not run after a failed step: %d %q", w.Code, w.Body.String())
	}
	if !strings.Contains(s.logged.String(), wantLog) {
		t.Errorf("the failure was not logged (%q): %q", wantLog, s.logged.String())
	}
	if strings.Contains(w.Body.String(), "restore") || strings.Contains(w.Body.String(), "public") {
		t.Errorf("the answer names the step: %q", w.Body.String())
	}
	if err := s.appMock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
	if err := s.ownMock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestRestorePublicSchema_ReadRequestsTouchNoDatabase(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		s := newPublicStep(t)
		s.requestStillRuns(t, s.serve(method, "proj-1"), "")
		if s.pools.appOpened != 0 || s.pools.ownerOpened != 0 {
			t.Errorf("%s opened a database", method)
		}
	}
}

func TestRestorePublicSchema_AnInvalidProjectIDOpensNothing(t *testing.T) {
	s := newPublicStep(t)
	w := s.serve(http.MethodPost, "bad%20id")
	if s.pools.appOpened != 0 || s.pools.ownerOpened != 0 {
		t.Errorf("a database was opened for an invalid id")
	}
	s.requestStillRuns(t, w, "")
}

func TestRestorePublicSchema_AMySQLProjectIsLeftAlone(t *testing.T) {
	s := newPublicStep(t)
	instances := fakestore.NewInstances()
	if err := instances.Create(&domain.DatabaseInstance{ProjectID: "proj-my", Status: string(domain.StatusActive), DBType: domain.MySQL}); err != nil {
		t.Fatal(err)
	}
	s.handler.SetInstanceStore(instances)
	w := s.serve(http.MethodPost, "proj-my")
	if s.pools.appOpened != 0 || s.pools.ownerOpened != 0 {
		t.Errorf("a MySQL project was opened as Postgres")
	}
	s.requestStillRuns(t, w, "")
}

func TestRestorePublicSchema_FailuresAreLoggedAndNeverBlockTheRequest(t *testing.T) {
	boom := errors.New("pq: password authentication failed for user excalibase_app at 10.0.0.7")
	cases := map[string]func(s *publicStep){
		"the platform pool will not open": func(s *publicStep) { s.pools.appErr = boom },
		"reading the schema state fails": func(s *publicStep) {
			s.appMock.ExpectQuery(pgroles.PublicSchemaStateSQL).WillReturnError(boom)
		},
		"the owner pool will not open": func(s *publicStep) {
			s.state(true, true)
			s.pools.ownerErr = boom
		},
		"creating the schema fails": func(s *publicStep) {
			s.state(true, true)
			s.ownMock.ExpectExec(pgroles.CreatePublicSchemaSQL).WillReturnError(boom)
		},
		"sharing the schema fails": func(s *publicStep) {
			s.state(false, true)
			s.appMock.ExpectExec(pgroles.SharePublicSchemaSQL).WillReturnError(boom)
		},
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			s := newPublicStep(t)
			arrange(s)
			w := s.serve(http.MethodPost, "proj-1")
			s.requestStillRuns(t, w, "restore the public schema of \"proj-1\"")
			if strings.Contains(w.Body.String(), "10.0.0.7") || strings.Contains(w.Body.String(), "excalibase_app") {
				t.Errorf("an internal name reached the caller: %q", w.Body.String())
			}
		})
	}
}

func TestRestorePublicSchema_ADroppedSchemaIsCreatedByTheOwnerThenShared(t *testing.T) {
	s := newPublicStep(t)
	s.state(true, true)
	s.ownMock.ExpectExec(pgroles.CreatePublicSchemaSQL).WillReturnResult(sqlmock.NewResult(0, 0))
	s.appMock.ExpectExec(pgroles.SharePublicSchemaSQL).WillReturnResult(sqlmock.NewResult(0, 0))
	s.requestStillRuns(t, s.serve(http.MethodPost, "proj-1"), "")
	if s.pools.ownerOpened != 1 {
		t.Errorf("owner opened %d times", s.pools.ownerOpened)
	}
}

func TestRestorePublicSchema_AHealthySchemaRunsNothing(t *testing.T) {
	s := newPublicStep(t)
	s.state(false, false)
	s.requestStillRuns(t, s.serve(http.MethodPost, "proj-1"), "")
	if s.pools.ownerOpened != 0 {
		t.Errorf("the owner login was used for a healthy schema")
	}
}
