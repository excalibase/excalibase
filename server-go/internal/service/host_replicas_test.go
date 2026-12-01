package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

const sweepLeaderKey int64 = 99

// twoLeaderships are two replicas' views of one standing claim over one
// platform database: only the first to ask leads.
func twoLeaderships() (first, second *Leadership) {
	source := locktest.NewSource()
	return NewLeadership(source.Lock(sweepLeaderKey)), NewLeadership(source.Lock(sweepLeaderKey))
}

// EXC-914: two replicas on one host sweep the same projects. Only the leader
// may back them up, or each project is dumped twice per interval.
func TestOnlyTheLeadingReplicaRunsTheHostMySQLBackupSweep(t *testing.T) {
	f := newHostBackupFixture(t)
	first, second := twoLeaderships()
	NewHostMySQLBackupSweep(f.adapter, f.adapter.instances, first).Sweep(context.Background())
	f.tick(7 * time.Hour)
	NewHostMySQLBackupSweep(f.adapter, f.adapter.instances, second).Sweep(context.Background())
	if runs := f.keys("backups/p1/mysql/runs/"); len(runs) != 2 {
		t.Fatalf("two replicas swept and the project has %v, want the leader's one run (2 objects)", runs)
	}
}

func TestOnlyTheLeadingReplicaRunsTheHostMySQLBinlogSweep(t *testing.T) {
	f := newShipFixture(t)
	f.tick(time.Minute)
	f.commit()
	first, second := twoLeaderships()
	NewHostMySQLBinlogSweep(f.adapter, f.adapter.instances, second).Sweep(context.Background())
	shipped := f.keys("backups/p1/mysql/binlogs/" + serverA + "/shipped.json")
	if len(shipped) != 1 {
		t.Fatalf("the first replica to ask should lead and ship: %v", f.keys("backups/"))
	}
	f.tick(time.Minute)
	f.commit()
	before := len(f.keys("backups/p1/"))
	NewHostMySQLBinlogSweep(f.adapter, f.adapter.instances, first).Sweep(context.Background())
	if after := len(f.keys("backups/p1/")); after != before {
		t.Fatalf("a replica that does not lead shipped binlogs: %d objects, was %d", after, before)
	}
}

func TestOnlyTheLeadingReplicaRunsTheHostWALSweep(t *testing.T) {
	adapter, store, _, uploader, _ := setupDockerAdapter(t)
	adapter.SetDockerClient(&fakeDockerClientForAdapter{walArchive: map[string][]byte{segment: []byte("w")}})
	on := true
	_ = store.Create(&domain.DatabaseInstance{ProjectID: "live", OrgID: "org", Namespace: "live", Status: "ACTIVE",
		DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, BackupEnabled: &on})
	leads, follows := twoLeaderships()
	if ok, err := leads.IsLeader(context.Background()); !ok || err != nil {
		t.Fatalf("the first replica should lead: %v %v", ok, err)
	}
	NewHostPostgresWALSweep(adapter, store, follows).Sweep(context.Background())
	if len(uploader.objects) != 0 {
		t.Fatalf("a replica that does not lead shipped WAL: %v", uploader.objects)
	}
	NewHostPostgresWALSweep(adapter, store, leads).Sweep(context.Background())
	if len(uploader.objects) != 1 {
		t.Fatalf("the leader did not ship: %v", uploader.objects)
	}
}

type lostSession struct{}

func (lostSession) IsLeader(context.Context) (bool, error) { return false, errors.New("session lost") }

func TestAHostSweepThatCannotProveItLeadsDoesNotRun(t *testing.T) {
	f := newHostBackupFixture(t)
	NewHostMySQLBackupSweep(f.adapter, f.adapter.instances, lostSession{}).Sweep(context.Background())
	if runs := f.keys("backups/p1/mysql/runs/"); len(runs) != 0 {
		t.Fatalf("a sweep with no leadership ran: %v", runs)
	}
}

// secondReplica is another process on the host: its own adapter over the same
// containers and bucket, sharing only the platform database.
func secondReplica(f *hostBackupFixture) *HostMySQLBackupAdapter {
	return NewHostMySQLBackupAdapter(HostMySQLBackupAdapterConfig{
		Docker: f.engine, MySQL: f.adapter.mysql, Streamer: f.streamer, Uploader: f.store, Records: f.records,
		Bucket: hostBucket, KeyPrefix: "backups/", Instances: f.adapter.instances,
	})
}

// EXC-914: a manual backup on one replica waits for a restore or backup of the
// same project on another, as two runs in one process always did.
func TestAHostMySQLRunWaitsForAnotherReplicasRun(t *testing.T) {
	f := newHostBackupFixture(t)
	other := secondReplica(f)
	locks := locktest.NewSource()
	f.adapter.SetRunLock(locks.Lock)
	other.SetRunLock(locks.Lock)

	unlock, err := f.adapter.lock(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		release, err := other.lock(context.Background(), "p1")
		if err == nil {
			release()
		}
		got <- err
	}()
	select {
	case <-got:
		t.Fatal("the second replica ran while the first held the project")
	case <-time.After(250 * time.Millisecond):
	}
	unlock()
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second replica never ran once the first finished")
	}
	if locks.Holders() != 0 {
		t.Errorf("%d locks still held", locks.Holders())
	}
}

func TestAHostMySQLRunGivesUpWhenTheOtherReplicaNeverFinishes(t *testing.T) {
	f := newHostBackupFixture(t)
	other := secondReplica(f)
	locks := locktest.NewSource()
	f.adapter.SetRunLock(locks.Lock)
	other.SetRunLock(locks.Lock)
	previous := hostMySQLRunLockWait
	hostMySQLRunLockWait = 50 * time.Millisecond
	t.Cleanup(func() { hostMySQLRunLockWait = previous })

	unlock, err := f.adapter.lock(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.lock(context.Background(), "p1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the wait to run out", err)
	}
	unlock()
	release, err := other.lock(context.Background(), "p1")
	if err != nil {
		t.Fatalf("a run after the refusal: %v", err)
	}
	release()
}

func TestHostMySQLRunsOfOtherProjectsDoNotWaitForEachOther(t *testing.T) {
	f := newHostBackupFixture(t)
	f.adapter.SetRunLock(locktest.NewSource().Lock)
	one, err := f.adapter.lock(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	defer one()
	two, err := f.adapter.lock(context.Background(), "p2")
	if err != nil {
		t.Fatal(err)
	}
	two()
}

// leadsAlways is the leader of a test that is not about leadership.
type leadsAlways struct{}

func (leadsAlways) IsLeader(context.Context) (bool, error) { return true, nil }

// A sweep with no leader refuses to run: a loop that cannot prove it leads
// does not run, as with leader_lock.go's noLeader.
func TestAHostSweepWithNoLeaderDoesNotRun(t *testing.T) {
	f := newHostBackupFixture(t)
	NewHostMySQLBackupSweep(f.adapter, f.adapter.instances, nil).Sweep(context.Background())
	if runs := f.keys("backups/p1/mysql/runs/"); len(runs) != 0 {
		t.Fatalf("a backup sweep with no leader ran: %v", runs)
	}
	g := newShipFixture(t)
	g.tick(time.Minute)
	g.commit()
	NewHostMySQLBinlogSweep(g.adapter, g.adapter.instances, nil).Sweep(context.Background())
	if keys := g.keys("backups/p1/mysql/binlogs/" + serverA + "/shipped.json"); len(keys) != 0 {
		t.Fatalf("a binlog sweep with no leader shipped: %v", keys)
	}
	adapter, store, _, uploader, _ := setupDockerAdapter(t)
	adapter.SetDockerClient(&fakeDockerClientForAdapter{walArchive: map[string][]byte{segment: []byte("w")}})
	on := true
	_ = store.Create(&domain.DatabaseInstance{ProjectID: "live", OrgID: "org", Namespace: "live", Status: "ACTIVE",
		DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, BackupEnabled: &on})
	NewHostPostgresWALSweep(adapter, store, nil).Sweep(context.Background())
	if len(uploader.objects) != 0 {
		t.Fatalf("a WAL sweep with no leader shipped: %v", uploader.objects)
	}
}
