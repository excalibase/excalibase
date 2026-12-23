package schema

import (
	"context"
	"errors"
	"slices"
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
	}
}

// The roles a customer reads are their own: the platform's logins and groups are not theirs to see or drop (EXC-1070).
func TestTheRolesListLeavesOutTheRolesThePlatformHolds(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows := sqlmock.NewRows([]string{"rolname", "rolcanlogin", "rolsuper", "rolcreatedb", "rolcreaterole", "rolconnlimit"})
	for _, name := range []string{"app_owner", "cnpg_pooler_pgbouncer", "documentdb_admin_role", "excalibase_app", "excalibase_reader", "postgres", "reporting", "streaming_replica"} {
		rows.AddRow(name, true, false, false, false, -1)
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

// The logins the customer holds are listed but the platform's to keep: the list says so, so no Drop is offered
// for a request that is always refused.
func TestTheRolesListMarksTheRolesThatCannotBeDropped(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows := sqlmock.NewRows([]string{"rolname", "rolcanlogin", "rolsuper", "rolcreatedb", "rolcreaterole", "rolconnlimit"})
	rows.AddRow("excalibase_app", true, false, false, false, -1)
	rows.AddRow("reporting", true, false, false, false, -1)
	mock.ExpectQuery("pg_roles").WillReturnRows(rows)

	roles, err := NewIntrospector().GetRoles(context.Background(), db)

	if err != nil || len(roles) != 2 || !roles[0].Platform || roles[1].Platform {
		t.Fatalf("roles %+v, %v", roles, err)
	}
}
