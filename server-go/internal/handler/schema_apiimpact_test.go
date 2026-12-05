package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/excalibase/provisioning-poc/internal/migrationcheck"
)

const apiImpactPath = "/api/schema/proj-pg/api-impact"

type impactBody struct {
	Breaking bool                     `json:"breaking"`
	Checked  bool                     `json:"checked"`
	Advice   []migrationcheck.Finding `json:"advice"`
}

func impact(t *testing.T, body string) (int, impactBody, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	expectShopSchema(mock)
	w := postToSchema(checkRouter(&livePools{db: db}), apiImpactPath, body)
	var out impactBody
	if w.Code == http.StatusOK {
		if err := json.NewDecoder(w.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
	}
	return w.Code, out, mock
}

func TestAPIImpact_NamesTheClientsAStructuredChangeBreaksAndRunsNothing(t *testing.T) {
	code, out, mock := impact(t, `{"changes":[{"op":"drop_column","table":"orders","column":"note"}]}`)
	if code != http.StatusOK || !out.Breaking || !out.Checked || len(out.Advice) != 1 {
		t.Fatalf("%d %+v", code, out)
	}
	finding := out.Advice[0]
	if finding.Code != "api_column_dropped" || finding.Severity != "breaking" || finding.Statement != 1 || len(finding.GraphQL) == 0 || len(finding.REST) == 0 {
		t.Fatalf("%+v", finding)
	}
	// sqlmock fails any statement it was not told to expect: only catalogue reads were made.
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAPIImpact_ASafeChangeIsNotBreaking(t *testing.T) {
	code, out, _ := impact(t, `{"changes":[{"op":"set_column_type","table":"orders","column":"total","dataType":"bigint"}]}`)
	if code != http.StatusOK || !out.Checked {
		t.Fatalf("%d %+v", code, out)
	}
	for _, finding := range out.Advice {
		if finding.Severity == "breaking" && finding.Code != "api_type_changed" {
			t.Errorf("%+v", finding)
		}
	}
}

func TestAPIImpact_EachChangeNamesItsPlaceInTheList(t *testing.T) {
	_, out, _ := impact(t, `{"changes":[{"op":"set_not_null","table":"orders","column":"note"},{"op":"drop_column","table":"orders","column":"total"}]}`)
	var dropped *migrationcheck.Finding
	for i := range out.Advice {
		if out.Advice[i].Code == "api_column_dropped" {
			dropped = &out.Advice[i]
		}
	}
	if dropped == nil || dropped.Statement != 2 {
		t.Fatalf("%+v", out.Advice)
	}
}

func TestAPIImpact_RefusesABodyItCannotWriteAsStatements(t *testing.T) {
	for name, body := range map[string]string{
		"not json":      `nope`,
		"no changes":    `{"changes":[]}`,
		"unknown op":    `{"changes":[{"op":"truncate","table":"orders"}]}`,
		"type with SQL": `{"changes":[{"op":"set_column_type","table":"orders","column":"total","dataType":"int; DROP TABLE x"}]}`,
		"unknown field": `{"changes":[{"op":"drop_table","table":"orders","cascade":true}]}`,
		"too many":      `{"changes":[` + strings.Repeat(`{"op":"drop_table","table":"a"},`, 101) + `{"op":"drop_table","table":"a"}]}`,
	} {
		code, _, _ := impact(t, body)
		if code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
}

func TestAPIImpact_SaysSoWhenTheSchemaCannotBeRead(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`FROM information_schema.tables`).WillReturnError(http.ErrServerClosed)
	w := postToSchema(checkRouter(&livePools{db: db}), apiImpactPath, `{"changes":[{"op":"drop_table","table":"orders"}]}`)
	var out impactBody
	if err := json.NewDecoder(w.Body).Decode(&out); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %v", w.Code, err)
	}
	if out.Checked || out.Breaking {
		t.Errorf("an unread schema must not claim a check or a break: %+v", out)
	}
}

func TestAPIImpact_ABodyOverTheLimitIs413(t *testing.T) {
	code, _, _ := impact(t, `{"changes":[{"op":"drop_table","table":"`+strings.Repeat("a", maxImpactBody)+`"}]}`)
	if code != http.StatusRequestEntityTooLarge {
		t.Errorf("got %d, want 413", code)
	}
}

func TestAPIImpact_RefusesDataAfterTheJSONObject(t *testing.T) {
	for name, body := range map[string]string{
		"a second object": `{"changes":[{"op":"drop_table","table":"orders"}]}{"changes":[]}`,
		"garbage":         `{"changes":[{"op":"drop_table","table":"orders"}]} x`,
		"an empty object": `{"changes":[{"op":"drop_table","table":"orders"}]}{}`,
	} {
		if code, _, _ := impact(t, body); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code, _, _ := impact(t, `{"changes":[{"op":"drop_table","table":"orders"}]}`+"\n  "); code != http.StatusOK {
		t.Errorf("trailing whitespace is not data: %d", code)
	}
}
