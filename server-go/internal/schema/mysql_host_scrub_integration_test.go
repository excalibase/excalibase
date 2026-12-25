//go:build integration

package schema

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// The address MySQL sees is the one the platform dials from, never the customer's:
// a real server must refuse, and the text the customer reads must not carry it.
func TestMySQLRefusalsHideTheClientAddress(t *testing.T) {
	t.Parallel()
	_, _, address := mysqlServer(t)
	ctx := context.Background()
	root, _ := openMySQL(t, address, "root", "root-pw", true)
	for _, statement := range []string{
		"CREATE USER 'limited'@'%' IDENTIFIED BY 'lim-pw' REQUIRE SSL",
		"GRANT SELECT ON `app`.* TO 'limited'@'%'",
		"CREATE TABLE app.t (a int)",
	} {
		if _, err := root.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	limited, _ := openMySQL(t, address, "limited", "lim-pw", true)
	catalog := NewMySQLCatalog()
	ipv4 := regexp.MustCompile(`\d+\.\d+\.\d+\.\d+`)

	cases := []struct {
		name   string
		query  string
		number string
		carry  bool
	}{
		{"1142 table", "DROP TABLE app.t", "1142", true},
		{"1142 insert", "INSERT INTO app.t VALUES (1)", "1142", true},
		{"1044 database", "CREATE DATABASE other", "1044", true},
		{"1227 privilege", "SET GLOBAL max_connections = 5", "1227", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := catalog.ExecuteQuery(ctx, limited, c.query).Error
			t.Logf("answer: %s", got)
			if !strings.Contains(got, fmt.Sprintf("(MySQL error %s)", c.number)) {
				t.Fatalf("expected error %s, got %q", c.number, got)
			}
			if ipv4.MatchString(got) {
				t.Fatalf("the answer carries an address: %q", got)
			}
			if c.carry && !strings.Contains(got, "'limited'@'%'") {
				t.Fatalf("the answer lost its user or its '%%' host: %q", got)
			}
		})
	}
}

// A login the server refuses (1045) goes through the same text.
func TestMySQLWrongPasswordHidesTheClientAddress(t *testing.T) {
	t.Parallel()
	_, _, address := mysqlServer(t)
	wrong, _ := openMySQL(t, address, "excalibase_app", "not-the-password", true)
	got := NewMySQLCatalog().ExecuteQuery(context.Background(), wrong, "SELECT 1").Error
	t.Logf("answer: %s", got)
	if !strings.Contains(got, "(MySQL error 1045)") || !strings.Contains(got, "'excalibase_app'@'%'") || regexp.MustCompile(`\d+\.\d+\.\d+\.\d+`).MatchString(got) {
		t.Fatalf("unexpected answer: %q", got)
	}
}

// Without the scrub the same refusals do carry the address; this pins that the test above
// can fail (the paired control: the raw driver text from the same server).
func TestMySQLRefusalCarriesTheAddressBeforeTheScrub(t *testing.T) {
	t.Parallel()
	_, _, address := mysqlServer(t)
	ctx := context.Background()
	root, _ := openMySQL(t, address, "root", "root-pw", true)
	for _, statement := range []string{
		"CREATE USER 'limited'@'%' IDENTIFIED BY 'lim-pw' REQUIRE SSL",
		"GRANT SELECT ON `app`.* TO 'limited'@'%'",
		"CREATE TABLE app.t (a int)",
	} {
		if _, err := root.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	limited, _ := openMySQL(t, address, "limited", "lim-pw", true)
	_, err := limited.ExecContext(ctx, "DROP TABLE app.t")
	if err == nil || !regexp.MustCompile(`'limited'@'\d+\.\d+\.\d+\.\d+'`).MatchString(err.Error()) {
		t.Fatalf("expected the server to name the client address, got %v", err)
	}
	t.Logf("raw: %v", err)
}
