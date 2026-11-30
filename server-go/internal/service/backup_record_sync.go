package service

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// backupListTimeout bounds one project's read of the operator's backups, so a
// stuck namespace cannot stall the rest of the pass.
const backupListTimeout = 20 * time.Second

// BackupLister reads the backups the operator holds for a project.
type BackupLister interface {
	List(ctx context.Context, inst *domain.DatabaseInstance) ([]BackupRef, error)
}

// BackupRecordWriter keeps backup_records rows.
type BackupRecordWriter interface {
	Save(ctx context.Context, record *domain.BackupRecord) error
}

// BackupRecordSync copies the CNPG Backup objects of Kubernetes Postgres
// projects into backup_records (EXC-898). The operator holds the truth there;
// the platform table is what the admin Storage module and the database-level
// reports read, and single-host backups write it themselves. Backups that
// started within the lookback are written again each pass, so a backup that
// was running turns into its final status; a project's first pass writes them all.
type BackupRecordSync struct {
	instances  storage.InstanceStore
	lister     BackupLister
	records    BackupRecordWriter
	lookback   time.Duration
	now        func() time.Time
	backfilled map[string]bool
}

func NewBackupRecordSync(instances storage.InstanceStore, lister BackupLister, records BackupRecordWriter, lookback time.Duration) *BackupRecordSync {
	return &BackupRecordSync{instances: instances, lister: lister, records: records, lookback: lookback, now: time.Now, backfilled: map[string]bool{}}
}

// StartLoop syncs every interval on the leading replica and returns the stop.
func (s *BackupRecordSync) StartLoop(ctx context.Context, leader LeaderChecker, interval time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.syncIfLeader(ctx, leader)
			}
		}
	}()
	return cancel
}

func (s *BackupRecordSync) syncIfLeader(ctx context.Context, leader LeaderChecker) {
	leading, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("backup record sync: leadership check: %v", err)
		return
	}
	if leading {
		s.SyncAll(ctx)
	}
}

// SyncAll writes the records of every running Kubernetes Postgres project.
func (s *BackupRecordSync) SyncAll(ctx context.Context) {
	instances, err := s.instances.FindAll()
	if err != nil {
		log.Printf("backup record sync: list projects: %v", err)
		return
	}
	for _, inst := range instances {
		if inst.Status != "ACTIVE" || inst.NoDatabase || inst.DBType != domain.PostgreSQL || inst.DeploymentMode != domain.ModeK8s {
			continue
		}
		s.syncProject(ctx, inst)
	}
}

// syncProject writes everything on a project's first successful read, then
// only what started inside the lookback.
func (s *BackupRecordSync) syncProject(ctx context.Context, inst *domain.DatabaseInstance) {
	since := time.Time{}
	if s.backfilled[inst.ProjectID] {
		since = s.now().Add(-s.lookback)
	}
	listCtx, cancel := context.WithTimeout(ctx, backupListTimeout)
	refs, err := s.lister.List(listCtx, inst)
	cancel()
	if err != nil {
		log.Printf("backup record sync: %s: %v", inst.ProjectID, err)
		return
	}
	s.backfilled[inst.ProjectID] = true
	for _, ref := range refs {
		if !since.IsZero() && startedBefore(ref.StartedAt, since) {
			continue
		}
		record := &domain.BackupRecord{ID: ref.ID, ProjectID: inst.ProjectID, Timestamp: ref.StartedAt, Type: ref.Type, Status: ref.Status}
		if err := s.records.Save(ctx, record); err != nil {
			log.Printf("backup record sync: %s: save %s: %v", inst.ProjectID, ref.ID, err)
		}
	}
}

// startedBefore is true for a start time that parses and precedes the cutoff;
// one that does not parse is written, never skipped.
func startedBefore(started string, cutoff time.Time) bool {
	at, err := time.Parse(time.RFC3339, started)
	return err == nil && at.Before(cutoff)
}
