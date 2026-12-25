package service

import "time"

// DeprovisionOptions tunes what Deprovision removes beyond the project.
type DeprovisionOptions struct {
	// DeleteBackups purges the project's backup objects once its resources
	// are gone. nil means the caller expressed no preference — a retry then
	// inherits whatever the running deletion recorded, so a bare retry can
	// never drop a purge someone already confirmed. A caller that explicitly
	// asks to keep backups over a confirmed purge is refused.
	DeleteBackups *bool
	// ExpectLastDatabase is what the caller told the user: true that this is the project's last database,
	// false that others stay. A delete that finds otherwise is refused with ErrDatabasesChanged. nil: no
	// expectation, the delete is as it always was.
	ExpectLastDatabase *bool
	// WithoutLastBackup is the customer's own choice to delete with no last backup, after one could not be
	// made (EXC-1260). The backups already there are kept unless DeleteBackups says otherwise.
	WithoutLastBackup bool
	// dueAt, set only by the deletion sweep, makes the teardown proceed only
	// if the row it re-reads under the lease is still due at that time.
	dueAt *time.Time
	// onlyStatuses, set only by the settling of an abandoned restore, makes the claim itself conditional: the
	// row moves to DELETING in the same write that checks its status is still one of these.
	onlyStatuses []string
}
