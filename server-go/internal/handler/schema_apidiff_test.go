package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/migrationcheck"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func expectShopSchema(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(`FROM information_schema.tables`).WithArgs("public").
		WillReturnRows(sqlmock.NewRows([]string{"name", "schema", "type"}).AddRow("orders", "public", "BASE TABLE"))
	mock.ExpectQuery(`pg_constraint`).WithArgs("public").
		WillReturnRows(sqlmock.NewRows([]string{"c", "st", "sc", "tt", "tc", "od", "ou"}))
	mock.ExpectQuery(`FROM information_schema.columns`).WithArgs("public", "orders").
		WillReturnRows(sqlmock.NewRows([]string{"c", "t", "n", "d", "o", "l", "p", "s", "e", "pk", "u"}).
			AddRow("id", "integer", "NO", nil, 1, nil, nil, nil, "", true, false).
			AddRow("note", "text", "YES", nil, 2, nil, nil, nil, "", false, false).
			AddRow("total", "integer", "YES", nil, 3, nil, nil, nil, "", false, false))
	mock.ExpectQuery(`pg_enum`).WithArgs("public").
		WillReturnRows(sqlmock.NewRows([]string{"schema", "type", "labels", "table", "column"}))
}

func apiAdvice(t *testing.T, body string) []migrationcheck.Finding {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	expectShopSchema(mock)
	w := postToSchema(checkRouter(&livePools{db: db}), checkPath, body)
	var result schema.QueryResult
	if err := json.NewDecoder(w.Body).Decode(&result); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %v", w.Code, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	var api []migrationcheck.Finding
	for _, finding := range result.Advice {
		if strings.HasPrefix(finding.Code, "api_") {
			api = append(api, finding)
		}
	}
	return api
}

// EXC-936: each API finding names its statement, so two of a kind stay apart.
func TestSchemaHandler_APIFindingsNameTheirStatement(t *testing.T) {
	api := apiAdvice(t, `{"query":"SELECT 1; ALTER TABLE orders DROP COLUMN note, DROP COLUMN total; DROP TYPE mood"}`)
	for _, finding := range api {
		if finding.Code == "api_column_dropped" && finding.Statement != 2 {
			t.Fatalf("%+v", finding)
		}
	}
	last := api[len(api)-1]
	if len(api) != 3 || last.Code != "api_unchecked" || last.Statement != 3 {
		t.Fatalf("%+v", api)
	}
	if !strings.Contains(api[0].REST[0], "/proj-pg/api/v1/orders") {
		t.Fatalf("REST path without the project: %v", api[0].REST)
	}
}

// EXC-936: a check says which GraphQL fields and REST endpoints a change breaks, before it runs.
func TestSchemaHandler_CheckNamesTheAPIAChangeBreaks(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	expectShopSchema(mock)

	w := postToSchema(checkRouter(&livePools{db: db}), checkPath, `{"query":"ALTER TABLE orders DROP COLUMN note"}`)
	var result schema.QueryResult
	if err := json.NewDecoder(w.Body).Decode(&result); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %v", w.Code, err)
	}
	var api *migrationcheck.Finding
	for i := range result.Advice {
		if result.Advice[i].Code == "api_column_dropped" {
			api = &result.Advice[i]
		}
	}
	if api == nil || api.Severity != "breaking" || len(api.GraphQL) == 0 || len(api.REST) == 0 {
		t.Fatalf("got %+v", result.Advice)
	}
	if result.Command != "" || result.Error != "" {
		t.Fatalf("a check ran the statement: %+v", result)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaHandler_CheckSaysSoWhenTheSchemaCannotBeRead(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`FROM information_schema.tables`).WillReturnError(http.ErrServerClosed)

	w := postToSchema(checkRouter(&livePools{db: db}), checkPath, `{"query":"DROP TABLE orders"}`)
	var result schema.QueryResult
	_ = json.NewDecoder(w.Body).Decode(&result)
	last := result.Advice[len(result.Advice)-1]
	if w.Code != http.StatusOK || last.Code != "api_unavailable" {
		t.Fatalf("%d %+v", w.Code, result.Advice)
	}
}

func TestSchemaHandler_CheckReportsStatementsItCannotRead(t *testing.T) {
	w := postToSchema(checkRouter(&fakeProjectDB{}), checkPath, `{"query":"ALTER TABLE orders SET SCHEMA archive"}`)
	var result schema.QueryResult
	_ = json.NewDecoder(w.Body).Decode(&result)
	last := result.Advice[len(result.Advice)-1]
	if last.Code != "api_unchecked" || last.Severity != "note" {
		t.Fatalf("%+v", result.Advice)
	}
}

// A MySQL project's statements are read in its own database, so `db.table`
// is ours and `other.table` is not; a project with no database name on record
// reads no qualified name as its own.
func TestSchemaHandler_MySQLDialectKnowsTheProjectsDatabase(t *testing.T) {
	instances := fakestore.NewInstances()
	for _, inst := range []*domain.DatabaseInstance{
		{ProjectID: "proj-shop", Status: string(domain.StatusActive), DBType: domain.MySQL, DatabaseName: "shop"},
		{ProjectID: "proj-bare", Status: string(domain.StatusActive), DBType: domain.MySQL},
	} {
		if err := instances.Create(inst); err != nil {
			t.Fatal(err)
		}
	}
	h := NewSchemaHandler(&fakeProjectDB{}, time.Second)
	h.SetInstanceStore(instances)
	if got := h.mysqlDialect("proj-shop"); got.Schema != "shop" || !got.MySQL {
		t.Errorf("got %+v", got)
	}
	if got := h.mysqlDialect("proj-bare"); got.Schema != "" || !got.MySQL {
		t.Errorf("got %+v", got)
	}
	if got := h.mysqlDialect("proj-unknown"); got.Schema != "" || !got.MySQL {
		t.Errorf("got %+v", got)
	}
}

// The check route reads a MySQL project's SQL in its own database: a table of
// another database is not ours and is not reported as unchecked, while a
// project with no database on record cannot tell and says so.
func TestSchemaHandler_CheckReadsQualifiedMySQLNamesInTheProjectsDatabase(t *testing.T) {
	const dropOther = `{"query":"DROP TABLE other.orders"}`
	unchecked := func(router http.Handler) bool {
		w := postToSchema(router, "/api/schema/proj-my/check", dropOther)
		var result schema.QueryResult
		if err := json.NewDecoder(w.Body).Decode(&result); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%d %v", w.Code, err)
		}
		for _, finding := range result.Advice {
			if finding.Code == "api_unchecked" {
				return true
			}
		}
		return false
	}
	if unchecked(mysqlSchemaRouterIn(t, &fakeProjectDB{}, "shop")) {
		t.Error("another database's table was reported as unchecked in a project that knows its database")
	}
	if !unchecked(mysqlSchemaRouterIn(t, &fakeProjectDB{}, "")) {
		t.Error("a qualified name with no known database was not reported as unchecked")
	}
}
