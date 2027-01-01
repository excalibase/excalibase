package storage

import (
	"context"
	"time"
)

// Kinds of due work (EXC-424). One row per kind and project says when that
// project next needs attention, so a replica reads one table instead of walking
// every project's database.
const (
	DueFunctionTasks = "function_tasks"
	DueFunctionCron  = "function_cron"
	DueBackup        = "backup"
	// DueAccountClose and DueAccountOpen finish a suspension and a release (EXC-1441); their key is an account.
	DueAccountClose = "account_close"
	DueAccountOpen  = "account_open"
)

// DueWork is one claimed row.
type DueWork struct {
	Kind      string
	ProjectID string
	DueAt     time.Time
	// Attempts counts claims since the last completion; a handler that keeps
	// failing sees it grow.
	Attempts int
	// Owner is who holds the row; the name is used for one claim only.
	Owner string
	// Job is set for a route of steps.
	Job *RouteJob
}

// DueWorkStore is the shared due-work table. Every method is safe from any
// replica at once; a row is held by one owner at a time under a lease, and a
// replica that stops renewing loses the row to another.
type DueWorkStore interface {
	// NotifyDueWork says work for the project is due at due (never earlier than
	// now). It only ever moves a row sooner, and tells a replica currently
	// holding the row to run again when it finishes.
	NotifyDueWork(ctx context.Context, kind, projectID string, due, now time.Time) error
	// SeedDueWork creates the row when absent and touches nothing otherwise.
	SeedDueWork(ctx context.Context, kind, projectID string, due, now time.Time) error
	// ArmDueWork sets the row due at due whatever it held before, clearing any
	// lease and announcement: a schedule that changed is a new plan.
	ArmDueWork(ctx context.Context, kind, projectID string, due, now time.Time) error
	// ClaimDueWork leases up to limit rows of the given kinds (nil: any) due at
	// now to owner. Two claimers never get the same row; a row whose lease has
	// expired is taken over. owner names this one claim: a claim that fails gives
	// back every row held under it.
	ClaimDueWork(ctx context.Context, owner string, now time.Time, lease time.Duration, limit int, kinds []string) ([]DueWork, error)
	// RemoveDueWork deletes the owner's row unless work was announced or the
	// schedule was re-timed during the run; false means it was kept (or is no
	// longer the owner's).
	RemoveDueWork(ctx context.Context, kind, projectID, owner string) (bool, error)
	// ExtendDueWork renews the owner's lease; false means the row is no longer theirs.
	ExtendDueWork(ctx context.Context, kind, projectID, owner string, now time.Time, lease time.Duration) (bool, error)
	// CompleteDueWork re-arms the row at next (never earlier than now) and
	// releases it. When a Notify arrived during the run, the row stays due at
	// the earlier time. False means the lease was lost and nothing changed.
	CompleteDueWork(ctx context.Context, kind, projectID, owner string, next, now time.Time) (bool, error)
	// FailDueWork re-arms the row at retryAt, records the error and releases it.
	FailDueWork(ctx context.Context, kind, projectID, owner string, retryAt, now time.Time, errText string) (bool, error)
	// ReleaseDueWork gives the row back without counting the claim as an attempt.
	ReleaseDueWork(ctx context.Context, kind, projectID, owner string) (bool, error)
	// DeleteDueWork removes the row, whoever holds it.
	DeleteDueWork(ctx context.Context, kind, projectID string) error
}
