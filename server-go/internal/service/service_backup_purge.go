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

// ServiceBackupObjectRemover deletes the stored object a service backup record points at.
type ServiceBackupObjectRemover interface {
	RemoveObject(ctx context.Context, location string) error
}

// ServiceBackupPurger removes the retained service backups whose retention has ended: the stored
// object first, then the record, so a failed removal leaves the record to retry on the next pass.
type ServiceBackupPurger struct {
	store   storage.RetainedServiceBackupStore
	remover ServiceBackupObjectRemover
	now     func() time.Time
}

func NewServiceBackupPurger(store storage.RetainedServiceBackupStore, remover ServiceBackupObjectRemover) *ServiceBackupPurger {
	return &ServiceBackupPurger{store: store, remover: remover, now: time.Now}
}

// PurgeDue works through one batch of due records and returns how many it purged. Every failure is
// returned together; one backup failing never stops the others.
func (p *ServiceBackupPurger) PurgeDue(ctx context.Context) (int, error) {
	due, err := p.store.DueRetainedServiceBackups(ctx, p.now(), serviceBackupPurgeBatch)
	if err != nil {
		return 0, fmt.Errorf("list the retained service backups that are due: %w", err)
	}
	purged := 0
	var failed []error
	for _, backup := range due {
		if err := p.purgeOne(ctx, backup); err != nil {
			failed = append(failed, err)
			continue
		}
		purged++
	}
	return purged, errors.Join(failed...)
}

func (p *ServiceBackupPurger) purgeOne(ctx context.Context, backup storage.RetainedServiceBackup) error {
	if err := p.remover.RemoveObject(ctx, backup.Location); err != nil {
		return fmt.Errorf("remove the object of service backup %s: %w", backup.ID, err)
	}
	if err := p.store.DeleteRetainedServiceBackup(ctx, backup.ID); err != nil {
		return fmt.Errorf("delete the record of service backup %s: %w", backup.ID, err)
	}
	return nil
}

// BackupLocationRemover deletes the object an s3://bucket/key location names, only inside the platform
// backup bucket and only as one key, never a prefix.
type BackupLocationRemover struct {
	storage BackupStorageSource
	open    ObjectDeleterFactory
}

func NewBackupLocationRemover(storage BackupStorageSource, open ObjectDeleterFactory) *BackupLocationRemover {
	return &BackupLocationRemover{storage: storage, open: open}
}

// RemoveObject deletes the object; a record with no location has none and removes nothing.
func (r *BackupLocationRemover) RemoveObject(ctx context.Context, location string) error {
	if location == "" {
		return nil
	}
	creds, ok := r.storage.BackupStorage()
	if !ok || creds == nil {
		return ErrBackupStorageNotConfigured
	}
	bucket, key, err := splitBackupLocation(location)
	if err != nil {
		return err
	}
	if bucket != creds.Bucket {
		return fmt.Errorf("%w: bucket %q", ErrBackupLocationUnsafe, bucket)
	}
	deleter, err := r.open(ctx, creds)
	if err != nil {
		return fmt.Errorf("open the backup store: %w", err)
	}
	return deleter.DeleteKeys(ctx, bucket, []string{key})
}

func splitBackupLocation(location string) (bucket, key string, err error) {
	parsed, err := url.Parse(location)
	if err != nil || parsed.Scheme != "s3" || parsed.Host == "" {
		return "", "", fmt.Errorf("%w: %q", ErrBackupLocationUnsafe, location)
	}
	key = strings.TrimPrefix(parsed.Path, "/")
	if key == "" || strings.HasSuffix(key, "/") || strings.Contains(key, "..") {
		return "", "", fmt.Errorf("%w: %q", ErrBackupLocationUnsafe, location)
	}
	return parsed.Host, key, nil
}
