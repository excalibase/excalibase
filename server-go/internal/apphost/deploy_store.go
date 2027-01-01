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
	// HasDeployedURL reports whether any recorded deploy of the app served this address.
	HasDeployedURL(projectID, appID, url string) (bool, error)
	// RanUnderOtherName reports whether the last deploy that succeeded, or one tried since, did not carry this name: the
	// app may then still be served under an earlier one. A deploy recorded without a name counts as another.
	RanUnderOtherName(projectID, appID, name string) (bool, error)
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
	// FinishCanary ends a canary deploy (EXC-919) as succeeded or aborted, with the app status it observed, only
	// while it is still a canary; false when it no longer was, writing nothing. UpdateStatus moves a rolling deploy
	// to canary; Create aborts a canary the new deploy replaces.
	FinishCanary(id, status, failureReason string, finishedAt time.Time, appStatus string) (bool, error)
	// ClaimWatch makes owner the one replica watching a pending/rolling deploy, for
	// lease, or renews it when owner already is. False when another owner's lease is
	// still running, or the deploy has finished: only one replica watches a rollout
	// (or runs its pre-deploy command), and another takes over once the lease lapses.
	ClaimWatch(id, owner string, lease time.Duration) (bool, error)
	// ReleaseWatch drops owner's claim so another replica need not wait out the lease.
	ReleaseWatch(id, owner string) error
	// ListUnfinished returns every pending/rolling deploy, across projects.
	ListUnfinished() ([]*Deploy, error)
	// ListCanaries returns every deploy recorded as a running canary (EXC-919), across projects, so a record the
	// cluster lost is still ended.
	ListCanaries() ([]*Deploy, error)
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
	// RecordSwitch writes a switch back (EXC-918) in one transaction: the finished entry for the version that
	// serves, the retired report of the entry that stopped, and the app record following the version. It refuses
	// an app that is busy with a pause, resume or deletion, and an app changed since ExpectedVersion
	// (ErrAppVersionConflict), writing nothing.
	RecordSwitch(record SwitchRecord) error
	// AdmitSwitch asks the plan budget whether app, the app as it would follow a version, fits, and writes
	// nothing. A switch asks it before traffic moves, so a refusal leaves the app as it was. The refusal is a
	// *planbudget.Refusal.
	AdmitSwitch(app *App) error
}

// SwitchRecord is everything a switch back writes.
type SwitchRecord struct {
	Entry *Deploy
	// RetiredID and RetiredReport are the entry that stopped serving and its report afterwards; empty writes none.
	RetiredID     string
	RetiredReport *DeployReport
	// App is the app as it is once it follows the version that serves, written at ExpectedVersion.
	App             *App
	ExpectedVersion int
}

var _ DeployStore = (*PostgresDeployStore)(nil)
