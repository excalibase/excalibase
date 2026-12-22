//go:build integration

package service

import (
	"strings"
	"testing"
)

// EXC-1083: a trusted extension's script runs as the superuser and needs no
// CREATE on the schema it names, so the guard keeps a customer role out of the
// platform's extensions schema. A schema of that name the customer made stays
// theirs.
func TestProjectRoleSQL_CustomerCannotPutExtensionsInThePlatformSchema(t *testing.T) {
	pg := startRolePostgres(t)
	verifiers := hostilePasswords["dollar quote breakout"]
	pg.psql(t, BuildProjectRoleSQL(verifiers[0], verifiers[1], verifiers[2], "app", "cdc_watcher_pub"))
	app := pg.connect(t, "excalibase_app", verifiers[1])

	if _, err := app.Exec(`CREATE SCHEMA extensions`); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Exec(`CREATE EXTENSION citext SCHEMA extensions`); err != nil {
		t.Errorf("in the customer's own schema: %v", err)
	}
	if _, err := app.Exec(`DROP SCHEMA extensions CASCADE`); err != nil {
		t.Fatal(err)
	}

	pg.psql(t, `CREATE SCHEMA extensions`)
	_, err := app.Exec(`CREATE EXTENSION citext SCHEMA extensions`)
	if err == nil || !strings.Contains(err.Error(), "permission denied for schema extensions") {
		t.Errorf("into the platform's schema: %v", err)
	}
	// The control: the same extension installs in public.
	if _, err := app.Exec(`CREATE EXTENSION citext`); err != nil {
		t.Errorf("in public: %v", err)
	}
}
