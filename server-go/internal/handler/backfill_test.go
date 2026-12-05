package handler

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/backfill"
)

const backfillPath = "/api/schema/proj-pg/backfills"

// memBackfills keeps jobs by project, as the platform store does.
type memBackfills struct {
	mu   sync.Mutex
	jobs map[string]backfill.Job
}

func (m *memBackfills) Create(_ context.Context, job backfill.Job) (backfill.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.jobs == nil {
		m.jobs = map[string]backfill.Job{}
	}
	job.ID = "bf-1"
	job.Progress.Status = backfill.StatusRunning
	m.jobs[job.ID] = job
	return job, nil
}

func (m *memBackfills) Get(_ context.Context, projectID, id string) (backfill.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if job, ok := m.jobs[id]; ok && job.ProjectID == projectID {
		return job, nil
	}
	return backfill.Job{}, backfill.ErrJobNotFound
}

func (m *memBackfills) List(_ context.Context, projectID string) ([]backfill.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []backfill.Job
	for _, job := range m.jobs {
		if job.ProjectID == projectID {
			out = append(out, job)
		}
	}
	return out, nil
}

func (m *memBackfills) Save(context.Context, string, int64, backfill.Progress) error { return nil }
func (m *memBackfills) RequestStop(ctx context.Context, projectID, id string) error {
	_, err := m.Get(ctx, projectID, id)
	return err
}
func (m *memBackfills) StopRequested(context.Context, string) (bool, error) { return true, nil }
func (m *memBackfills) Reopen(ctx context.Context, projectID, id string) (backfill.Job, error) {
	job, err := m.Get(ctx, projectID, id)
	if err != nil {
		return job, err
	}
	return job, backfill.ErrNotResumable
}
func (m *memBackfills) RequestStopProject(context.Context, string) error { return nil }
func (m *memBackfills) ClaimStale(context.Context, time.Duration) ([]backfill.Job, error) {
	return nil, nil
}

// idleTarget never reaches a database: a started job ends at once.
type idleTarget struct{}

func (idleTarget) KeyRange(context.Context) (string, string, bool, error) { return "", "", false, nil }
func (idleTarget) NextBound(context.Context, string, bool, string) (string, bool, error) {
	return "", false, nil
}
func (idleTarget) Apply(context.Context, string, bool, string) (int64, error) { return 0, nil }
func (idleTarget) IsLockTimeout(error) bool                                   { return false }

// backfillPools hands out one Postgres database.
type backfillPools struct {
	fakeProjectDB
	db *sql.DB
}

func (p *backfillPools) Open(context.Context, string) (*sql.DB, error) { return p.db, nil }

func backfillPost(router http.Handler, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	return w
}

func backfillRouter(t *testing.T, pools projectPools, jobs *memBackfills) http.Handler {
	t.Helper()
	schemaHandler := NewSchemaHandler(pools, time.Second)
	h := NewBackfillHandler(schemaHandler, jobs, time.Second)
	manager := backfill.NewManager(context.Background(), jobs, func(backfill.Job) backfill.Target { return idleTarget{} },
		backfill.Options{Sleep: func(context.Context, time.Duration) bool { return true }}, 1)
	h.UseManager(manager)
	r := chi.NewRouter()
	r.Route("/api/schema/{projectId}", func(r chi.Router) {
		r.Get("/backfills", h.List)
		r.Get("/backfills/{jobId}", h.Get)
		r.Post("/backfills", h.Start)
		r.Post("/backfills/{jobId}/stop", h.Stop)
		r.Post("/backfills/{jobId}/continue", h.Resume)
	})
	return r
}

func expectKey(mock sqlmock.Sqlmock, columns ...[]any) {
	rows := sqlmock.NewRows([]string{"c", "t", "n", "d", "o", "l", "p", "s", "e", "pk", "u"})
	for _, column := range columns {
		values := make([]driver.Value, len(column))
		for at, value := range column {
			values[at] = value
		}
		rows.AddRow(values...)
	}
	mock.ExpectQuery(`FROM information_schema.columns`).WithArgs("public", "orders").WillReturnRows(rows)
}

func pkColumn(name, dataType string) []any {
	return []any{name, dataType, "NO", nil, 1, nil, nil, nil, "", true, false}
}

func startBody(sqlText string) string {
	body, _ := json.Marshal(map[string]any{"sql": sqlText, "batchSize": 500})
	return string(body)
}

func TestBackfillStartRunsAnUpdateOverATableWithAKey(t *testing.T) {
	db, mock, _ := sqlmock.New()
	defer db.Close()
	expectKey(mock, pkColumn("id", "bigint"))
	jobs := &memBackfills{}
	w := backfillPost(backfillRouter(t, &backfillPools{db: db}, jobs), backfillPath, startBody("UPDATE orders SET total = 0 WHERE total IS NULL"))
	if w.Code != http.StatusAccepted {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var view BackfillView
	_ = json.NewDecoder(w.Body).Decode(&view)
	job := jobs.jobs["bf-1"]
	if view.Table != "orders" || view.BatchSize != 500 || job.Plan.Key != "id" || job.Plan.Statement.Schema != "public" || job.ProjectID != "proj-pg" {
		t.Fatalf("view %+v job %+v", view, job.Plan)
	}
}

func TestBackfillStartRefusesWhatCannotRunInBatches(t *testing.T) {
	cases := map[string]struct {
		sql     string
		columns [][]any
		want    string
	}{
		"not an update":  {"DELETE FROM orders", nil, "UPDATE"},
		"two statements": {"UPDATE orders SET a = 1; UPDATE orders SET a = 2", nil, "';'"},
		"no key":         {"UPDATE orders SET a = 1", [][]any{{"a", "integer", "YES", nil, 1, nil, nil, nil, "", false, false}}, "primary key"},
		"composite key":  {"UPDATE orders SET a = 1", [][]any{pkColumn("id", "bigint"), pkColumn("org", "bigint")}, "single-column"},
		"text key":       {"UPDATE orders SET a = 1", [][]any{pkColumn("code", "text")}, "integer and uuid"},
		"sets the key":   {"UPDATE orders SET id = 1", [][]any{pkColumn("id", "bigint")}, "key column"},
		"missing table":  {"UPDATE orders SET a = 1", nil, "not found"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			db, mock, _ := sqlmock.New()
			defer db.Close()
			if !strings.Contains(tc.sql, ";") && !strings.HasPrefix(tc.sql, "DELETE") {
				expectKey(mock, tc.columns...)
			}
			jobs := &memBackfills{}
			w := backfillPost(backfillRouter(t, &backfillPools{db: db}, jobs), backfillPath, startBody(tc.sql))
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.want) || len(jobs.jobs) != 0 {
				t.Fatalf("%d %s (jobs %d)", w.Code, w.Body.String(), len(jobs.jobs))
			}
		})
	}
}

func TestBackfillStartChecksTheLimits(t *testing.T) {
	router := backfillRouter(t, &fakeProjectDB{}, &memBackfills{})
	for _, body := range []string{`{"sql":"UPDATE orders SET a = 1","batchSize":0,"pauseMs":-1}`, `{"sql":"UPDATE orders SET a = 1","batchSize":1000000}`, `{"sql":""}`, `{`} {
		if w := backfillPost(router, backfillPath, body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", body, w.Code)
		}
	}
}

// A job is reached only through its own project.
func TestBackfillJobsAreScopedToTheirProject(t *testing.T) {
	jobs := &memBackfills{jobs: map[string]backfill.Job{"bf-9": {ID: "bf-9", ProjectID: "proj-other", Statement: "UPDATE secret SET a = 1"}}}
	router := backfillRouter(t, &fakeProjectDB{}, jobs)
	for _, request := range []struct{ method, path string }{
		{http.MethodGet, backfillPath + "/bf-9"}, {http.MethodPost, backfillPath + "/bf-9/stop"}, {http.MethodPost, backfillPath + "/bf-9/continue"},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(request.method, request.path, nil))
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "secret") {
			t.Errorf("%s %s: %d %s", request.method, request.path, w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, backfillPath, nil))
	if strings.Contains(w.Body.String(), "bf-9") {
		t.Fatalf("listed another project's job: %s", w.Body.String())
	}
}

func TestBackfillResumeAndConflictAnswers(t *testing.T) {
	jobs := &memBackfills{jobs: map[string]backfill.Job{"bf-2": {ID: "bf-2", ProjectID: "proj-pg"}}}
	w := backfillPost(backfillRouter(t, &fakeProjectDB{}, jobs), backfillPath+"/bf-2/continue", "")
	if w.Code != http.StatusConflict {
		t.Fatalf("a job that is not stopped cannot be continued: %d %s", w.Code, w.Body.String())
	}
}

func TestBackfillViewShowsProgressOnlyForIntegerKeys(t *testing.T) {
	half := backfill.Job{Progress: backfill.Progress{First: "1", End: "100", Last: "50", HasLast: true}}
	if view := backfillViewOf(half); view.Progress == nil || *view.Progress != 0.5 {
		t.Fatalf("%+v", view.Progress)
	}
	if view := backfillViewOf(backfill.Job{Progress: backfill.Progress{First: "a", End: "z"}}); view.Progress != nil {
		t.Fatal("a uuid range has no fraction")
	}
	done := backfill.Job{Progress: backfill.Progress{Status: backfill.StatusDone, First: "1", End: "100", Last: "100", HasLast: true}}
	if view := backfillViewOf(done); view.Progress == nil || *view.Progress != 1 {
		t.Fatal("done is complete")
	}
}
