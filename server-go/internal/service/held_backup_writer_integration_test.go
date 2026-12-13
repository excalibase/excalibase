//go:build integration

package service

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-944 on a real single-host engine: the held dump restores with pg_restore, and a dump that fails or
// outgrows the cap is recorded FAILED with no object stored.
//
// Run: go test -tags=integration ./internal/service/ -run TestAHeldBackupOfARealDatabase -v
func TestAHeldBackupOfARealDatabase(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	pg := startRolePostgresImage(t, testimages.Postgres17)
	pg.psql(t, "CREATE TABLE kept (id int PRIMARY KEY, note text); INSERT INTO kept SELECT g, md5(random()::text) FROM generate_series(1, 2000) g")
	streamer := NewContainerDumpStreamer(NewDockerStreamer(docker.RawClient()))
	write := func(t *testing.T, database string, maxBytes int64) *heldFixture {
		f := newHeldFixture(t, true)
		f.writer.SetDumpStreamer(domain.ModeDocker, streamer)
		f.writer.SetMaxBytes(maxBytes)
		inst := heldTestInstance(domain.ModeDocker)
		inst.Namespace, inst.DatabaseName = pg.container.GetContainerID(), database
		if err := f.writer.Write(context.Background(), inst); err != nil {
			t.Fatal(err)
		}
		return f
	}

	t.Run("a whole dump restores", func(t *testing.T) {
		f := write(t, "app", DefaultHeldBackupMaxBytes)
		if record := f.records.only(t); record.status != "COMPLETED" || record.size != int64(len(f.uploader.body)) {
			t.Fatalf("a whole dump completes: %+v", record)
		}
		if out := restoreHeldDump(t, pg, f.uploader.body); !strings.Contains(out, "rows=2000") {
			t.Fatalf("the restored table has every row: %s", out)
		}
	})
	t.Run("a pg_dump that fails stores nothing", func(t *testing.T) {
		write(t, "no_such_database", DefaultHeldBackupMaxBytes).failedWithNoObject(t, "pg_dump")
	})
	t.Run("a dump over the cap stores nothing", func(t *testing.T) {
		write(t, "app", 4096).failedWithNoObject(t, "size cap")
	})
}

// restoreHeldDump loads the dump into a new database with pg_restore and returns its row count of kept.
func restoreHeldDump(t *testing.T, pg *rolePostgres, dump []byte) string {
	t.Helper()
	ctx := context.Background()
	if err := pg.container.CopyToContainer(ctx, dump, "/tmp/held.dump", 0o644); err != nil {
		t.Fatal(err)
	}
	pg.psql(t, "CREATE DATABASE restored")
	var out string
	for _, argv := range [][]string{
		{"pg_restore", "-U", "postgres", "-d", "restored", "--exit-on-error", "/tmp/held.dump"},
		{"psql", "-U", "postgres", "-d", "restored", "-tAc", "SELECT 'rows=' || count(*) FROM kept"},
	} {
		code, body, err := containerexec.Run(ctx, pg.container, argv)
		if err != nil || code != 0 {
			t.Fatalf("%s: exit %d %v: %s", argv[0], code, err, body)
		}
		out = body
	}
	return out
}

// EXC-944 on a real single-host engine: a project scheduled for deletion has its database container stopped at
// once, and the removal's held backup, run when the grace ends, starts it again and dumps it. Without the start
// the dump fails with "container ... is not running", as the v1.10.0 release candidate did.
//
// Run: go test -tags=integration ./internal/service/ -run TestAHeldBackupOfAStoppedDatabase -v
func TestAHeldBackupOfAStoppedDatabase(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	pg := startRolePostgresImage(t, testimages.Postgres17)
	pg.psql(t, "CREATE TABLE kept (id int PRIMARY KEY, note text); INSERT INTO kept SELECT g, md5(random()::text) FROM generate_series(1, 2000) g")
	ctx := context.Background()
	container := pg.container.GetContainerID()
	pauser := provisioner.NewDockerPostgreSQLProvisioner(docker)
	if err := pauser.Pause(ctx, container, heldTestDatabase); err != nil {
		t.Fatalf("stop the database as the deletion does: %v", err)
	}
	if stopped, err := pauser.WorkloadStopped(ctx, container, heldTestDatabase); err != nil || !stopped {
		t.Fatalf("the database is stopped before the sweep: %v %v", stopped, err)
	}
	streamer := NewContainerDumpStreamer(NewDockerStreamer(docker.RawClient()))
	inst := heldTestInstance(domain.ModeDocker)
	inst.Namespace, inst.DatabaseName = container, "app"

	t.Run("without the start the dump fails", func(t *testing.T) {
		f := newHeldFixture(t, true)
		f.writer.SetDumpStreamer(domain.ModeDocker, streamer)
		if err := f.writer.Write(ctx, inst); err != nil {
			t.Fatal(err)
		}
		f.failedWithNoObject(t, "pg_dump")
	})
	t.Run("with the start the dump of the stopped database restores", func(t *testing.T) {
		f := newHeldFixture(t, true)
		f.writer.SetDumpStreamer(domain.ModeDocker, streamer)
		pauses := NewPauseService(PauseServiceConfig{Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeDocker: pauser}})
		f.writer.SetStarter(pauses)
		if err := f.writer.Write(ctx, inst); err != nil {
			t.Fatal(err)
		}
		if record := f.records.only(t); record.status != "COMPLETED" {
			t.Fatalf("a stopped database's held backup completes: %+v", record)
		}
		if out := restoreHeldDump(t, pg, f.uploader.body); !strings.Contains(out, "rows=2000") {
			t.Fatalf("the restored table has every row: %s", out)
		}
	})
}
