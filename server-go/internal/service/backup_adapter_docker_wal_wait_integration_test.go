//go:build integration

package service

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil"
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
		t.Skipf("no docker daemon available: %v", err)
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
