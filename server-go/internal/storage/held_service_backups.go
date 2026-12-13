package storage

import (
	"context"
	"errors"
)

// HeldServiceBackupStart is a backup taken because a service is being removed from its project container
// (EXC-944). It is held from the start, in the retained table, for RetainedServiceBackupPeriod: the service it
// backs up is going, so nothing else would ever date it for the purge.
type HeldServiceBackupStart struct {
	ID          string
	ContainerID string
	// ServiceID is what is backed up: the database being removed, or one of the project's apps (kind app_disk).
	ServiceID string
	// DatabaseID is the database being removed when ServiceID is not it; empty when ServiceID is the database.
	// The record is written only while that database is still in ContainerID.
	DatabaseID string
	Kind       string
	// Type names the format of the stored object, so a restore knows how to read it.
	Type     string
	Location string
}

// ErrHeldBackupServiceGone is a held backup whose database is no longer in the named container.
var ErrHeldBackupServiceGone = errors.New("the service is not in that project container")

// ErrHeldBackupNotRunning is a finish or failure of a held backup that is not RUNNING: it already ended.
var ErrHeldBackupNotRunning = errors.New("the held backup is not running")

// HeldServiceBackupWriter records the backups written when a service is removed. A record starts RUNNING with
// its location already set, so an object a crash leaves half written is still named, and the purge removes it.
type HeldServiceBackupWriter interface {
	// SettleHeldServiceBackups marks the service's RUNNING held backups FAILED (left by a removal that stopped
	// part way) and says whether one of them already COMPLETED, or FAILED for a final reason (last_error starting "final: ", one a retry would repeat, or "skipped: ", a disk nothing could read or store), in which case nothing is taken again.
	SettleHeldServiceBackups(ctx context.Context, kind, serviceID string) (completed bool, err error)
	// BeginHeldServiceBackup records a RUNNING held backup; ErrHeldBackupServiceGone when the database is not in the container.
	BeginHeldServiceBackup(ctx context.Context, start HeldServiceBackupStart) error
	// FinishHeldServiceBackup marks a RUNNING held backup COMPLETED with the size of its object; ErrHeldBackupNotRunning otherwise.
	FinishHeldServiceBackup(ctx context.Context, id string, sizeBytes int64) error
	// FailHeldServiceBackup marks a RUNNING held backup FAILED with the reason; ErrHeldBackupNotRunning otherwise.
	FailHeldServiceBackup(ctx context.Context, id, reason string) error
}

// HeldFilesWriter records that a removed database's stored files are kept, not purged (EXC-944). The record sits in the
// retained table beside the held backups, with Kind HeldFilesKind, a location that is not an object (the files are named by the database
// id) and the same retention, so the retained purge that dates a held backup out also clears the files.
type HeldFilesWriter interface {
	// HoldServiceFiles records the files of start.ServiceID as held, COMPLETED at once. Idempotent: a database whose
	// files are already held, and not yet due, is left as it is. ErrHeldBackupServiceGone when the database is not in
	// the container.
	HoldServiceFiles(ctx context.Context, start HeldServiceBackupStart) error
}
