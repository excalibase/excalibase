//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1284 on real engines: after an in-place restore, a later moment is restored from the database that was
// live then, and the history before the restore is still there.

type hostAdapter interface {
	InPlaceCluster
	Restore(ctx context.Context, source *domain.DatabaseInstance, req domain.RestoreRequest) (*domain.ProvisioningResponse, error)
	List(ctx context.Context, inst *domain.DatabaseInstance) ([]BackupRef, error)
}

type restoredHistory struct {
	ctx      func() context.Context
	adapter  hostAdapter
	world    *inPlaceWorld
	restorer *InPlaceRestore
	project  string
	insert   func(id int)
	// rows reads the ids stored in the database of projectID.
	rows func(projectID string) map[int]bool
	// ship sends what the database has written to the backup store.
	ship   func(source *domain.DatabaseInstance)
	remove func(projectID string)
	// settle is how long after a backup a moment can be restored.
	settle time.Duration
	copies int
}

func (h *restoredHistory) source(t *testing.T) *domain.DatabaseInstance {
	t.Helper()
	inst, err := h.world.instances.FindByProjectID(h.project)
	if err != nil || inst == nil {
		t.Fatalf("project row: %v", err)
	}
	return inst
}

// moment is a time between what was written before the call and what is written after it.
func moment() time.Time {
	time.Sleep(1500 * time.Millisecond)
	now := time.Now().Truncate(time.Second)
	time.Sleep(1500 * time.Millisecond)
	return now
}

// momentAfterBackup is a moment for writes that follow a backup.
func (h *restoredHistory) momentAfterBackup() time.Time {
	time.Sleep(h.settle)
	return moment()
}

func (h *restoredHistory) restoreInPlace(t *testing.T, to time.Time) {
	t.Helper()
	// The sweeps have sent what was written by the time a customer asks.
	h.ship(h.source(t))
	req := domain.RestoreRequest{Mode: domain.RestoreModeInPlace, ConfirmReplace: true, TargetTime: &domain.ZonedTime{Time: to}}
	if err := h.restorer.Restore(h.ctx(), h.adapter, h.project, req); err != nil {
		t.Fatalf("restore in place to %s: %v", to.Format(time.TimeOnly), err)
	}
}

// requireNewBackup waits for a backup of the database a restore has just built.
func (h *restoredHistory) requireNewBackup(t *testing.T) {
	t.Helper()
	after := time.Now().Add(-time.Second).UTC().Truncate(time.Second)
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		listed, err := h.adapter.List(h.ctx(), h.source(t))
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(listed, func(b BackupRef) bool {
			at, err := time.Parse(time.RFC3339, b.StartedAt)
			return err == nil && b.Status == "COMPLETED" && !at.Before(after)
		}) {
			return
		}
		time.Sleep(time.Second)
	}
	t.Error("no backup of the restored database was taken after the in-place restore")
}

func (h *restoredHistory) copyAt(to time.Time) (string, error) {
	h.copies++
	copyID := fmt.Sprintf("%s-c%d", h.project, h.copies)
	inst, err := h.world.instances.FindByProjectID(h.project)
	if err != nil {
		return "", err
	}
	_, err = h.adapter.Restore(h.ctx(), inst, domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: to},
		TargetProjectID: copyID, NewProjectName: "copy"})
	return copyID, err
}

func (h *restoredHistory) requireAt(t *testing.T, what string, to time.Time, want ...int) {
	t.Helper()
	started := time.Now()
	copyID, err := h.copyAt(to)
	t.Cleanup(func() { h.remove(copyID) })
	if err != nil {
		t.Errorf("%s: a copy at %s failed after %s: %v", what, to.Format(time.TimeOnly), time.Since(started).Round(time.Second), err)
		return
	}
	got := slices.Sorted(maps.Keys(h.rows(copyID)))
	if !slices.Equal(got, want) {
		t.Errorf("%s: a copy at %s holds %v, want %v", what, to.Format(time.TimeOnly), got, want)
	}
	h.remove(copyID)
}

// run is the history: 1, then 2 and 7; back to after 1; then 3 and 4; back to after 3.
func (h *restoredHistory) run(t *testing.T) {
	t.Helper()
	if _, err := h.adapter.TakeSafetyBackup(h.ctx(), h.source(t)); err != nil {
		t.Fatalf("first backup: %v", err)
	}
	h.insert(1)
	afterOne := h.momentAfterBackup()
	h.insert(2)
	afterTwo := moment()
	// Recovery stops at the first change after the moment asked for, so there has to be one.
	h.insert(7)

	h.restoreInPlace(t, afterOne)
	h.requireNewBackup(t)
	h.insert(3)
	afterThree := h.momentAfterBackup()
	h.insert(4)
	h.ship(h.source(t))
	h.requireAt(t, "after the restore", afterThree, 1, 3)
	h.requireAt(t, "before the restore", afterTwo, 1, 2)

	h.restoreInPlace(t, afterThree)
	h.requireNewBackup(t)
	h.insert(5)
	afterFive := h.momentAfterBackup()
	h.insert(6)
	h.ship(h.source(t))
	h.requireAt(t, "after the second restore", afterFive, 1, 3, 5)
	h.requireAt(t, "between the restores", afterThree, 1, 3)
	h.requireAt(t, "before both restores", afterTwo, 1, 2)
}

func TestARestoreToAMomentFollowsTheLiveHistory_Postgres(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		t.Run(fmt.Sprintf("documentdb=%v", documentDB), func(t *testing.T) { postgresRestoreHistory(t, documentDB, 0) })
	}
}

// The same history on a disk that archives a closed segment well after pg_switch_wal has answered: what the store
// is told to hold must still hold it.
func TestARestoreToAMomentFollowsAHistoryArchivedLate_Postgres(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		t.Run(fmt.Sprintf("documentdb=%v", documentDB), func(t *testing.T) { postgresRestoreHistory(t, documentDB, 2) })
	}
}

// requireStored fails the test when the store holds no copy of a WAL segment.
func requireStored(t *testing.T, store *fakeS3Uploader, segment string) {
	t.Helper()
	objects, err := store.List(t.Context(), "it", "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(objects, func(o S3Object) bool { return strings.HasSuffix(o.Key, "/wals/"+segment+".gz") }) {
		t.Errorf("shipped, yet the store has no segment %s", segment)
	}
}

// delayArchiving puts a wait in front of the database's own archive_command, and returns once it is in force.
func delayArchiving(t *testing.T, seconds int, psql func(statement string) (string, error)) {
	t.Helper()
	wait := fmt.Sprintf("sleep %d; ", seconds)
	alter := "SELECT format('ALTER SYSTEM SET archive_command = %L', '" + wait + "' || current_setting('archive_command')) \\gexec\nSELECT pg_reload_conf();\n"
	if out, err := psql(alter); err != nil {
		t.Fatalf("slow the archive: %v: %s", err, out)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		out, err := psql("SHOW archive_command;")
		if err == nil && strings.HasPrefix(out, wait) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the slow archive_command is not in force: %v: %s", err, out)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func postgresRestoreHistory(t *testing.T, documentDB bool, archiveDelay int) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	project := fmt.Sprintf("it-rh-%d", time.Now().UnixNano()%1_000_000)
	prov := provisioner.NewDockerPostgreSQLProvisioner(docker)
	plan := config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}
	remove := func(id string) {
		_ = docker.RemoveContainer(context.Background(), provisioner.DocumentDBGatewayName(id))
		_ = prov.Deprovision(context.Background(), provisioner.DatabaseContainerName(id), id)
	}
	t.Cleanup(func() { remove(project) })
	result, err := prov.Provision(ctx, domain.ProvisioningRequest{ProjectName: project, DBType: domain.PostgreSQL, PostgresVersion: "17",
		DocumentDB: documentDB, Backup: &domain.BackupSettings{Enabled: true}}, plan, func(domain.ProvisioningStage) {})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	database, setup := result.DatabaseName, "CREATE TABLE written (id int PRIMARY KEY);"
	if documentDB {
		database, setup = config.DocumentDBDatabase, `SELECT documentdb_api.create_collection('shop', 'written');`
	}
	psql := func(container, statement string) (string, error) {
		return docker.ExecInContainerStdin(ctx, container, []string{"psql", "-U", "postgres", "-d", database, "-tAqX", "-v", "ON_ERROR_STOP=1", "-f", "-"}, statement)
	}
	if out, err := psql(result.Namespace, setup); err != nil {
		t.Fatalf("setup: %v: %s", err, out)
	}
	if archiveDelay > 0 {
		delayArchiving(t, archiveDelay, func(statement string) (string, error) { return psql(result.Namespace, statement) })
	}
	world, restorer := newInPlaceWorld(t, &domain.DatabaseInstance{ProjectID: project, OrgID: "org", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeDocker, Tier: domain.Standard, Status: string(domain.StatusActive), Namespace: result.Namespace,
		DatabaseName: result.DatabaseName, Username: result.Username, PostgresVersion: "17", DocumentDB: documentDB,
		StorageSize: "50Gi", BackupEnabled: boolPtr(true)})
	store := newFakeS3Uploader()
	adapter := NewDockerBackupAdapter(DockerBackupAdapterConfig{Runner: newRealDockerRunnerForTest(t), Uploader: store,
		Records: &fakeBackupRecordStore{}, Bucket: "it", Instances: world.instances})
	adapter.SetDockerClient(docker)
	adapter.SetStreamer(NewDockerStreamer(docker.RawClient()))
	adapter.SetRestorePlanSource(&fakeRestorePlans{plan: RestorePlan{Tier: domain.Standard, Config: plan}})
	adapter.SetProjectRegistrar(&fakeRegistrar{store: world.instances})
	adapter.SetDatabaseProbe(alwaysAnswers{})
	adapter.SetRestoreReadyTimeout(5 * time.Minute)

	insert := postgresInsert(documentDB, psql)
	stored := postgresStored(t, documentDB, psql)
	h := &restoredHistory{ctx: func() context.Context { return ctx }, adapter: adapter, world: world, restorer: restorer, project: project, remove: remove,
		rows: func(id string) map[int]bool { return stored(provisioner.DatabaseContainerName(id)) },
		ship: func(source *domain.DatabaseInstance) {
			container := provisioner.DatabaseContainerName(source.ProjectID)
			segment, err := psql(container, "SELECT pg_walfile_name(pg_current_wal_lsn());")
			if err != nil {
				t.Fatalf("name the segment: %v: %s", err, segment)
			}
			if err := adapter.RefreshWALArchive(ctx, source); err != nil {
				t.Fatalf("ship: %v", err)
			}
			// Looked at now: a later pass may carry a segment this one left behind, and hide that it did.
			requireStored(t, store, strings.TrimSpace(segment))
		}}
	h.insert = func(id int) {
		if err := insert(provisioner.DatabaseContainerName(project), id); err != nil {
			t.Fatalf("insert %d: %v", id, err)
		}
	}
	h.run(t)

	// A moment after the last change cannot be reached: the answer comes soon and says so.
	h.ship(h.source(t))
	time.Sleep(5 * time.Second)
	started := time.Now()
	copyID, err := h.copyAt(time.Now().Add(-time.Second))
	t.Cleanup(func() { remove(copyID) })
	if !errors.Is(err, ErrRestoreTargetNotReached) || time.Since(started) > 2*time.Minute {
		t.Errorf("a moment nothing was written after: answered %v after %s", err, time.Since(started).Round(time.Second))
	}
}

func TestARestoreToAMomentFollowsTheLiveHistory_MySQL(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	project := fmt.Sprintf("it-rhm-%d", time.Now().UnixNano()%1_000_000)
	mysqlProv := provisioner.NewDockerMySQLProvisioner(docker)
	plan := config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}
	remove := func(id string) { _ = mysqlProv.RemoveData(context.Background(), id) }
	t.Cleanup(func() { remove(project) })
	result, err := mysqlProv.Provision(ctx, domain.ProvisioningRequest{ProjectName: project, DBType: domain.MySQL, DatabaseName: "shop"}, plan, func(domain.ProvisioningStage) {})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	root := func(id, statement string) (string, error) {
		return docker.ExecInContainerStdin(ctx, provisioner.MySQLContainerName(id), mysqlRootBatch(), statement)
	}
	if out, err := root(project, "CREATE TABLE shop.written (id INT PRIMARY KEY);"); err != nil {
		t.Fatalf("setup: %v: %s", err, out)
	}
	world, restorer := newInPlaceWorld(t, &domain.DatabaseInstance{ProjectID: project, OrgID: "org1", DBType: domain.MySQL,
		DeploymentMode: domain.ModeDocker, Tier: domain.Free, Status: string(domain.StatusActive), Namespace: result.Namespace,
		Host: result.Host, DatabaseName: "shop", MySQLVersion: config.DefaultMySQLVersion(), BackupEnabled: boolPtr(true)})
	adapter := NewHostMySQLBackupAdapter(HostMySQLBackupAdapterConfig{
		Docker: docker, MySQL: mysqlProv, Streamer: NewDockerStreamer(docker.RawClient()), Uploader: newFakeS3Uploader(),
		Records: &fakeBackupRecordStore{}, Bucket: "it", KeyPrefix: "backups/", Instances: world.instances,
	})
	adapter.SetRestorePlanSource(&fakeRestorePlans{plan: RestorePlan{Tier: domain.Free, Config: plan}})
	adapter.SetProjectRegistrar(&fakeRegistrar{store: world.instances})
	adapter.SetDatabaseProbe(alwaysAnswers{})

	h := &restoredHistory{ctx: func() context.Context { return ctx }, adapter: adapter, world: world, restorer: restorer, project: project, remove: remove,
		// A time is restored only once it is well after the backup.
		settle: storeClockSlack + 2*time.Second,
		insert: func(id int) {
			if out, err := root(project, fmt.Sprintf("INSERT INTO shop.written VALUES (%d);", id)); err != nil {
				t.Fatalf("insert %d: %v: %s", id, err, out)
			}
		},
		rows: func(id string) map[int]bool {
			out, err := root(id, "SELECT id FROM shop.written;")
			if err != nil {
				t.Fatalf("read the rows: %v: %s", err, out)
			}
			return storedIDs(out)
		},
		ship: func(source *domain.DatabaseInstance) {
			if err := adapter.ShipBinlogs(ctx, source); err != nil {
				t.Fatalf("ship: %v", err)
			}
		}}
	h.run(t)
}
