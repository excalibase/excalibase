package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bytes"
	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/go-chi/chi/v5"
	"github.com/lib/pq"
	"log"
	"os"
	"time"
)

// An invalid ?schema= is refused, never replaced by public: a DROP aimed at
// another schema must not land on public.<table>.
func TestSchemaRoutesRefuseAnInvalidSchemaParam(t *testing.T) {
	h := &SchemaHandler{}
	r := chi.NewRouter()
	h.Routes(r)
	for _, target := range []string{
		"/p1/tables/orders?schema=Bad%20Schema",
		"/p1/tables/orders?schema=%27%3BDROP",
	} {
		req := httptest.NewRequest(http.MethodDelete, target, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", target, w.Code)
		}
	}
}

func TestRequireValidSchemaParamPassesAValidOrAbsentSchema(t *testing.T) {
	reached := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached++ })
	for _, target := range []string{"/", "/?schema=public", "/?schema=my_schema"} {
		w := httptest.NewRecorder()
		requireValidSchemaParam(next).ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	}
	if reached != 3 {
		t.Errorf("reached = %d, want 3", reached)
	}
}

func TestSchemaErrorRefusesOurOwnValidationWith400(t *testing.T) {
	w := httptest.NewRecorder()
	schemaError(w, fmt.Errorf("column %q: %w", "a", schema.ValidateTypeName("text; drop")), http.StatusInternalServerError)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
	if !strings.Contains(w.Body.String(), "invalid type name") {
		t.Errorf("body = %s", w.Body.String())
	}
}

// A bigint past 2^53 and a long numeric reach the database as written.
func TestDecodeRowDataKeepsNumbersExact(t *testing.T) {
	body := `{"data":{"id":9007199254740993,"price":12.345678901234567890,"doc":{"a":1}}}`
	data, err := decodeRowData(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if data["id"] != json.Number("9007199254740993") {
		t.Errorf("id = %#v", data["id"])
	}
	if data["price"] != json.Number("12.345678901234567890") {
		t.Errorf("price = %#v", data["price"])
	}
}

func TestDecodeRowDataAcceptsAnEmptyRow(t *testing.T) {
	data, err := decodeRowData(strings.NewReader(`{"data":{}}`))
	if err != nil || len(data) != 0 {
		t.Fatalf("data = %v err = %v", data, err)
	}
	if _, err := decodeRowData(strings.NewReader(`not json`)); err == nil {
		t.Error("invalid JSON was accepted")
	}
}

func rolePasswordRouter(t *testing.T, role string) (chi.Router, sqlmock.Sqlmock) {
	t.Helper()
	owner, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	h := NewSchemaHandler(&mockedPools{fakeProjectDB: &fakeProjectDB{}, owner: owner}, time.Second)
	r := chi.NewRouter()
	r.Use(callerWithProjectRole(role))
	r.Route("/{projectId}", h.RoutesInner)
	return r, mock
}

func putRolePassword(r chi.Router, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, path, strings.NewReader(body)))
	return w
}

const roleNewPassword = "a-password-nobody-reads"

func TestSetRolePasswordChangesItAndSaysNothingAboutIt(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	// A name with a slash or an at sign arrives escaped and is the role itself.
	for path, name := range map[string]string{
		"/proj-1/roles/reporting/password":    "reporting",
		"/proj-1/roles/team%2Freads/password": "team/reads",
		"/proj-1/roles/bi%40office/password":  "bi@office",
		"/proj-1/roles/a%2541/password":       "a%41",
	} {
		router, mock := rolePasswordRouter(t, domain.OrgRoleAdmin)
		mock.ExpectExec("alter_role_password").WithArgs(name, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 0))

		w := putRolePassword(router, path, `{"password":"`+roleNewPassword+`"}`)

		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), roleNewPassword) {
			t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}
	}
	if strings.Contains(logged.String(), roleNewPassword) {
		t.Errorf("the password is in the log: %s", logged.String())
	}
}

func TestSetRolePasswordRefusesBeforeTheDatabase(t *testing.T) {
	long := strings.Repeat("a", 64)
	cases := []struct {
		name, role, path, body string
		want                   int
		says                   string
	}{
		{"no password", domain.OrgRoleAdmin, "/proj-1/roles/reporting/password", `{}`, http.StatusBadRequest, "a password is required"},
		{"empty password", domain.OrgRoleAdmin, "/proj-1/roles/reporting/password", `{"password":""}`, http.StatusBadRequest, "a password is required"},
		{"not JSON", domain.OrgRoleAdmin, "/proj-1/roles/reporting/password", `password`, http.StatusBadRequest, "invalid request body"},
		{"an unknown field", domain.OrgRoleAdmin, "/proj-1/roles/reporting/password", `{"password":"x","login":true}`, http.StatusBadRequest, "invalid request body"},
		{"a name too long", domain.OrgRoleAdmin, "/proj-1/roles/" + long + "/password", `{"password":"x"}`, http.StatusBadRequest, "at most 63"},
		{"a platform role", domain.OrgRoleAdmin, "/proj-1/roles/excalibase_app/password", `{"password":"x"}`, http.StatusForbidden, "belongs to the platform"},
		{"a developer", domain.OrgRoleDeveloper, "/proj-1/roles/reporting/password", `{"password":"x"}`, http.StatusForbidden, "Admin role"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			router, mock := rolePasswordRouter(t, tc.role)

			w := putRolePassword(router, tc.path, tc.body)

			if w.Code != tc.want || !strings.Contains(w.Body.String(), tc.says) {
				t.Errorf("%d %s", w.Code, w.Body.String())
			}
			// The mock expects nothing, so a statement sent anyway would have answered 500 above.
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestSetRolePasswordSaysTheDatabaseRefusal(t *testing.T) {
	router, mock := rolePasswordRouter(t, domain.OrgRoleAdmin)
	mock.ExpectExec("alter_role_password").WillReturnError(&pq.Error{Code: "42501", Message: `role "nobody" is not one this project created`})

	w := putRolePassword(router, "/proj-1/roles/nobody/password", `{"password":"`+roleNewPassword+`"}`)

	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "is not one this project created") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

func TestSetRolePasswordOnAProjectThatIsNotRunning(t *testing.T) {
	h := NewSchemaHandler(&mockedPools{fakeProjectDB: &fakeProjectDB{}, ownerErr: projectdb.ErrNotServable}, time.Second)
	r := chi.NewRouter()
	r.Use(callerWithProjectRole(domain.OrgRoleAdmin))
	r.Route("/{projectId}", h.RoutesInner)

	w := putRolePassword(r, "/proj-1/roles/reporting/password", `{"password":"x"}`)

	if w.Code != http.StatusConflict {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}
