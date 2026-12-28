//go:build integration

package service

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// EXC-1284: Postgres archives a closed segment some time after pg_switch_wal answers. What the store is told to
// hold has to hold the segment that was just closed.

type shippingPostgres struct {
	id       string
	password string
	adapter  *DockerBackupAdapter
	uploader *fakeS3Uploader
	inst     *domain.DatabaseInstance
}

func newShippingPostgres(t *testing.T, archiveCommand string) *shippingPostgres {
	t.Helper()
	ctx := t.Context()
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatalf("no docker daemon available: %v", err)
	}
	password := testutil.FixturePassword("pg-wal-wait")
	_, id := startArchivingPostgres(ctx, t, password)
	uploader := newFakeS3Uploader()
	adapter := NewDockerBackupAdapter(DockerBackupAdapterConfig{Runner: newRealDockerRunnerForTest(t), Uploader: uploader,
		Records: &fakeBackupRecordStore{}, Bucket: "it"})
	adapter.SetDockerClient(docker)
	adapter.SetStreamer(NewDockerStreamer(docker.RawClient()))
	s := &shippingPostgres{id: id, password: password, adapter: adapter, uploader: uploader,
		inst: &domain.DatabaseInstance{ProjectID: "wal-wait", Namespace: id, DatabaseName: "app", PostgresVersion: "17",
			DeploymentMode: domain.ModeDocker}}
	s.sql(t, "CREATE TABLE written (id int)")
	s.sql(t, "SELECT pg_switch_wal()")
	s.sql(t, "ALTER SYSTEM SET archive_command = '"+archiveCommand+"'")
	s.sql(t, "SELECT pg_reload_conf()")
	return s
}

func (s *shippingPostgres) sql(t *testing.T, statement string) string {
	t.Helper()
	out, err := dockerExecPSQLQuery(t.Context(), s.id, s.password, statement)
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return strings.TrimSpace(out)
}

// write stores a row and names the segment that holds it.
func (s *shippingPostgres) write(t *testing.T) string {
	t.Helper()
	s.sql(t, "INSERT INTO written VALUES (1)")
	return s.sql(t, "SELECT pg_walfile_name(pg_current_wal_lsn())")
}

func (s *shippingPostgres) requireShipped(t *testing.T, segment string) {
	t.Helper()
	objects, err := s.uploader.List(t.Context(), "it", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, object := range objects {
		if strings.HasSuffix(object.Key, "/wals/"+segment+".gz") {
			return
		}
	}
	t.Errorf("segment %s is not in the store, which holds %v", segment, objects)
}

const slowArchive = "sleep 4; cp %p /walarchive/%f.part && mv /walarchive/%f.part /walarchive/%f"

const goodArchive = "cp %p /walarchive/%f.part && mv /walarchive/%f.part /walarchive/%f"

func TestRefreshWALArchiveShipsTheSegmentItClosed(t *testing.T) {
	s := newShippingPostgres(t, slowArchive)
	segment := s.write(t)
	if err := s.adapter.RefreshWALArchive(t.Context(), s.inst); err != nil {
		t.Fatalf("RefreshWALArchive: %v", err)
	}
	s.requireShipped(t, segment)
	if err := s.adapter.archiving(t.Context(), s.inst); err != nil {
		t.Errorf("a database that archives: %v", err)
	}

	// A database that wrote nothing since has nothing to wait for, the archiver's statistics reset or not.
	s.sql(t, "SELECT pg_stat_reset_shared('archiver')")
	started := time.Now()
	if err := s.adapter.RefreshWALArchive(t.Context(), s.inst); err != nil || time.Since(started) > 30*time.Second {
		t.Errorf("a quiet database: answered %v after %s", err, time.Since(started))
	}
}

func TestRefreshWALArchiveSaysWhenArchivingIsBroken(t *testing.T) {
	s := newShippingPostgres(t, "false")
	s.adapter.walArchived = provisioner.NewPoller(100*time.Millisecond, 3*time.Second)
	s.write(t)
	started := time.Now()
	err := s.adapter.RefreshWALArchive(t.Context(), s.inst)
	if !errors.Is(err, ErrWALNotArchived) || time.Since(started) > 30*time.Second {
		t.Errorf("broken archiving: answered %v after %s", err, time.Since(started))
	}
	if err := s.adapter.archiving(t.Context(), s.inst); !errors.Is(err, errCannotArchive) {
		t.Errorf("broken archiving, as the sweep asks: %v", err)
	}
}

// The backup a pause, a deletion and a restore in place start with: what it ships holds what was written.
func TestManualBackupShipsTheSegmentItEndedIn(t *testing.T) {
	s := newShippingPostgres(t, slowArchive)
	segment := s.write(t)
	started := time.Now()
	if _, err := s.adapter.TriggerManual(t.Context(), s.inst); err != nil {
		t.Fatalf("TriggerManual: %v", err)
	}
	s.requireShipped(t, segment)
	// A backup ends on a segment boundary with nothing written after it: there is nothing to sit out.
	if took := time.Since(started); took > time.Minute {
		t.Errorf("the backup took %s", took)
	}
}

// A restore in place removes the database only once the store holds its last WAL.
func TestShippingTheLastWALRefusesWhatIsNotArchived(t *testing.T) {
	s := newShippingPostgres(t, "false")
	s.adapter.walArchived = provisioner.NewPoller(100*time.Millisecond, 3*time.Second)
	s.write(t)
	docker, err := s.adapter.dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.adapter.shipLastWAL(t.Context(), docker, s.inst); !errors.Is(err, ErrWALNotArchived) {
		t.Errorf("broken archiving: the database may be removed, answered %v", err)
	}
}

// A database that is stopped closes no segment: what it archived is shipped and the answer comes at once.
func TestRefreshWALArchiveOfAStoppedDatabaseDoesNotWait(t *testing.T) {
	s := newShippingPostgres(t, "false")
	s.write(t)
	docker, err := s.adapter.dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	if err := docker.StopContainer(t.Context(), s.id); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	err = s.adapter.RefreshWALArchive(t.Context(), s.inst)
	if !errors.Is(err, errWALNotSwitched) || time.Since(started) > 30*time.Second {
		t.Errorf("a stopped database: answered %v after %s", err, time.Since(started))
	}
	s.requireShipped(t, "000000010000000000000001")
}

// Postgres may be unable to write the status file that says a segment waits: that is not the segment archived.
func TestRefreshWALArchiveDoesNotCountAMissingStatusFileAsArchived(t *testing.T) {
	s := newShippingPostgres(t, "cp %p /walarchive/%f.part && mv /walarchive/%f.part /walarchive/%f")
	// Recycled segments, and their status files, are not waited for.
	s.write(t)
	if err := s.adapter.RefreshWALArchive(t.Context(), s.inst); err != nil {
		t.Fatalf("RefreshWALArchive: %v", err)
	}
	s.sql(t, "CHECKPOINT")
	s.sql(t, "CHECKPOINT")
	if err := s.adapter.RefreshWALArchive(t.Context(), s.inst); err != nil {
		t.Fatalf("after a checkpoint: %v", err)
	}
	status := "/var/lib/postgresql/data/pg_wal/archive_status"
	if out, err := exec.Command("docker", "exec", "-u", "0", s.id, "sh", "-c", "chown root "+status+" && chmod 755 "+status).CombinedOutput(); err != nil {
		t.Fatalf("close archive_status: %v: %s", err, out)
	}
	s.adapter.walArchived = provisioner.NewPoller(100*time.Millisecond, 3*time.Second)
	segment := s.write(t)
	if err := s.adapter.RefreshWALArchive(t.Context(), s.inst); !errors.Is(err, ErrWALNotArchived) {
		t.Errorf("no status file for %s: answered %v", segment, err)
	}
}

// With archive_mode off nothing is ever archived: said at once.
func TestRefreshWALArchiveOfADatabaseThatDoesNotArchive(t *testing.T) {
	s := newShippingPostgres(t, "false")
	s.sql(t, "ALTER SYSTEM SET archive_mode = 'off'")
	if out, err := exec.Command("docker", "restart", s.id).CombinedOutput(); err != nil {
		t.Fatalf("restart: %v: %s", err, out)
	}
	deadline := time.Now().Add(time.Minute)
	for _, err := dockerExecPSQLQuery(t.Context(), s.id, s.password, "SELECT 1"); err != nil; _, err = dockerExecPSQLQuery(t.Context(), s.id, s.password, "SELECT 1") {
		if time.Now().After(deadline) {
			t.Fatalf("postgres did not come back: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.write(t)
	started := time.Now()
	err := s.adapter.RefreshWALArchive(t.Context(), s.inst)
	if !errors.Is(err, ErrWALNotArchived) || time.Since(started) > 30*time.Second {
		t.Errorf("archive_mode off: answered %v after %s", err, time.Since(started))
	}
	if err := s.adapter.archiving(t.Context(), s.inst); !errors.Is(err, errCannotArchive) {
		t.Errorf("archive_mode off, as the sweep asks: %v", err)
	}
}

// A command that hangs fails nothing: its segment just stays waiting. Staff hear of one that has waited long
// with nothing archived since, and of no healthy, new or just repaired database.
func TestTheSweepSeesAHangingArchiveCommand(t *testing.T) {
	s := newShippingPostgres(t, "while [ -e /tmp/hang ]; do sleep 0.2; done; cp %p /walarchive/%f.part && mv /walarchive/%f.part /walarchive/%f")
	s.adapter.archiveStuckAfter = 3 * time.Second
	ask := func() error { return s.adapter.archiving(t.Context(), s.inst) }
	exec := func(command string) {
		if out, err := dockerExec(s.id, command); err != nil {
			t.Fatalf("%s: %v: %s", command, err, out)
		}
	}
	// New: nothing has been archived since the statistics began.
	s.sql(t, "SELECT pg_stat_reset_shared('archiver')")
	time.Sleep(4 * time.Second)
	if err := ask(); err != nil {
		t.Errorf("a new database: %v", err)
	}
	s.write(t)
	s.sql(t, "SELECT pg_switch_wal()")
	time.Sleep(2 * time.Second)
	if err := ask(); err != nil {
		t.Errorf("a healthy database: %v", err)
	}
	exec("touch /tmp/hang")
	s.write(t)
	s.sql(t, "SELECT pg_switch_wal()")
	time.Sleep(5 * time.Second)
	if err := ask(); !errors.Is(err, errCannotArchive) {
		t.Errorf("a command that hangs: %v", err)
	}
	exec("rm /tmp/hang")
	time.Sleep(2 * time.Second)
	if err := ask(); err != nil {
		t.Errorf("just repaired: %v", err)
	}
	time.Sleep(5 * time.Second)
	if err := ask(); err != nil {
		t.Errorf("repaired and quiet: %v", err)
	}
}

func dockerExec(container, command string) (string, error) {
	out, err := exec.Command("docker", "exec", container, "sh", "-c", command).CombinedOutput()
	return string(out), err
}

// Several callers at once, after a load: each answers only once the segment holding the rows is stored.
func TestRefreshWALArchiveFromSeveralCallersAtOnce(t *testing.T) {
	s := newShippingPostgres(t, goodArchive)
	s.sql(t, "INSERT INTO written SELECT generate_series(1, 2000000)")
	segment := s.write(t)
	var callers sync.WaitGroup
	for range 4 {
		callers.Add(1)
		go func() {
			defer callers.Done()
			if err := s.adapter.RefreshWALArchive(t.Context(), s.inst); err != nil {
				t.Errorf("RefreshWALArchive: %v", err)
			}
		}()
	}
	callers.Wait()
	s.requireShipped(t, segment)
}

// A data disk with no room for another segment: nothing says the last one is stored.
func TestShippingTheLastWALOfADatabaseWithAFullDiskRefuses(t *testing.T) {
	s := newFullDiskPostgres(t)
	s.adapter.walArchived = provisioner.NewPoller(200*time.Millisecond, 5*time.Second)
	if out, err := dockerExec(s.id, "dd if=/dev/zero of=/var/lib/postgresql/filler bs=1M 2>/dev/null; truncate -s -12M /var/lib/postgresql/filler"); err != nil {
		t.Fatalf("fill the disk: %v: %s", err, out)
	}
	s.write(t)
	docker, err := s.adapter.dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	if err := endsWithin(t, time.Minute, func() error { return s.adapter.shipLastWAL(context.Background(), docker, s.inst) }); !errors.Is(err, ErrWALNotArchived) {
		t.Errorf("shipLastWAL = %v", err)
	}
}

// newFullDiskPostgres is an archiving database whose data and archive share a small disk of their own.
func newFullDiskPostgres(t *testing.T) *shippingPostgres {
	t.Helper()
	if err := imagepull.EnsureLocal(t.Context(), testimages.Postgres17); err != nil {
		t.Fatal(err)
	}
	password := testutil.FixturePassword("pg-wal-full")
	container, err := containerstart.Start(t.Context(), func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(t.Context(), testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: testimages.Postgres17, Tmpfs: map[string]string{"/var/lib/postgresql": "size=260m"},
				Env:        map[string]string{"POSTGRES_PASSWORD": password, "POSTGRES_DB": "app", "PGDATA": "/var/lib/postgresql/pg"},
				Cmd:        []string{"postgres", "-c", "archive_mode=on", "-c", "wal_level=logical", "-c", "archive_command=false"},
				WaitingFor: wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
			},
			Started: true,
		})
	}, containerstart.Terminate)
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	s := &shippingPostgres{id: container.GetContainerID(), password: password}
	if out, err := exec.Command("docker", "exec", "-u", "0", s.id, "sh", "-c",
		"mkdir /var/lib/postgresql/wa && chown postgres /var/lib/postgresql/wa && ln -s /var/lib/postgresql/wa /walarchive").CombinedOutput(); err != nil {
		t.Fatalf("make the archive: %v: %s", err, out)
	}
	s.sql(t, "CREATE TABLE written (id int)")
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s.uploader = newFakeS3Uploader()
	s.adapter = NewDockerBackupAdapter(DockerBackupAdapterConfig{Uploader: s.uploader, Records: &fakeBackupRecordStore{}, Bucket: "it"})
	s.adapter.SetDockerClient(docker)
	s.adapter.SetStreamer(NewDockerStreamer(docker.RawClient()))
	on := true
	s.inst = &domain.DatabaseInstance{ProjectID: "wal-full", Namespace: s.id, DatabaseName: "app", PostgresVersion: "17",
		DeploymentMode: domain.ModeDocker, BackupEnabled: &on}
	return s
}
