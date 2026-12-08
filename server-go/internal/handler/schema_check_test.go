package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-chi/chi/v5"
	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/schema"
)

const (
	checkQueryPath = "/api/schema/proj-pg/query"
	checkPath      = "/api/schema/proj-pg/check"
	checkDDLPath   = "/api/schema/proj-pg/ddl"
	lockyIndex     = "CREATE INDEX orders_idx ON orders (a)"
	safeIndex      = "CREATE INDEX CONCURRENTLY orders_idx ON orders (a)"
)

// livePools hands out one Postgres database.
type livePools struct {
	fakeProjectDB
	db *sql.DB
}

func (p *livePools) Open(_ context.Context, projectID string) (*sql.DB, error) {
	p.opened = append(p.opened, projectID)
	return p.db, nil
}

func checkRouter(pools projectPools) http.Handler {
	h := NewSchemaHandler(pools, time.Second)
	r := chi.NewRouter()
	r.Route("/api/schema", h.Routes)
	return r
}

func postToSchema(router http.Handler, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	return w
}

// EXC-933: a caller can ask what a statement would lock or break without running it.
func TestSchemaHandler_CheckReadsTheStatementWithoutRunningIt(t *testing.T) {
	pools := &fakeProjectDB{}
	w := postToSchema(checkRouter(pools), checkPath, `{"query":"`+lockyIndex+`"}`)

	var result schema.QueryResult
	if err := json.NewDecoder(w.Body).Decode(&result); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %v", w.Code, err)
	}
	if len(result.Advice) != 1 || result.Advice[0].Code != "index_locks_writes" || result.SafeQuery != safeIndex {
		t.Fatalf("got %+v", result)
	}
	if len(pools.opened) != 0 || result.Command != "" {
		t.Errorf("a check opened the database or ran something: %v %+v", pools.opened, result)
	}
}

func TestSchemaHandler_CheckReadsMySQLAsMySQL(t *testing.T) {
	pools := &fakeProjectDB{}
	w := postToSchema(mysqlSchemaRouter(t, pools), "/api/schema/proj-my/check", `{"query":"ALTER TABLE orders ADD COLUMN note text"}`)

	var result schema.QueryResult
	_ = json.NewDecoder(w.Body).Decode(&result)
	if len(result.Advice) != 1 || result.Advice[0].Code != "mysql_algorithm_unnamed" ||
		result.SafeQuery != "ALTER TABLE orders ADD COLUMN note text, ALGORITHM=INSTANT" {
		t.Fatalf("got %d %+v", w.Code, result)
	}
	if len(pools.mysqlOpened) != 0 {
		t.Errorf("a check opened the database: %v", pools.mysqlOpened)
	}
}

func TestSchemaHandler_CheckOfASafeStatementSaysNothing(t *testing.T) {
	w := postToSchema(checkRouter(&fakeProjectDB{}), checkPath, `{"query":"SELECT 1"}`)
	var result schema.QueryResult
	_ = json.NewDecoder(w.Body).Decode(&result)
	if len(result.Advice) != 0 || result.SafeQuery != "" {
		t.Errorf("got %+v", result)
	}
}

// EXC-933: a check of a project that does not exist fails as a run would,
// instead of reading the SQL as Postgres.
func TestSchemaHandler_CheckRefusesAnUnknownProject(t *testing.T) {
	pools := &fakeProjectDB{}
	w := postToSchema(mysqlSchemaRouter(t, pools), "/api/schema/proj-gone/check", `{"query":"`+lockyIndex+`"}`)
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "index_locks_writes") {
		t.Errorf("got %d %s", w.Code, w.Body.String())
	}
}

func TestSchemaHandler_CheckRefusesAnInvalidProjectID(t *testing.T) {
	w := postToSchema(checkRouter(&fakeProjectDB{}), "/api/schema/bad%20id/check", `{"query":"`+lockyIndex+`"}`)
	if w.Code == http.StatusOK || strings.Contains(w.Body.String(), "index_locks_writes") {
		t.Errorf("got %d %s", w.Code, w.Body.String())
	}
}

func TestSchemaHandler_CheckNeedsAQuery(t *testing.T) {
	for _, body := range []string{`{}`, `not json`} {
		if w := postToSchema(checkRouter(&fakeProjectDB{}), checkPath, body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d", body, w.Code)
		}
	}
}

// The original still runs, and its answer carries the advice for callers
// (API, MCP) that cannot be asked first.
func TestSchemaHandler_QueryRunsTheOriginalAndCarriesTheAdvice(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// The schema is read for the API advice before the statement runs.
	expectShopSchema(mock)
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL statement_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`DROP COLUMN`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()

	w := postToSchema(checkRouter(&livePools{db: db}), checkQueryPath, `{"query":"ALTER TABLE orders DROP COLUMN note"}`)

	var result schema.QueryResult
	_ = json.NewDecoder(w.Body).Decode(&result)
	if result.Error != "" || result.Command != "EXEC" {
		t.Fatalf("the original did not run: %+v", result)
	}
	if len(result.Advice) != 2 || result.Advice[0].Code != "breaks_the_application" || result.Advice[1].Code != "api_column_dropped" {
		t.Errorf("advice: %+v", result.Advice)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaHandler_DDLCarriesTheAdviceToo(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectExec(`SET lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`CREATE INDEX`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`RESET lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))

	w := postToSchema(checkRouter(&livePools{db: db}), checkDDLPath, `{"sql":"`+lockyIndex+`"}`)

	var result schema.DDLResult
	_ = json.NewDecoder(w.Body).Decode(&result)
	if !result.Success || len(result.Advice) != 1 || result.SafeSQL != safeIndex {
		t.Fatalf("got %+v", result)
	}
}

// A check reads ?schema= like every other schema route, so a bad one is refused.
func TestSchemaHandler_CheckRefusesAnInvalidSchemaParam(t *testing.T) {
	w := postToSchema(checkRouter(&fakeProjectDB{}), checkPath+"?schema=bad%20name", `{"query":"`+lockyIndex+`"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

// EXC-973: a bulk UPDATE carries the backfill helper's prefilled request only while that helper is on.
func TestSchemaHandler_CheckOffersTheBackfillOnlyWhileItIsOn(t *testing.T) {
	const update = "UPDATE orders SET note = 'x' WHERE note IS NULL"
	check := func(on func() bool) schema.QueryResult {
		h := NewSchemaHandler(&fakeProjectDB{}, time.Second)
		if on != nil {
			h.OfferBackfill(on)
		}
		r := chi.NewRouter()
		r.Route("/api/schema", h.Routes)
		w := postToSchema(r, checkPath, `{"query":"`+update+`"}`)
		var result schema.QueryResult
		if err := json.NewDecoder(w.Body).Decode(&result); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%d %v", w.Code, err)
		}
		return result
	}
	if got := check(func() bool { return true }); len(got.Advice) != 1 || got.Advice[0].Backfill == nil || got.Advice[0].Backfill.SQL != update {
		t.Errorf("flag on: %+v", got.Advice)
	}
	for name, on := range map[string]func() bool{"never wired": nil, "flag off": func() bool { return false }} {
		if got := check(on); len(got.Advice) != 1 || got.Advice[0].Backfill != nil {
			t.Errorf("%s: %+v", name, got.Advice)
		}
	}
}

// EXC-973: the answer to a query that ran carries the plain warning; the backfill offer is for one the database server
// refused (a lock timeout, say). A lost connection may have landed: no offer.
func TestSchemaHandler_QueryOffersTheBackfillOnlyWhenTheServerRefusedTheStatement(t *testing.T) {
	const update = "UPDATE orders SET note = 'x' WHERE note IS NULL"
	run := func(execErr error) schema.QueryResult {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		mock.ExpectBegin()
		mock.ExpectExec(`SET LOCAL statement_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
		if execErr != nil {
			mock.ExpectExec(`UPDATE orders`).WillReturnError(execErr)
			mock.ExpectRollback()
		} else {
			mock.ExpectExec(`UPDATE orders`).WillReturnResult(sqlmock.NewResult(0, 3))
			mock.ExpectCommit()
		}
		h := NewSchemaHandler(&livePools{db: db}, time.Second)
		h.OfferBackfill(func() bool { return true })
		r := chi.NewRouter()
		r.Route("/api/schema", h.Routes)
		w := postToSchema(r, checkQueryPath, `{"query":"`+update+`"}`)
		var result schema.QueryResult
		if err := json.NewDecoder(w.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if got := run(nil); got.Error != "" || len(got.Advice) != 1 || got.Advice[0].Backfill != nil || got.SafeQuery != "" {
		t.Errorf("after a success: %+v", got)
	}
	// A lock timeout is retried by the lock policy and ends the same way; a statement timeout is the plain case here.
	statementTimeout := &pq.Error{Code: "57014", Message: "canceling statement due to statement timeout"}
	if got := run(statementTimeout); got.Error == "" || len(got.Advice) != 1 || got.Advice[0].Backfill == nil {
		t.Errorf("after a statement timeout: %+v", got)
	}
	if got := run(io.ErrUnexpectedEOF); got.Error == "" || len(got.Advice) != 1 || got.Advice[0].Backfill != nil {
		t.Errorf("after a lost connection: %+v", got)
	}
}
