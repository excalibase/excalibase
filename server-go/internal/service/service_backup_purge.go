package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// serviceBackupPurgeBatch bounds one pass, so a long backlog is worked off over several runs.
const serviceBackupPurgeBatch = 100

// ErrBackupLocationUnsafe is a stored backup location the purge will not delete: it is not one object in
// the platform backup bucket, so deleting it could touch something that is not ours.
var ErrBackupLocationUnsafe = errors.New("backup location is not a single object in the platform backup bucket; refusing to delete")

// ServiceBackupObjectRemover deletes the stored object a retained service backup points at.
type ServiceBackupObjectRemover interface {
	RemoveObject(ctx context.Context, backup storage.RetainedServiceBackup) error
}

// ErrBackupNotTerminal refuses to purge a backup that may still be being written: only a finished one
// (COMPLETED or FAILED) has an object that is settled.
var ErrBackupNotTerminal = errors.New("service backup is not in a terminal state; refusing to purge it")

// Backoff of a purge that failed: it doubles from the first wait up to the cap, so a row that always
// fails costs a few tries a day and never holds a place in a batch.
const (
	serviceBackupFirstRetry = 5 * time.Minute
	serviceBackupMaxRetry   = 24 * time.Hour
	// ServiceBackupStuckAfter is how many failed passes make a retained backup worth an alert.
	ServiceBackupStuckAfter = 5
)

// ServiceBackupPurger removes the retained service backups whose retention has ended: the stored
// object first, then the record, so a failed removal leaves the record to retry later with a backoff.
type ServiceBackupPurger struct {
	store   storage.RetainedServiceBackupStore
	remover ServiceBackupObjectRemover
	now     func() time.Time
}

func NewServiceBackupPurger(store storage.RetainedServiceBackupStore, remover ServiceBackupObjectRemover) *ServiceBackupPurger {
	return &ServiceBackupPurger{store: store, remover: remover, now: time.Now}
}

// PurgeDue works through one batch of due records and returns how many it purged. Every failure is
// returned together; one backup failing never stops the others, and is held back for a while.
func (p *ServiceBackupPurger) PurgeDue(ctx context.Context) (int, error) {
	due, err := p.store.DueRetainedServiceBackups(ctx, serviceBackupPurgeBatch)
	if err != nil {
		return 0, fmt.Errorf("list the retained service backups that are due: %w", err)
	}
	purged := 0
	var failed []error
	for _, backup := range due {
		if err := p.purgeOne(ctx, backup); err != nil {
			failed = append(failed, p.holdBack(ctx, backup, err))
			continue
		}
		purged++
	}
	return purged, errors.Join(failed...)
}

// Stuck counts the retained backups that have failed ServiceBackupStuckAfter passes or more.
func (p *ServiceBackupPurger) Stuck(ctx context.Context) (int, error) {
	return p.store.StuckRetainedServiceBackups(ctx, ServiceBackupStuckAfter)
}

func (p *ServiceBackupPurger) purgeOne(ctx context.Context, backup storage.RetainedServiceBackup) error {
	if backup.Status != serviceBackupCompleted && backup.Status != serviceBackupFailed {
		return fmt.Errorf("service backup %s is %q: %w", backup.ID, backup.Status, ErrBackupNotTerminal)
	}
	if err := p.remover.RemoveObject(ctx, backup); err != nil {
		return fmt.Errorf("remove the object of service backup %s: %w", backup.ID, err)
	}
	if err := p.store.DeleteRetainedServiceBackup(ctx, backup.ID); err != nil {
		return fmt.Errorf("delete the record of service backup %s: %w", backup.ID, err)
	}
	return nil
}

// holdBack records a failed purge so the row waits out a backoff; it returns the failure, joined with any
// error from recording it.
func (p *ServiceBackupPurger) holdBack(ctx context.Context, backup storage.RetainedServiceBackup, failure error) error {
	retryAfter := p.now().Add(serviceBackupBackoff(backup.Attempts))
	if err := p.store.RecordRetainedServiceBackupFailure(ctx, backup.ID, failure.Error(), retryAfter); err != nil {
		return errors.Join(failure, err)
	}
	return failure
}

// serviceBackupBackoff is the wait after a purge that had already failed attempts times.
func serviceBackupBackoff(attempts int) time.Duration {
	wait := serviceBackupFirstRetry
	for i := 0; i < attempts && wait < serviceBackupMaxRetry; i++ {
		wait *= 2
	}
	return min(wait, serviceBackupMaxRetry)
}

const (
	serviceBackupCompleted = "COMPLETED"
	serviceBackupFailed    = "FAILED"
)

// BackupLocationRemover deletes the object an s3://bucket/key location names, only inside the platform
// backup bucket, only as one key, and only under the backup's own kind/container-id prefix: the bucket also
// holds every project's database backups, which are never ours to delete here.
type BackupLocationRemover struct {
	storage BackupStorageSource
	open    ObjectDeleterFactory
}

func NewBackupLocationRemover(storage BackupStorageSource, open ObjectDeleterFactory) *BackupLocationRemover {
	return &BackupLocationRemover{storage: storage, open: open}
}

// RemoveObject deletes the object; a record with no location has none and removes nothing.
func (r *BackupLocationRemover) RemoveObject(ctx context.Context, backup storage.RetainedServiceBackup) error {
	if backup.Location == "" {
		return nil
	}
	creds, ok := r.storage.BackupStorage()
	if !ok || creds == nil {
		return ErrBackupStorageNotConfigured
	}
	bucket, key, err := splitBackupLocation(backup.Location)
	if err != nil {
		return err
	}
	if bucket != creds.Bucket {
		return fmt.Errorf("%w: bucket %q", ErrBackupLocationUnsafe, bucket)
	}
	if !ownKey(backup, key) {
		return fmt.Errorf("%w: %q is not under this backup's own prefix", ErrBackupLocationUnsafe, backup.Location)
	}
	deleter, err := r.open(ctx, creds)
	if err != nil {
		return fmt.Errorf("open the backup store: %w", err)
	}
	return deleter.DeleteKeys(ctx, bucket, []string{key})
}

// ownKey says whether a key sits under <kind>/<container id>/ of the backup it belongs to.
func ownKey(backup storage.RetainedServiceBackup, key string) bool {
	for _, part := range []string{backup.Kind, backup.ContainerID} {
		if part == "" || strings.ContainsAny(part, "/\\") || strings.Contains(part, "..") {
			return false
		}
	}
	return strings.HasPrefix(key, backup.Kind+"/"+backup.ContainerID+"/")
}

func splitBackupLocation(location string) (bucket, key string, err error) {
	parsed, err := url.Parse(location)
	if err != nil || parsed.Scheme != "s3" || parsed.Host == "" || parsed.User != nil || parsed.Port() != "" ||
		parsed.RawQuery != "" || parsed.Fragment != "" || parsed.RawPath != "" {
		return "", "", fmt.Errorf("%w: %q", ErrBackupLocationUnsafe, location)
	}
	key = strings.TrimPrefix(parsed.Path, "/")
	if key == "" || strings.HasSuffix(key, "/") || strings.Contains(key, "..") {
		return "", "", fmt.Errorf("%w: %q", ErrBackupLocationUnsafe, location)
	}
	return parsed.Host, key, nil
}
