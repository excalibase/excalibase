//go:build integration

package schema

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// EXC-1083 against a real server: trusted, installed, owner and requirement
// come from the catalogs, read as a login that is not a superuser.
func TestExtensionListFollowsWhatTheLoginCanDo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	image := testimages.Postgres16Alpine
	if err := imagepull.EnsureLocal(ctx, image); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, image, postgres.WithDatabase("tenant"),
			postgres.WithUsername("postgres"), postgres.WithPassword("postgres"), pgready.Wait())
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = container.Terminate(ctx) })
	super := openListDB(ctx, t, container, "postgres", "postgres")
	mustExecList(t, super, `CREATE ROLE app LOGIN PASSWORD 'app'; GRANT CREATE ON DATABASE tenant TO app; GRANT ALL ON SCHEMA public TO app`)
	app := openListDB(ctx, t, container, "app", "app")
	introspector := NewIntrospector()

	before := extensionsByName(ctx, t, introspector, app)
	for _, name := range []string{"dblink", "earthdistance", "pg_stat_statements", "adminpack"} {
		if _, ok := before[name]; ok {
			t.Errorf("%s is listed for a login that cannot enable it", name)
		}
	}
	if len(before) < 10 {
		t.Fatalf("listed only %d extensions", len(before))
	}
	for name, e := range before {
		if e.InstalledVersion != nil {
			continue
		}
		if err := introspector.CreateExtension(ctx, app, name, ""); err != nil {
			t.Errorf("%s is listed but cannot be enabled: %v", name, err)
		}
	}
	after := extensionsByName(ctx, t, introspector, app)
	if !after["citext"].CanDisable || after["plpgsql"].CanDisable {
		t.Errorf("canDisable: citext %v (want true), plpgsql %v (want false)", after["citext"].CanDisable, after["plpgsql"].CanDisable)
	}

	// earthdistance needs cube first; only a superuser may create it directly.
	mustExecList(t, super, `DROP EXTENSION cube`)
	if _, ok := extensionsByName(ctx, t, introspector, super)["earthdistance"]; ok {
		t.Error("earthdistance is listed while cube is not installed")
	}
	mustExecList(t, super, `CREATE EXTENSION cube`)
	if _, ok := extensionsByName(ctx, t, introspector, super)["earthdistance"]; !ok {
		t.Error("earthdistance is not listed although the login can enable it now")
	}
}

func openListDB(ctx context.Context, t *testing.T, container *postgres.PostgresContainer, user, password string) *sql.DB {
	t.Helper()
	host, err := container.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port, err := container.MappedPort(ctx, "5432/tcp")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("postgres", fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=tenant sslmode=disable",
		host, port.Port(), user, password))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func mustExecList(t *testing.T, db *sql.DB, statement string) {
	t.Helper()
	if _, err := db.Exec(statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func extensionsByName(ctx context.Context, t *testing.T, i *Introspector, db *sql.DB) map[string]ExtensionInfo {
	t.Helper()
	exts, err := i.GetExtensions(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]ExtensionInfo{}
	for _, e := range exts {
		byName[e.Name] = e
	}
	return byName
}
