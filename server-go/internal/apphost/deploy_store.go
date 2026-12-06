package apphost

import (
	"errors"
	"time"
)

// ErrDeployNotFound marks a deploy id that does not belong to the given
// (projectID, appID) — whether it belongs to another app, another project, or
// nothing at all.
var ErrDeployNotFound = errors.New("deploy not found")

type DeployStore interface {
	// Create supersedes any earlier pending/rolling deploy of the same app.
	Create(deploy *Deploy) error
	// UpdateStatus applies only while the row is still pending/rolling, so a
	// late write loses instead of flipping a terminal status back over.
	UpdateStatus(id, status, failureReason string, finishedAt *time.Time) error
	// Finish records a deploy's outcome and the app status it observed in one
	// write, and only while the deploy is still pending/rolling: a superseded
	// deploy never speaks for the app. An empty appStatus leaves the app as it is.
	Finish(id, status, failureReason string, finishedAt time.Time, appStatus string) error
	// UpdateReport replaces how the deploy went (EXC-907); it never changes its status.
	// A deploy that does not exist is a no-op, as for UpdateStatus.
	UpdateReport(id string, report *DeployReport) error
	// ClaimWatch makes owner the one replica watching a pending/rolling deploy, for
	// lease, or renews it when owner already is. False when another owner's lease is
	// still running, or the deploy has finished: only one replica watches a rollout
	// (or runs its pre-deploy command), and another takes over once the lease lapses.
	ClaimWatch(id, owner string, lease time.Duration) (bool, error)
	// ReleaseWatch drops owner's claim so another replica need not wait out the lease.
	ReleaseWatch(id, owner string) error
	// ListUnfinished returns every pending/rolling deploy, across projects.
	ListUnfinished() ([]*Deploy, error)
	ListByApp(projectID, appID string, limit int) ([]*Deploy, error)
	GetLatest(projectID, appID string) (*Deploy, error)
	// GetLastSucceeded is the newest succeeded entry however much history
	// came after it, so what the app runs; nil (no error) when none succeeded.
	GetLastSucceeded(projectID, appID string) (*Deploy, error)
	// Get returns nil (no error) when id names no deploy scoped to
	// (projectID, appID).
	Get(projectID, appID, id string) (*Deploy, error)
	// RecordResize adds a finished resize entry and sets the app's recorded
	// tier to the one it names, in one write and only while the app is resuming.
	RecordResize(resize *Deploy) error
	// RecordSwitch adds a finished entry for a version traffic was sent back to (EXC-918), so the newest
	// succeeded entry is the one that serves. It refuses an app that is busy with a pause, resume or deletion.
	RecordSwitch(switched *Deploy) error
}

var _ DeployStore = (*PostgresDeployStore)(nil)
