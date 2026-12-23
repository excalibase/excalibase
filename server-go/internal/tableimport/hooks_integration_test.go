//go:build integration

package tableimport_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/importrun"
	"github.com/excalibase/provisioning-poc/internal/tableimport"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// appPool logs in as a role that is not a superuser, like excalibase_app.
func appPool(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres17Alpine); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres17Alpine, postgres.WithDatabase("tenant"),
			postgres.WithUsername("super"), postgres.WithPassword("superpass"), pgready.Wait())
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })
	dsn, _ := container.ConnectionString(ctx, "sslmode=disable")
	super, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = super.Close() })
	if _, err := super.Exec("CREATE ROLE app LOGIN PASSWORD 'apppass'; GRANT CREATE ON SCHEMA public TO app"); err != nil {
		t.Fatal(err)
	}
	app, err := sql.Open("postgres", strings.Replace(dsn, "super:superpass", "app:apppass", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app
}

func source(t *testing.T) tableimport.RecordReader {
	t.Helper()
	lim, err := tableimport.ForTier(domain.Free)
	if err != nil {
		t.Fatal(err)
	}
	src, err := tableimport.NewCSVSource(strings.NewReader("1\n2\n"), ',', lim)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func options(table string) tableimport.Options {
	return tableimport.Options{Schema: "public", Table: table, Mode: tableimport.ModeCreate,
		Columns: []tableimport.ColumnSpec{{Source: 0, Name: "n", Type: "integer"}}}
}

func status(t *testing.T, db *sql.DB, txID string) string {
	t.Helper()
	got, err := importrun.TxStatus(context.Background(), db, txID)
	if err != nil {
		t.Fatalf("status of %s: %v", txID, err)
	}
	return got
}

func TestTheDatabaseAnswersForAnInterruptedLoad(t *testing.T) {
	db := appPool(t)
	ctx := context.Background()
	loader := tableimport.Loader{StatementTimeout: time.Minute, LockTimeout: time.Second}

	var committed string
	_, err := loader.Load(ctx, db, options("kept"), source(t), tableimport.Hooks{Tag: "excalibase-import:a",
		Begun: func(_ context.Context, txID string) error {
			committed = txID
			if got := status(t, db, txID); got != "in progress" {
				t.Errorf("while loading: %q", got)
			}
			return nil
		}})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if status(t, db, committed) != "committed" {
		t.Fatalf("status %q", status(t, db, committed))
	}
	var named int
	if err := db.QueryRow("SELECT count(*) FROM pg_stat_activity WHERE application_name = 'excalibase-import:a'").Scan(&named); err != nil || named != 0 {
		t.Fatalf("the session kept the name: %d %v", named, err)
	}

	// A server that stops leaves the session open: ending it by name rolls the load back.
	var left string
	_, err = loader.Load(ctx, db, options("dropped"), source(t), tableimport.Hooks{Tag: "excalibase-import:b",
		Begun: func(_ context.Context, txID string) error {
			left = txID
			if err := importrun.EndSessions(ctx, db, "excalibase-import:b"); err != nil {
				t.Errorf("end sessions: %v", err)
			}
			return nil
		}})
	if err == nil || status(t, db, left) != "aborted" {
		t.Fatalf("%v, status %q", err, status(t, db, left))
	}

	// A transaction from a future this server never had is an error, not a yes or a no.
	if _, err := importrun.TxStatus(ctx, db, "999999999999"); err == nil {
		t.Fatal("an unknown transaction answered")
	}

	refused := errors.New("settled elsewhere")
	_, err = loader.Load(ctx, db, options("never"), source(t), tableimport.Hooks{Tag: "excalibase-import:c",
		Begun: func(context.Context, string) error { return refused }})
	var exists bool
	if qerr := db.QueryRow("SELECT to_regclass('public.never') IS NOT NULL").Scan(&exists); qerr != nil || exists || !errors.Is(err, refused) {
		t.Fatalf("a refused load wrote: %v %v %v", exists, err, qerr)
	}
}

// A trigger's own words, at a row or at commit, are printed by no error of the load.
func TestATriggersWordsAreNotPrintedByTheError(t *testing.T) {
	db := appPool(t)
	loader := tableimport.Loader{StatementTimeout: time.Minute, LockTimeout: time.Second}
	if _, err := db.Exec(`CREATE TABLE rowtime (n integer); CREATE TABLE atcommit (n integer);
		CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'bad cell-marker %', NEW.n; END $$;
		CREATE TRIGGER now BEFORE INSERT ON rowtime FOR EACH ROW EXECUTE FUNCTION refuse();
		CREATE CONSTRAINT TRIGGER later AFTER INSERT ON atcommit DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse()`); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"rowtime", "atcommit"} {
		opts := options(table)
		opts.Mode = tableimport.ModeAppend
		_, err := loader.Load(context.Background(), db, opts, source(t))
		var refusal *tableimport.DatabaseError
		if !errors.As(err, &refusal) || refusal.State != "P0001" || strings.Contains(err.Error(), "cell-marker") {
			t.Fatalf("%s: %v", table, err)
		}
	}
}
