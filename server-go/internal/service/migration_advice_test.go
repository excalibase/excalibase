package service

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/migrationcheck"
)

// EXC-969: a migration is read in the dialect of the project's database.
func TestMigrationEngineFollowsTheDatabaseType(t *testing.T) {
	for dbType, want := range map[domain.DatabaseType]migrationcheck.Engine{
		domain.PostgreSQL: migrationcheck.Postgres,
		domain.MySQL:      migrationcheck.MySQL,
		"":                migrationcheck.Postgres,
	} {
		if got := migrationEngine(dbType); got != want {
			t.Errorf("%q read as %q, want %q", dbType, got, want)
		}
	}
}

func TestMigrationAdviceFlagsAndOffersTheSafeVersion(t *testing.T) {
	cases := map[string]struct {
		dbType domain.DatabaseType
		sql    string
		code   string
		safe   string
	}{
		"postgres index": {domain.PostgreSQL, "CREATE INDEX i ON t (a)", migrationcheck.CodeIndexLocksWrites, "CREATE INDEX CONCURRENTLY i ON t (a)"},
		"mysql alter":    {domain.MySQL, "ALTER TABLE t ADD COLUMN a int", migrationcheck.CodeMySQLNoAlgorithm, "ALTER TABLE t ADD COLUMN a int, ALGORITHM=INSTANT"},
	}
	for name, tc := range cases {
		advice, safe := migrationAdvice(tc.dbType, tc.sql)
		if len(advice) != 1 || advice[0].Code != tc.code || advice[0].Statement != 1 || safe != tc.safe {
			t.Errorf("%s: advice=%+v safe=%q", name, advice, safe)
		}
	}
}

func TestMigrationAdviceIsEmptyForASafeScript(t *testing.T) {
	if advice, safe := migrationAdvice(domain.PostgreSQL, "CREATE TABLE t (a int)"); len(advice) != 0 || safe != "" {
		t.Errorf("advice=%+v safe=%q", advice, safe)
	}
}
