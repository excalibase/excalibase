//go:build integration

package service

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	pgmod "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1170 on a real Postgres: the sweep's own reading, run inside the
// database's container.
//
// Run: go test -tags=integration ./internal/service/ -run TestPostgresClientWork -v

type workDB struct {
	t         *testing.T
	docker    *provisioner.RealDockerClient
	container string
}

func startWorkDB(t *testing.T, image, statsSchema string) *workDB {
	t.Helper()
	ctx := context.Background()
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{
		Host: os.Getenv("DOCKER_HOST"), CertPath: os.Getenv("DOCKER_CERT_PATH"), TLSVerify: os.Getenv("DOCKER_TLS_VERIFY") != "",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = docker.Close() })
	if err := imagepull.EnsureLocal(ctx, image); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*pgmod.PostgresContainer, error) {
		return pgmod.Run(ctx, image, pgmod.WithDatabase("app"), pgmod.WithUsername("postgres"),
			pgmod.WithPassword(testutil.FixturePassword("work")), pgready.Wait(),
			testcontainers.WithCmdArgs("-c", "shared_preload_libraries=pg_stat_statements", "-c", "pg_stat_statements.track_utility=off"))
	}, func(ctx context.Context, c *pgmod.PostgresContainer) {
		if c != nil {
			_ = c.Terminate(ctx)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = container.Terminate(ctx) })
	db := &workDB{t: t, docker: docker, container: container.GetContainerID()}
	if statsSchema != "" {
		db.as("postgres", "postgres", "CREATE SCHEMA IF NOT EXISTS "+statsSchema+"; CREATE EXTENSION pg_stat_statements SCHEMA "+statsSchema+";")
	}
	db.as("postgres", "app", "CREATE TABLE items (id int); INSERT INTO items VALUES (1);")
	for _, role := range []string{"app_user", "excalibase_app", "cnpg_metrics_exporter", "cnpg_pooler_pgbouncer",
		"cdc_watcher", "excalibase_scheduler", "auth_admin", "streaming_replica", "documentdb"} {
		db.as("postgres", "app", "CREATE ROLE "+role+" LOGIN; GRANT SELECT, INSERT ON items TO "+role+";")
	}
	return db
}

// as runs a script the way a direct psql session of that role would.
func (d *workDB) as(role, database, script string) {
	d.t.Helper()
	cmd := []string{"psql", "-U", role, "-d", database, "-q", "-v", "ON_ERROR_STOP=1", "-f", "-"}
	if _, err := d.docker.ExecInContainerStdin(context.Background(), d.container, cmd, script+"\n"); err != nil {
		d.t.Fatalf("as %s: %v", role, err)
	}
}

func (d *workDB) instance(documentDB bool) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: "pg1", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeDocker, Namespace: d.container, DocumentDB: documentDB}
}

func (d *workDB) reader() postgresEngineActivity {
	svc := NewProvisioningService(nil, provisioner.NewFactory(), nil)
	svc.SetDockerClient(d.docker)
	return postgresEngineActivity{svc: svc, now: time.Now}
}

func (d *workDB) work(documentDB bool) int64 {
	d.t.Helper()
	work, err := d.reader().ClientWork(context.Background(), d.instance(documentDB))
	if err != nil {
		d.t.Fatal(err)
	}
	return work
}

// restart stops and starts the database as a node drain or a resume does.
func (d *workDB) restart() {
	d.t.Helper()
	ctx := context.Background()
	if err := d.docker.StopContainer(ctx, d.container); err != nil {
		d.t.Fatal(err)
	}
	if err := d.docker.StartContainer(ctx, d.container); err != nil {
		d.t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
		if code, err := d.docker.ExecInContainer(ctx, d.container, []string{"pg_isready", "-h", "127.0.0.1", "-U", "postgres"}); err == nil && code == 0 {
			return
		}
		if time.Now().After(deadline) {
			d.t.Fatal("postgres did not come back")
		}
	}
}

func TestPostgresClientWorkOnARealPostgres(t *testing.T) {
	t.Parallel()
	for name, image := range map[string]struct{ ref, schema string }{
		"18, extension in public":         {testimages.Postgres18, "public"},
		"14, extension in its own schema": {testimages.Postgres14, "excalibase_stats"},
	} {
		t.Run(name, func(t *testing.T) {
			db := startWorkDB(t, image.ref, image.schema)
			before := db.platformDayDoesNotCount()
			before = db.clientWorkCounts(before)
			db.restart()
			if db.work(false) != before {
				t.Fatal("a restart after client work read as more of it")
			}
			db.as("postgres", "postgres", "SELECT "+image.schema+".pg_stat_statements_reset();")
			reset := db.work(false)
			if reset == before {
				t.Fatal("a statistics reset read as idle")
			}
			if db.work(false) != reset {
				t.Fatal("one reset kept it moving")
			}
		})
	}
}

// platformDayDoesNotCount does the platform's own work, pings and settings, and
// a restart, and returns the reading none of it moved.
func (d *workDB) platformDayDoesNotCount() int64 {
	d.t.Helper()
	before := d.work(false)
	if d.work(false) != before {
		d.t.Fatal("reading it moved it")
	}
	for _, role := range []string{"postgres", "cnpg_metrics_exporter", "cnpg_pooler_pgbouncer", "cdc_watcher",
		"excalibase_scheduler", "auth_admin", "streaming_replica"} {
		d.as(role, "app", "SELECT count(*) FROM items;")
	}
	d.as("app_user", "app", "SELECT 1; SET application_name = 'x'; SHOW server_version;")
	d.as("excalibase_app", "app", "SELECT /* excalibase:platform */ count(*) FROM items;")
	if d.work(false) != before {
		d.t.Fatal("the platform's own work or a ping read as client work")
	}
	d.restart()
	if d.work(false) != before {
		d.t.Fatal("a restart read as client work")
	}
	return before
}

// clientWorkCounts has each kind of client work move the reading, and returns
// the last one.
func (d *workDB) clientWorkCounts(before int64) int64 {
	d.t.Helper()
	for _, step := range []struct{ what, role, database, script string }{
		{"a psql query", "app_user", "app", "SELECT count(*) FROM items;"},
		{"a prepared insert, as an ORM sends", "app_user", "app", "PREPARE add(int) AS INSERT INTO items VALUES ($1); EXECUTE add(2);"},
		{"the customer's own app through excalibase_app", "excalibase_app", "app", "SELECT max(id) FROM items;"},
		{"work in the postgres database", "app_user", "postgres", "SELECT count(*) FROM pg_class;"},
	} {
		d.as(step.role, step.database, step.script)
		now := d.work(false)
		if now == before {
			d.t.Fatalf("%s did not move it", step.what)
		}
		before = now
	}
	if d.work(false) != before {
		d.t.Fatal("an idle database kept moving")
	}
	return before
}

// A statement still running is not counted yet; it moves every reading.
func TestPostgresClientWorkSeesARunningStatement(t *testing.T) {
	t.Parallel()
	db := startWorkDB(t, testimages.Postgres18, "public")
	done := make(chan error, 1)
	go func() {
		_, err := db.docker.ExecInContainerStdin(context.Background(), db.container,
			[]string{"psql", "-U", "app_user", "-d", "app", "-q", "-c", "SELECT pg_sleep(20)"}, "")
		done <- err
	}()
	time.Sleep(3 * time.Second)
	if first, second := db.work(false), db.work(false); first == second {
		t.Error("a running client statement read as idle")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPostgresClientWorkNeedsTheExtension(t *testing.T) {
	db := startWorkDB(t, testimages.Postgres18, "")
	if _, err := db.reader().ClientWork(context.Background(), db.instance(false)); err == nil {
		t.Fatal("a database without statement counts was read")
	}
}

// The whole sweep on a test clock over a real database: daily direct work
// keeps the project, a week with only the platform's work pauses it.
func TestPostgresClientWorkDrivesTheSweep(t *testing.T) {
	t.Parallel()
	db := startWorkDB(t, testimages.Postgres18, "public")
	f := newIdleFixture(t)
	svc := NewProvisioningService(f.instances, provisioner.NewFactory(), nil)
	svc.SetDockerClient(db.docker)
	svc.WireIdleActivity(f.scheduler, &fakeWorkCounters{counts: map[string]int64{}})
	f.project(t, "pg1", domain.Free, 30*day)
	inst, _ := f.instances.FindByProjectID("pg1")
	inst.DBType, inst.Namespace = domain.PostgreSQL, db.container
	if err := f.instances.Update(inst); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 14; n++ {
		db.as("app_user", "app", "SELECT count(*) FROM items;")
		if report := f.run(t); len(report.Paused)+len(report.Warned) != 0 {
			t.Fatalf("day %d of daily use: %+v", n, report)
		}
		f.clock.Advance(day)
	}
	// Read on day six of the last recorded use, then left alone.
	warned, paused := 0, 0
	for n := 0; n < 15 && paused == 0; n++ {
		db.as("cnpg_metrics_exporter", "app", "SELECT count(*) FROM items;")
		db.as("excalibase_scheduler", "app", "SELECT count(*) FROM items;")
		report := f.run(t)
		warned, paused = warned+len(report.Warned), paused+len(report.Paused)
		f.clock.Advance(day)
	}
	if warned != 1 || paused != 1 {
		t.Fatalf("an unused project: warned %d, paused %d", warned, paused)
	}
}
