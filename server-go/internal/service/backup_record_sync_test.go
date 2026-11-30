package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	backupDone   = "COMPLETED"
	backupFailed = "FAILED"
)

type syncInstances struct {
	storage.InstanceStore
	all  []*domain.DatabaseInstance
	gone map[string]bool
}

func (s syncInstances) FindAll() ([]*domain.DatabaseInstance, error) { return s.all, nil }

func (s syncInstances) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	if s.gone[id] {
		return nil, nil
	}
	for _, inst := range s.all {
		if inst.ProjectID == id {
			return inst, nil
		}
	}
	return nil, nil
}

type syncLister struct {
	onList func(projectID string)
	refs   map[string][]BackupRef
	fail   map[string]error
	asked  []string
}

func (l *syncLister) List(_ context.Context, inst *domain.DatabaseInstance) ([]BackupRef, error) {
	l.asked = append(l.asked, inst.ProjectID)
	if l.onList != nil {
		l.onList(inst.ProjectID)
	}
	return l.refs[inst.ProjectID], l.fail[inst.ProjectID]
}

type syncRecords struct {
	running []string
	mu      sync.Mutex
	saved   map[string]domain.BackupRecord
	writes  int
}

func (r *syncRecords) InProgressProjects(context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	for _, id := range r.running {
		out[id] = true
	}
	return out, nil
}

func (r *syncRecords) Save(_ context.Context, rec *domain.BackupRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saved == nil {
		r.saved = map[string]domain.BackupRecord{}
	}
	r.saved[rec.ID] = *rec
	r.writes++
	return nil
}

func k8sPostgres(id string) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: id, Status: "ACTIVE", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s}
}

func newSync(instances []*domain.DatabaseInstance, lister *syncLister, records *syncRecords, now time.Time) *BackupRecordSync {
	sync := NewBackupRecordSync(syncInstances{all: instances}, lister, records, 72*time.Hour)
	sync.now = func() time.Time { return now }
	return sync
}

func TestBackupSyncWritesTheOperatorsBackupsAsRecords(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	started := now.Add(-time.Hour).Format(time.RFC3339)
	lister := &syncLister{refs: map[string][]BackupRef{"p1": {
		{ID: "b1", ProjectID: "p1", Type: "SCHEDULED", Status: backupDone, StartedAt: started},
		{ID: "b2", ProjectID: "p1", Type: "MANUAL", Status: backupFailed, StartedAt: started},
	}}}
	records := &syncRecords{}
	newSync([]*domain.DatabaseInstance{k8sPostgres("p1")}, lister, records, now).SyncAll(context.Background())
	got := records.saved["b1"]
	if got.ProjectID != "p1" || got.Status != backupDone || got.Type != "SCHEDULED" || got.Timestamp != started {
		t.Fatalf("record = %+v", got)
	}
	if records.saved["b2"].Status != backupFailed {
		t.Fatalf("a failed backup is a record too: %+v", records.saved)
	}
}

func TestBackupSyncAsksOnlyRunningKubernetesPostgresProjects(t *testing.T) {
	lister := &syncLister{}
	docker := k8sPostgres("docker")
	docker.DeploymentMode = domain.ModeDocker
	mysql := k8sPostgres("mysql")
	mysql.DBType = domain.MySQL
	paused := k8sPostgres("paused")
	paused.Status = "STOPPED"
	bare := k8sPostgres("bare")
	bare.NoDatabase = true
	newSync([]*domain.DatabaseInstance{docker, mysql, paused, bare, k8sPostgres("p1")}, lister, &syncRecords{}, time.Now()).SyncAll(context.Background())
	if len(lister.asked) != 1 || lister.asked[0] != "p1" {
		t.Fatalf("asked = %v, want only p1: single-host adapters write their own records, MySQL has its own", lister.asked)
	}
}

func TestBackupSyncOneProjectFailingDoesNotStopTheRest(t *testing.T) {
	now := time.Now()
	lister := &syncLister{
		fail: map[string]error{"p1": errors.New("api down")},
		refs: map[string][]BackupRef{"p2": {{ID: "b9", ProjectID: "p2", Status: backupDone, StartedAt: now.Format(time.RFC3339)}}},
	}
	records := &syncRecords{}
	newSync([]*domain.DatabaseInstance{k8sPostgres("p1"), k8sPostgres("p2")}, lister, records, now).SyncAll(context.Background())
	if _, ok := records.saved["b9"]; !ok {
		t.Fatalf("saved = %v, want p2's backup despite p1 failing", records.saved)
	}
}

// The first pass backfills everything the operator still holds; later passes
// write only backups that started inside the lookback, so a pass costs what
// changed rather than the whole history.
func TestBackupSyncBackfillsOnceThenLooksOnlyAtRecentBackups(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	old := now.Add(-20 * 24 * time.Hour).Format(time.RFC3339)
	recent := now.Add(-time.Hour).Format(time.RFC3339)
	lister := &syncLister{refs: map[string][]BackupRef{"p1": {
		{ID: "old", ProjectID: "p1", Status: backupDone, StartedAt: old},
		{ID: "new", ProjectID: "p1", Status: "IN_PROGRESS", StartedAt: recent},
	}}}
	records := &syncRecords{}
	sync := newSync([]*domain.DatabaseInstance{k8sPostgres("p1")}, lister, records, now)
	sync.SyncAll(context.Background())
	if _, ok := records.saved["old"]; !ok || records.writes != 2 {
		t.Fatalf("first pass saved %v in %d writes, want both backups", records.saved, records.writes)
	}
	sync.SyncAll(context.Background())
	if records.writes != 3 {
		t.Fatalf("writes = %d, want only the recent backup written again", records.writes)
	}
}

type syncLeader struct{ leads bool }

func (f syncLeader) IsLeader(context.Context) (bool, error) { return f.leads, nil }

func TestBackupSyncRunsOnlyOnTheLeader(t *testing.T) {
	lister := &syncLister{}
	sync := newSync([]*domain.DatabaseInstance{k8sPostgres("p1")}, lister, &syncRecords{}, time.Now())
	sync.syncIfLeader(context.Background(), syncLeader{leads: false})
	if len(lister.asked) != 0 {
		t.Fatalf("a follower asked the cluster: %v", lister.asked)
	}
	sync.syncIfLeader(context.Background(), syncLeader{leads: true})
	if len(lister.asked) != 1 {
		t.Fatalf("the leader asked %v, want p1", lister.asked)
	}
}

func TestBackupSyncWritesNothingForAProjectDeletedMidPass(t *testing.T) {
	now := time.Now()
	gone := map[string]bool{}
	lister := &syncLister{
		refs:   map[string][]BackupRef{"p1": {{ID: "b1", ProjectID: "p1", Status: backupDone, StartedAt: now.Format(time.RFC3339)}}},
		onList: func(id string) { gone[id] = true },
	}
	records := &syncRecords{}
	sync := NewBackupRecordSync(syncInstances{all: []*domain.DatabaseInstance{k8sPostgres("p1")}, gone: gone}, lister, records, time.Hour)
	sync.SyncAll(context.Background())
	if len(records.saved) != 0 {
		t.Fatalf("saved = %v, want nothing for a project deleted while its backups were read", records.saved)
	}
}

func TestBackupSyncFinishesRunningBackupsOfAProjectThatIsNoLongerActive(t *testing.T) {
	now := time.Now()
	paused := k8sPostgres("paused")
	paused.Status = "STOPPED"
	idle := k8sPostgres("idle")
	idle.Status = "STOPPED"
	lister := &syncLister{refs: map[string][]BackupRef{"paused": {{ID: "b1", ProjectID: "paused", Status: backupDone, StartedAt: now.Format(time.RFC3339)}}}}
	records := &syncRecords{running: []string{"paused"}}
	newSync([]*domain.DatabaseInstance{paused, idle}, lister, records, now).SyncAll(context.Background())
	if records.saved["b1"].Status != backupDone || len(lister.asked) != 1 || lister.asked[0] != "paused" {
		t.Fatalf("asked %v, saved %v: want only the paused project with a running record read and finished", lister.asked, records.saved)
	}
}

func TestBackupSyncForgetsProjectsThatAreGone(t *testing.T) {
	lister := &syncLister{}
	sync := newSync([]*domain.DatabaseInstance{k8sPostgres("p1")}, lister, &syncRecords{}, time.Now())
	sync.SyncAll(context.Background())
	if !sync.backfilled["p1"] {
		t.Fatal("p1 was not marked backfilled")
	}
	sync.instances = syncInstances{}
	sync.SyncAll(context.Background())
	if len(sync.backfilled) != 0 {
		t.Fatalf("backfilled = %v, want the deleted project dropped", sync.backfilled)
	}
}
