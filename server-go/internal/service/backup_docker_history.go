package service

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A restore in place rebuilds a single host's database, and what it writes from then on is another history:
// no earlier backup can be replayed into it, and it must not write over the earlier one's WAL (EXC-1284).
// Each rebuild is noted in the backup store before the old database goes.

// databaseReplacements are the moments a project's database was rebuilt, oldest first.
type databaseReplacements []time.Time

// before is the history live at a moment: the last rebuild before it, zero for the first database.
func (r databaseReplacements) before(at time.Time) time.Time {
	var history time.Time
	for _, replaced := range r {
		if replaced.Before(at) {
			history = replaced
		}
	}
	return history
}

// ofBackup is the history a backup was taken on. Its start is known to the second.
func (r databaseReplacements) ofBackup(started time.Time) time.Time {
	var history time.Time
	for _, replaced := range r {
		if replaced.Truncate(time.Second).Before(started) {
			history = replaced
		}
	}
	return history
}

func (r databaseReplacements) latest() time.Time {
	if len(r) == 0 {
		return time.Time{}
	}
	return r[len(r)-1]
}

func (a *DockerBackupAdapter) replacedPrefix(projectID string) string {
	return fmt.Sprintf("%s%s/replaced/", a.keyPrefix, projectID)
}

func (a *DockerBackupAdapter) replacements(ctx context.Context, projectID string) (databaseReplacements, error) {
	prefix := a.replacedPrefix(projectID)
	objects, err := a.uploader.List(ctx, a.bucket, prefix)
	if err != nil {
		return nil, fmt.Errorf("list the project's earlier rebuilds: %w", err)
	}
	var moments databaseReplacements
	for _, object := range objects {
		nanos, err := strconv.ParseInt(strings.TrimPrefix(object.Key, prefix), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("earlier rebuild %s: %w", object.Key, err)
		}
		moments = append(moments, time.Unix(0, nanos))
	}
	slices.SortFunc(moments, time.Time.Compare)
	return moments, nil
}

// noteReplaced records that the database is about to be rebuilt; forget takes it back where it was not.
func (a *DockerBackupAdapter) noteReplaced(ctx context.Context, projectID string) (forget func() error, err error) {
	key := a.replacedPrefix(projectID) + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err := a.uploader.Upload(ctx, a.bucket, key, strings.NewReader(projectID)); err != nil {
		return nil, fmt.Errorf("record that the database is rebuilt: %w", err)
	}
	return func() error { return a.uploader.Delete(context.WithoutCancel(ctx), a.bucket, key) }, nil
}

// lastBackupOnHistory is the newest completed backup taken before point on the database that was live then.
func lastBackupOnHistory(records []domain.BackupRecord, replaced databaseReplacements, point time.Time) (*domain.BackupRecord, error) {
	history := replaced.before(point)
	var live []domain.BackupRecord
	var first time.Time
	for _, record := range records {
		at, err := time.Parse(time.RFC3339, record.Timestamp)
		if err != nil || record.Status != backupStatusCompleted || !replaced.ofBackup(at).Equal(history) {
			continue
		}
		live = append(live, record)
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	chosen, err := lastBackupBefore(live, point)
	if err == nil || history.IsZero() {
		return chosen, err
	}
	return nil, noBackupOnHistory(point, history, first)
}

// noBackupOnHistory refuses a moment after a rebuild that no backup of that time can be replayed to.
func noBackupOnHistory(point, rebuilt, first time.Time) error {
	when := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	later := "no backup of it has completed yet, so take one and restore to a moment after it started"
	if !first.IsZero() {
		later = "its first backup started at " + when(first) + ", so restore to a later moment than that"
	}
	return &RestoreTargetError{Message: fmt.Sprintf(
		"%s cannot be restored: the database was rebuilt by a restore at %s and %s, or to a moment before %s, or restore from a backup",
		when(point), when(rebuilt), later, when(rebuilt))}
}

// BackupReplaced takes a backup of a rebuilt database that has none, so that later moments can be restored.
func (a *DockerBackupAdapter) BackupReplaced(ctx context.Context, inst *domain.DatabaseInstance) error {
	replaced, err := a.replacements(ctx, inst.ProjectID)
	if err != nil || len(replaced) == 0 {
		return err
	}
	records, err := a.majorRecords(ctx, inst)
	if err != nil {
		return err
	}
	for _, record := range records {
		at, err := time.Parse(time.RFC3339, record.Timestamp)
		if err == nil && record.Status == backupStatusCompleted && replaced.ofBackup(at).Equal(replaced.latest()) {
			return nil
		}
	}
	_, err = a.TriggerManual(ctx, inst)
	return err
}
