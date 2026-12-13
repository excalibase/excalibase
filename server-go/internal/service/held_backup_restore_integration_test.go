//go:build integration

package service

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-944 on a real single-host Postgres: the held dump of one database is loaded through the restore command into a
// NEW database as its owner; the source database is untouched; an input that is not a dump fails and says so.
//
// Run: go test -tags=integration ./internal/service/ -run TestAHeldPostgresBackupLoadsIntoANewDatabase -v
func TestAHeldPostgresBackupLoadsIntoANewDatabase(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	pg := startRolePostgresImage(t, testimages.Postgres17)
	pg.psql(t, "CREATE TABLE kept (id int PRIMARY KEY, note text); INSERT INTO kept SELECT g, md5(random()::text) FROM generate_series(1, 2000) g")
	pg.psql(t, "CREATE ROLE owner_restored LOGIN")
	pg.psql(t, "CREATE DATABASE restored OWNER owner_restored")
	dumper := NewContainerDumpStreamer(NewDockerStreamer(docker.RawClient()))
	f := newHeldFixture(t, true)
	f.writer.SetDumpStreamer(domain.ModeDocker, dumper)
	source := heldTestInstance(domain.ModeDocker)
	source.Namespace, source.DatabaseName = pg.container.GetContainerID(), "app"
	if err := f.writer.Write(context.Background(), source); err != nil {
		t.Fatal(err)
	}
	dump := f.uploader.body

	target := heldTestInstance(domain.ModeDocker)
	target.Namespace, target.DatabaseName, target.Username = pg.container.GetContainerID(), "restored", "owner_restored"
	run := &pgRestoreRun{pg: pg, dumper: dumper, target: target, dump: dump}

	t.Run("a garbage input fails and loads nothing", run.garbageLoadsNothing)
	t.Run("the whole dump loads, owned by the new owner", run.wholeDumpLoads)
	t.Run("the source database is untouched", run.sourceIsUntouched)
}

// pgRestoreRun is one real Postgres with a held dump of its database "app" and a new, empty database to load it into.
type pgRestoreRun struct {
	pg     *rolePostgres
	dumper *ContainerDumpStreamer
	target *domain.DatabaseInstance
	dump   []byte
}

func (r *pgRestoreRun) load(body []byte, mark string) (string, error) {
	var out bytes.Buffer
	err := r.dumper.LoadDump(context.Background(), r.target, heldPgDumpFormat.restore(r.target, mark), bytes.NewReader(body), &out)
	return out.String(), err
}

func (r *pgRestoreRun) query(t *testing.T, database, sqlText string) string {
	t.Helper()
	code, out, err := containerexec.Run(context.Background(), r.pg.container, []string{"psql", "-U", "postgres", "-d", database, "-tAc", sqlText})
	if err != nil || code != 0 {
		t.Fatalf("psql: exit %d %v: %s", code, err, out)
	}
	return strings.TrimSpace(out)
}

func (r *pgRestoreRun) garbageLoadsNothing(t *testing.T) {
	if _, err := r.load([]byte("this is not a dump"), "m1"); err == nil {
		t.Fatal("a load of something that is not a dump must fail")
	}
	if got := r.query(t, "restored", "SELECT count(*) FROM information_schema.tables WHERE table_name = 'kept'"); got != "0" {
		t.Fatalf("a failed load left %s tables", got)
	}
}

func (r *pgRestoreRun) wholeDumpLoads(t *testing.T) {
	out, err := r.load(r.dump, "m2")
	if err != nil || out != "m2" {
		t.Fatalf("out %q err %v: the command prints its mark only on success", out, err)
	}
	if got := r.query(t, "restored", "SELECT count(*) FROM kept"); got != "2000" {
		t.Fatalf("rows = %s", got)
	}
	if got := r.query(t, "restored", "SELECT tableowner FROM pg_tables WHERE tablename = 'kept'"); got != "owner_restored" {
		t.Fatalf("owner = %q", got)
	}
}

func (r *pgRestoreRun) sourceIsUntouched(t *testing.T) {
	if got := r.query(t, "app", "SELECT count(*) FROM kept"); got != "2000" {
		t.Fatalf("source rows = %s", got)
	}
	if got := r.query(t, "app", "SELECT tableowner FROM pg_tables WHERE tablename = 'kept'"); got != "postgres" {
		t.Fatalf("source owner = %q", got)
	}
}

// EXC-944 on a real single-host MySQL: the held gzipped dump loads into a NEW database with its trigger, routine and
// event, and an input that is not a dump fails and says so.
//
// Run: go test -tags=integration ./internal/service/ -run TestAHeldMySQLBackupLoadsIntoANewDatabase -v
func TestAHeldMySQLBackupLoadsIntoANewDatabase(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	projectID := fmt.Sprintf("it-myr-%d", time.Now().UnixNano()%1_000_000)
	mysqlProv := provisioner.NewDockerMySQLProvisioner(docker)
	result, err := mysqlProv.Provision(ctx, domain.ProvisioningRequest{ProjectName: projectID, DBType: domain.MySQL, DatabaseName: "shop"},
		config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}, func(domain.ProvisioningStage) {})
	t.Cleanup(func() { _ = mysqlProv.RemoveData(context.Background(), projectID) })
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	rootSQL := func(database, statements string) string {
		client := mysqlRootBatch()
		if database != "" {
			client = append(client, database)
		}
		out, err := docker.ExecInContainerStdin(ctx, result.Namespace, client, statements)
		if err != nil {
			t.Fatalf("mysql %s: %v: %s", database, err, out)
		}
		return out
	}
	rootSQL("shop", heldMySQLSeed)
	streamer := NewContainerDumpStreamer(NewDockerStreamer(docker.RawClient()))
	f := newHeldFixture(t, true)
	f.writer.SetDumpStreamer(domain.ModeDocker, streamer)
	source := heldMySQLInstance(domain.ModeDocker)
	source.Namespace, source.DatabaseName = result.Namespace, "shop"
	if err := f.writer.Write(ctx, source); err != nil {
		t.Fatal(err)
	}
	rootSQL("", "CREATE DATABASE restored")
	target := heldMySQLInstance(domain.ModeDocker)
	target.Namespace, target.DatabaseName = result.Namespace, "restored"
	load := func(body []byte, mark string) (string, error) {
		var out bytes.Buffer
		err := streamer.LoadDump(ctx, target, heldMySQLDumpFormat.restore(target, mark), bytes.NewReader(body), &out)
		return out.String(), err
	}

	if _, err := load([]byte("this is not gzip"), "m1"); err == nil {
		t.Fatal("a load of something that is not a dump must fail")
	}
	out, err := load(f.uploader.body, "m2")
	if err != nil || out != "m2" {
		t.Fatalf("out %q err %v: the command prints its mark only on success", out, err)
	}
	got := rootSQL("restored", `SELECT COUNT(*) FROM kept;
SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema = 'restored';
SELECT COUNT(*) FROM information_schema.routines WHERE routine_schema = 'restored';
SELECT COUNT(*) FROM information_schema.events WHERE event_schema = 'restored';`)
	if strings.Fields(got)[0] != "2000" || strings.Join(strings.Fields(got)[1:], ",") != "1,1,1" {
		t.Fatalf("rows, trigger, routine and event come back: %q", got)
	}
	if shop := rootSQL("shop", "SELECT COUNT(*) FROM kept"); strings.Fields(shop)[0] != "2000" {
		t.Fatalf("the source database is untouched: %q", shop)
	}
}
