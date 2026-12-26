package schema

import (
	"context"
	"database/sql/driver"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
)

// Refused before any statement is sent: a nil pool would panic otherwise.
func TestStudioRefusesEveryReservedRoleName(t *testing.T) {
	introspector := NewIntrospector()
	names := append(pgroles.ReservedNames(), "pg_monitor", "excalibase_anything", "documentdb_admin_role", "CDC_WATCHER")
	for _, name := range names {
		if err := introspector.CreateRole(context.Background(), nil, CreateRoleRequest{Name: name, Login: true}); !errors.Is(err, ErrProtectedRole) {
			t.Errorf("create %s: %v", name, err)
		}
		if err := introspector.DropRole(context.Background(), nil, name); !errors.Is(err, ErrProtectedRole) {
			t.Errorf("drop %s: %v", name, err)
		}
		if err := introspector.SetRolePassword(context.Background(), nil, name, "a new one"); !errors.Is(err, ErrProtectedRole) {
			t.Errorf("set the password of %s: %v", name, err)
		}
	}
}

// The roles a customer reads are their own: the platform's logins and groups are not theirs to see or drop (EXC-1070).
func TestTheRolesListLeavesOutTheRolesThePlatformHolds(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows := sqlmock.NewRows([]string{"rolname", "rolcanlogin", "rolsuper", "rolcreatedb", "rolcreaterole", "rolconnlimit", "droppable"})
	for _, name := range []string{"app_owner", "cnpg_pooler_pgbouncer", "documentdb_admin_role", "excalibase_app", "excalibase_reader", "postgres", "reporting", "streaming_replica"} {
		rows.AddRow(name, true, false, false, false, -1, false)
	}
	mock.ExpectQuery("pg_roles").WillReturnRows(rows)

	roles, err := NewIntrospector().GetRoles(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	var shown []string
	for _, role := range roles {
		shown = append(shown, role.Name)
	}
	want := []string{"app_owner", "excalibase_app", "excalibase_reader", "reporting"}
	if !slices.Equal(shown, want) {
		t.Fatalf("the customer's own roles and the logins they hold are %v; got %v", want, shown)
	}
}

// The list says which roles a drop is always refused for, so no Drop is offered for them: the platform's
// logins, and every role the project's owner did not create, the owner's own login among them.
func TestTheRolesListMarksTheRolesThatCannotBeDropped(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows := sqlmock.NewRows([]string{"rolname", "rolcanlogin", "rolsuper", "rolcreatedb", "rolcreaterole", "rolconnlimit", "droppable"})
	rows.AddRow("app_owner", true, false, false, true, -1, false)
	rows.AddRow("excalibase_app", true, false, false, false, -1, true)
	rows.AddRow("reporting", true, false, false, false, -1, true)
	mock.ExpectQuery("pg_roles").WillReturnRows(rows)

	roles, err := NewIntrospector().GetRoles(context.Background(), db)

	if err != nil || len(roles) != 3 || !roles[0].Protected || !roles[1].Protected || roles[2].Protected {
		t.Fatalf("roles %+v, %v", roles, err)
	}
}

// The database gets the SCRAM verifier as a bind parameter, never the password.
func TestSetRolePasswordSendsTheVerifierOnly(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectExec("excalibase.alter_role_password").WithArgs("reporting", scramOnly{}).WillReturnResult(sqlmock.NewResult(0, 0))

	if err := NewIntrospector().SetRolePassword(context.Background(), db, "reporting", "plain words"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestSetRolePasswordKeepsTheDatabaseRefusal(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	refusal := errors.New("refused by the database")
	mock.ExpectExec("excalibase.alter_role_password").WillReturnError(refusal)

	if err := NewIntrospector().SetRolePassword(context.Background(), db, "reporting", "plain words"); !errors.Is(err, refusal) {
		t.Fatalf("got %v", err)
	}
}

type scramOnly struct{}

func (scramOnly) Match(value driver.Value) bool {
	text, ok := value.(string)
	return ok && strings.HasPrefix(text, "SCRAM-SHA-256$") && !strings.Contains(text, "plain words")
}
