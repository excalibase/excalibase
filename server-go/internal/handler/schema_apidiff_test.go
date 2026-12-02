package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/excalibase/provisioning-poc/internal/migrationcheck"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

func expectShopSchema(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(`FROM information_schema.tables`).WithArgs("public").
		WillReturnRows(sqlmock.NewRows([]string{"name", "schema", "type"}).AddRow("orders", "public", "BASE TABLE"))
	mock.ExpectQuery(`FROM information_schema.columns`).WithArgs("public", "orders").
		WillReturnRows(sqlmock.NewRows([]string{"c", "t", "n", "d", "o", "l", "p", "s", "e", "pk", "u"}).
			AddRow("id", "integer", "NO", nil, 1, nil, nil, nil, "", true, false).
			AddRow("note", "text", "YES", nil, 2, nil, nil, nil, "", false, false))
	mock.ExpectQuery(`pg_constraint`).WithArgs("public").
		WillReturnRows(sqlmock.NewRows([]string{"c", "st", "sc", "tt", "tc", "od", "ou"}))
}

// EXC-936: a check says which GraphQL fields and REST endpoints a change breaks, before it runs.
func TestSchemaHandler_CheckNamesTheAPIAChangeBreaks(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	expectShopSchema(mock)

	w := post(checkRouter(&livePools{db: db}), checkQueryPath, `{"query":"ALTER TABLE orders DROP COLUMN note","check":true}`)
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

	w := post(checkRouter(&livePools{db: db}), checkQueryPath, `{"query":"DROP TABLE orders","check":true}`)
	var result schema.QueryResult
	_ = json.NewDecoder(w.Body).Decode(&result)
	last := result.Advice[len(result.Advice)-1]
	if w.Code != http.StatusOK || last.Code != "api_unavailable" {
		t.Fatalf("%d %+v", w.Code, result.Advice)
	}
}

func TestSchemaHandler_CheckReportsStatementsItCannotRead(t *testing.T) {
	w := post(checkRouter(&fakeProjectDB{}), checkQueryPath, `{"query":"ALTER TABLE orders SET SCHEMA archive","check":true}`)
	var result schema.QueryResult
	_ = json.NewDecoder(w.Body).Decode(&result)
	last := result.Advice[len(result.Advice)-1]
	if last.Code != "api_unchecked" || last.Severity != "note" {
		t.Fatalf("%+v", result.Advice)
	}
}
