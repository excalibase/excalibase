package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestDatabaseNameBesideOthers(t *testing.T) {
	long := strings.Repeat("a", 63)
	cases := []struct {
		display string
		taken   []string
		want    string
	}{
		{"Analytics", []string{"app"}, "analytics"},
		{"Order Events.v2", []string{"app"}, "order_events_v2"},
		{"my-db", []string{"app", "my_db"}, "my_db_2"},
		{"my db", []string{"my_db", "my_db_2"}, "my_db_3"},
		{"app", nil, "app_2"},
		{"App", []string{"app", "app_2"}, "app_3"},
		{"2024 sales", nil, "db_2024_sales"},
		{"Dữ liệu", nil, "d_li_u"},
		{"数据库", nil, "db"},
		{"---", []string{"db"}, "db_2"},
		{"postgres", nil, "postgres_2"},
		{"admin", nil, "admin_2"},
		{"sys", nil, "sys_2"},
		{"all", nil, "all_2"},
		{"pg_stats", nil, "db_pg_stats"},
		{"excalibase", nil, "db_excalibase"},
		{long, []string{long}, strings.Repeat("a", 61) + "_2"},
	}
	for _, tc := range cases {
		taken := map[string]bool{}
		for _, name := range tc.taken {
			taken[name] = true
		}
		got := DatabaseNameBesideOthers(PostgreSQL, tc.display, taken)
		if got != tc.want {
			t.Errorf("name for %q = %q, want %q", tc.display, got, tc.want)
		}
		if err := ValidateDatabaseName(got); err != nil || ReservedDatabaseName(got) {
			t.Errorf("name for %q = %q is not usable: %v", tc.display, got, err)
		}
	}
}

// EXC-1341: a MySQL name with an underscore refuses every login, so none is made.
func TestAMySQLDatabaseNameHasNoUnderscore(t *testing.T) {
	long := strings.Repeat("a", 63)
	cases := []struct {
		display string
		others  []string
		want    string
	}{
		{"my shop", []string{"app"}, "myshop"},
		{"app", []string{"app"}, "app2"},
		{"App", []string{"app", "app2"}, "app3"},
		{"my_shop", []string{"myshop"}, "myshop2"},
		{"2024 sales", []string{"app"}, "db2024sales"},
		{"pg_stats", []string{"app"}, "pgstats"},
		{"mysql", []string{"app"}, "mysql2"},
		{"excalibase", []string{"app"}, "dbexcalibase"},
		{"数据库", []string{"db"}, "db2"},
		{long, []string{long}, strings.Repeat("a", 62) + "2"},
	}
	for _, tc := range cases {
		inst := &DatabaseInstance{DBType: MySQL, ProjectName: tc.display}
		if err := inst.NameBesideOthers(tc.others); err != nil || inst.DatabaseName != tc.want {
			t.Errorf("name for %q = %q, %v; want %q", tc.display, inst.DatabaseName, err, tc.want)
		}
		if err := ValidateMySQLDatabaseName(inst.DatabaseName); err != nil || ReservedDatabaseName(inst.DatabaseName) {
			t.Errorf("name for %q = %q is not usable: %v", tc.display, inst.DatabaseName, err)
		}
	}
}

func TestValidateMySQLDatabaseName(t *testing.T) {
	for _, name := range []string{"my_shop", "app_2", "_app", "app_", "My", "my-shop", "1shop", ""} {
		if err := ValidateMySQLDatabaseName(name); !errors.Is(err, ErrMySQLDatabaseName) {
			t.Errorf("%q: got %v, want ErrMySQLDatabaseName", name, err)
		}
	}
	for _, name := range []string{"myshop", "app2", "a"} {
		if err := ValidateMySQLDatabaseName(name); err != nil {
			t.Errorf("%q refused: %v", name, err)
		}
	}
}

func TestDatabaseReferenceName(t *testing.T) {
	databases := []NamedDatabase{{ID: "proj-a", DatabaseName: "app"}, {ID: "proj-b", DatabaseName: "app"},
		{ID: "proj-c", DatabaseName: "orders"}, {ID: "proj-d"}}
	cases := []struct{ id, appsDatabase, want string }{
		{"proj-a", "proj-a", "app"},
		{"proj-a", "proj-b", "proj-a"},
		{"proj-b", "proj-a", "proj-b"},
		{"proj-b", "proj-b", "proj-b"},
		{"proj-c", "proj-a", "orders"},
		{"proj-d", "proj-a", ""},
		{"proj-x", "proj-a", ""},
	}
	for _, tc := range cases {
		if got := DatabaseReferenceName(databases, tc.id, tc.appsDatabase); got != tc.want {
			t.Errorf("reference to %s for apps of %s = %q, want %q", tc.id, tc.appsDatabase, got, tc.want)
		}
	}
}
