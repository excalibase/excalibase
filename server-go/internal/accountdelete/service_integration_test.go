//go:build integration

package accountdelete_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
)

const (
	projOne         = "proj-one"
	projTwo         = "proj-two"
	projBeingGone   = "proj-mine"
	pendingDeletion = "PENDING_DELETION"
	statusOfSQL     = `SELECT status FROM database_instances WHERE project_id = $1`
)

// dbProjects is the project lifecycle over the test database's rows, so the store's reads see what it did.
type dbProjects struct {
	db *sql.DB
	mu sync.Mutex
	// onSchedule runs first; an error it returns is the schedule's, and nothing is written.
	onSchedule func(projectID string) error
	// onRestore runs before a project's deletion is cancelled.
	onRestore func(projectID string)
	// failRestore, when it answers an error, fails the cancel of the project's deletion.
	failRestore func(projectID string) error
	restored    []string
	// onDeleteNow runs first; an error it returns is the delete's, and nothing is removed.
	onDeleteNow func(projectID string) error
	deletedNow  []string
	// remove deletes the project's rows, its container too, as a finished teardown does.
	remove func(projectID string) error
}

func (p *dbProjects) ScheduleProjectDeletion(ctx context.Context, projectID string) (*time.Time, error) {
	if p.onSchedule != nil {
		if err := p.onSchedule(projectID); err != nil {
			return nil, err
		}
	}
	var due time.Time
	err := p.db.QueryRowContext(ctx, `UPDATE database_instances SET status = 'PENDING_DELETION', deletion_scheduled_at = now(), deletion_due_at = now() + interval '7 days' WHERE project_id = $1 RETURNING deletion_due_at`, projectID).Scan(&due)
	if err != nil {
		return nil, err
	}
	return &due, nil
}

// DeleteProjectNow is the teardown finished: the project's row is gone, as the sweep leaves it.
func (p *dbProjects) DeleteProjectNow(ctx context.Context, projectID string) error {
	if p.onDeleteNow != nil {
		if err := p.onDeleteNow(projectID); err != nil {
			return err
		}
	}
	p.mu.Lock()
	p.deletedNow = append(p.deletedNow, projectID)
	p.mu.Unlock()
	return p.remove(projectID)
}

func (p *dbProjects) ReturnProjectUnprotected(ctx context.Context, id string) error {
	return p.CancelProjectDeletion(ctx, id)
}

func (p *dbProjects) CancelProjectDeletion(ctx context.Context, projectID string) error {
	if p.onRestore != nil {
		p.onRestore(projectID)
	}
	if p.failRestore != nil {
		if err := p.failRestore(projectID); err != nil {
			return err
		}
	}
	p.mu.Lock()
	p.restored = append(p.restored, projectID)
	p.mu.Unlock()
	_, err := p.db.ExecContext(ctx, `UPDATE database_instances SET status = 'ACTIVE', deletion_due_at = NULL WHERE project_id = $1 AND status = 'PENDING_DELETION'`, projectID)
	return err
}

func (p *dbProjects) ProjectDeletion(ctx context.Context, projectID string) (*time.Time, *time.Time, error) {
	var scheduledAt, due sql.NullTime
	err := p.db.QueryRowContext(ctx, `SELECT deletion_scheduled_at, deletion_due_at FROM database_instances WHERE project_id = $1`, projectID).Scan(&scheduledAt, &due)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return nullTime(scheduledAt), nullTime(due), nil
}

func nullTime(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	return &value.Time
}

func (p *dbProjects) ProjectStatus(ctx context.Context, projectID string) (string, error) {
	var status string
	err := p.db.QueryRowContext(ctx, statusOfSQL, projectID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return status, err
}

func (p *dbProjects) wasRestored(projectID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Contains(p.restored, projectID)
}

type tokenMail struct{ cancelToken, nowToken string }

func (m *tokenMail) CanMail() bool                                                      { return true }
func (m *tokenMail) CancelLinkRenewed(context.Context, string, time.Time, string) error { return nil }
func (m *tokenMail) DeletionRequested(_ context.Context, _ string, _ time.Time, token string) {
	m.cancelToken = token
}
func (m *tokenMail) DeletionConfirm(context.Context, string, string, bool) error { return nil }
func (m *tokenMail) DeletionNowConfirm(_ context.Context, _, token string) error {
	m.nowToken = token
	return nil
}
func (m *tokenMail) AccountDeleted(context.Context, string) {}
func (m *tokenMail) TeamKeysRevoked(context.Context, []string, string, string, []accountdelete.Key) {
}

type serviceWorld struct {
	*world
	svc      *accountdelete.Service
	projects *dbProjects
	mail     *tokenMail
}

// newServiceWorld is alice owning a solo org with the given projects, all live, and the service over the real store.
// Follow-up scheduling runs in the call, so each step below is ordered.
func newServiceWorld(t *testing.T, projectIDs ...string) *serviceWorld {
	w := newWorld(t)
	w.user(alice, "user")
	w.org(orgSolo, alice, nil)
	for _, id := range projectIDs {
		w.project(id, orgSolo)
	}
	sw := &serviceWorld{world: w, projects: &dbProjects{db: w.db, remove: w.pg.Delete}, mail: &tokenMail{}}
	sw.svc = accountdelete.NewService(accountdelete.Deps{Store: w.store, Projects: sw.projects, Notifier: sw.mail})
	sw.svc.SetClock(func() time.Time { return baseTime })
	sw.svc.SetBackground(func(work func()) { work() })
	return sw
}

func (sw *serviceWorld) status(projectID string) string {
	sw.t.Helper()
	var status string
	if err := sw.db.QueryRow(statusOfSQL, projectID).Scan(&status); err != nil {
		sw.t.Fatalf("status of %s: %v", projectID, err)
	}
	return status
}

// The user deleted a project, and its stop was still running when they asked to delete the account. Their
// own delete finishes later; a cancel of the account deletion must leave that project deleted.
func TestService_CancelLeavesAProjectTheUserWasDeletingDeleted(t *testing.T) {
	sw := newServiceWorld(t, projBeingGone, projSolo)
	sw.exec(`UPDATE database_instances SET status = 'PAUSING', pause_reason = 'deletion' WHERE project_id = $1`, projBeingGone)
	sw.projects.onSchedule = func(projectID string) error {
		if projectID == projBeingGone {
			// The user's own stop holds the project.
			return errors.New("an operation is already running on the project")
		}
		return nil
	}
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	// The user's own stop finishes and marks the project pending deletion itself.
	sw.exec(`UPDATE database_instances SET status = 'PENDING_DELETION' WHERE project_id = $1`, projBeingGone)
	if _, err := sw.svc.Cancel(ctx, sw.mail.cancelToken); err != nil {
		t.Fatal(err)
	}
	if sw.projects.wasRestored(projBeingGone) || sw.status(projBeingGone) != pendingDeletion {
		t.Fatalf("the cancel brought back a project the user deleted: status %s", sw.status(projBeingGone))
	}
	if sw.status(projSolo) != "ACTIVE" {
		t.Fatalf("the project the deletion scheduled was not restored: %s", sw.status(projSolo))
	}
}

// A cancel restores only what the deletion queued, read from its record, not from the project's status: a
// project live at the request whose schedule failed while someone else deleted it stays deleted.
func TestService_CancelRestoresOnlyWhatTheDeletionQueued(t *testing.T) {
	sw := newServiceWorld(t, projOne, projTwo)
	sw.projects.onSchedule = func(projectID string) error {
		if projectID != projOne {
			return nil
		}
		sw.exec(`UPDATE database_instances SET status = 'PENDING_DELETION' WHERE project_id = $1`, projOne)
		return errors.New("an operation is already running on the project")
	}
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	if _, err := sw.svc.Cancel(ctx, sw.mail.cancelToken); err != nil {
		t.Fatal(err)
	}
	if sw.projects.wasRestored(projOne) || sw.status(projOne) != pendingDeletion {
		t.Fatalf("the cancel restored a project the deletion did not queue: status %s", sw.status(projOne))
	}
	if sw.status(projTwo) != "ACTIVE" {
		t.Fatalf("the queued project was not restored: %s", sw.status(projTwo))
	}
}

// A request while a cancel is still restoring would see a project pending deletion, leave it out, and the
// restore would then bring it back: the purge would wait for it forever. The request waits for the restore.
func TestService_RequestDuringACancelsRestoreLeavesNoProjectBehind(t *testing.T) {
	sw := newServiceWorld(t, projOne, projTwo)
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	var duringRestore error
	asked := false
	sw.projects.onRestore = func(string) {
		if !asked {
			asked = true
			_, duringRestore = sw.svc.Request(ctx, alice, false)
		}
	}
	if _, err := sw.svc.Cancel(ctx, sw.mail.cancelToken); err != nil {
		t.Fatal(err)
	}
	sw.projects.onRestore = nil
	if !errors.Is(duringRestore, accountdelete.ErrRestoring) {
		t.Fatalf("a request while the cancel was still restoring the projects: %v", duringRestore)
	}
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatalf("a request once the cancel is done: %v", err)
	}
	// The project sweep removes what is pending deletion once its own grace ends.
	for _, projectID := range []string{projOne, projTwo} {
		if sw.status(projectID) == pendingDeletion {
			if err := sw.pg.Delete(projectID); err != nil {
				t.Fatal(err)
			}
		}
	}
	sw.exec(dueNowSQL, alice)
	sw.svc.SetClock(func() time.Time { return baseTime.Add(accountdelete.GracePeriod) })
	if report := sw.svc.RunDue(ctx); report.Purged != 1 {
		t.Fatalf("sweep %+v, projects left %d: the purge waits for a project nothing will delete", report,
			sw.count(`SELECT count(*) FROM projects`))
	}
}

// Scheduling a project waits for its stop and backup; no platform-pool connection may stay open meanwhile,
// and a cancel in that time answers busy with its token unspent.
func TestService_SchedulingHoldsNoConnectionAcrossThePause(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	ctx := context.Background()
	inUse := -1
	var cancelErr error
	sw.projects.onSchedule = func(string) error {
		inUse = sw.db.Stats().InUse
		var cancelHash string
		if err := sw.db.QueryRow(`SELECT cancel_hash FROM account_deletions WHERE user_id = $1`, alice).Scan(&cancelHash); err != nil {
			return err
		}
		_, cancelErr = sw.store.CancelDeletion(ctx, cancelHash, baseTime)
		return nil
	}
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	if inUse != 0 {
		t.Fatalf("%d platform connections in use during the pause, want 0", inUse)
	}
	if !errors.Is(cancelErr, accountdelete.ErrBusy) {
		t.Fatalf("a cancel while a project was being scheduled: %v, want busy", cancelErr)
	}
	if _, err := sw.svc.Cancel(ctx, sw.mail.cancelToken); err != nil {
		t.Fatalf("the cancel once scheduling is done: %v", err)
	}
	if sw.status(projOne) != "ACTIVE" {
		t.Fatalf("project %s after the cancel", sw.status(projOne))
	}
}

// A restore that fails is kept and retried by the sweep until the project is back: the project sweep would
// otherwise delete a project whose account deletion was cancelled.
func TestService_FailedRestoreIsRetriedBySweep(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	failures := 1
	sw.projects.failRestore = func(string) error {
		if failures > 0 {
			failures--
			return errors.New("the project limit is reached")
		}
		return nil
	}
	if _, err := sw.svc.Cancel(ctx, sw.mail.cancelToken); err != nil {
		t.Fatal(err)
	}
	if sw.status(projOne) != pendingDeletion {
		t.Fatalf("project %s after the failed restore", sw.status(projOne))
	}
	sw.svc.RunDue(ctx)
	if sw.status(projOne) != "ACTIVE" {
		t.Fatalf("project %s after the sweep, want it restored", sw.status(projOne))
	}
	if sw.count(`SELECT count(*) FROM account_deletions`) != 0 {
		t.Fatal("the restore was not finished once the project came back")
	}
}

// cancelMidSchedule makes the lease of the schedule of projOne run out while it stops the project and lets
// the cancel through, as a stalled schedule on one replica would.
func cancelMidSchedule(sw *serviceWorld, ctx context.Context, during func()) {
	sw.projects.onSchedule = func(projectID string) error {
		if projectID != projOne {
			return nil
		}
		sw.exec(expireLeaseSQL, alice)
		if _, err := sw.svc.Cancel(ctx, sw.mail.cancelToken); err != nil {
			sw.t.Errorf("cancel past the lease: %v", err)
		}
		if during != nil {
			during()
		}
		return nil
	}
}

// The schedule outlives its lease and a cancel goes through; the project it then stops comes back through the
// cancel's restore and its sweep retries, even when the first try fails.
func TestService_ProjectStoppedAfterACancelIsRestoredBySweep(t *testing.T) {
	sw := newServiceWorld(t)
	sw.project(projOne, orgSolo)
	ctx := context.Background()
	sw.svc.SetBackground(func(func()) {})
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	cancelMidSchedule(sw, ctx, nil)
	failures := 1
	sw.projects.failRestore = func(string) error {
		if failures > 0 {
			failures--
			return errors.New("the project limit is reached")
		}
		return nil
	}
	sw.svc.RunDue(ctx)
	for range 3 {
		sw.exec(`UPDATE account_deletions SET busy_until = now() - interval '1 second' WHERE status = 'restoring'`)
		sw.svc.RunDue(ctx)
	}
	if sw.status(projOne) != "ACTIVE" {
		t.Fatalf("project %s after the cancel and the sweep, want it restored", sw.status(projOne))
	}
}

// While a schedule of the cancelled deletion may still run, the account takes no new request: the new
// deletion would read the project as already going and leave it to nobody.
func TestService_RequestRefusedWhileACancelledDeletionsScheduleRuns(t *testing.T) {
	sw := newServiceWorld(t)
	sw.project(projOne, orgSolo)
	ctx := context.Background()
	sw.svc.SetBackground(func(func()) {})
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	var during error
	cancelMidSchedule(sw, ctx, func() { _, during = sw.svc.Request(ctx, alice, false) })
	sw.svc.RunDue(ctx)
	if during == nil {
		t.Fatal("a new request was taken while the cancelled deletion's schedule still ran")
	}
	sw.projects.onSchedule = nil
	for range 2 {
		sw.exec(`UPDATE account_deletions SET busy_until = now() - interval '1 second' WHERE status = 'restoring'`)
		sw.svc.RunDue(ctx)
	}
	if sw.status(projOne) != "ACTIVE" || sw.count(`SELECT count(*) FROM account_deletions`) != 0 {
		t.Fatalf("project %s, deletion rows %d once the schedule ended", sw.status(projOne), sw.count(`SELECT count(*) FROM account_deletions`))
	}
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatalf("a request once everything settled: %v", err)
	}
}

// A restore that keeps failing past the project's own grace: the project sweep's claim leaves the project to
// the restore, which brings it back once it succeeds.
func TestService_ProjectInAnOpenRestoreOutlivesItsGrace(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	sw.projects.failRestore = func(string) error { return errors.New("the project limit is reached") }
	if _, err := sw.svc.Cancel(ctx, sw.mail.cancelToken); err != nil {
		t.Fatal(err)
	}
	// The project sweep's claim, once the project's own grace is over: the claim does not read the date itself.
	if _, err := sw.pg.BeginDeletion(projOne, nil); err == nil {
		t.Fatal("the project sweep claimed a project an open restore still lists")
	}
	if sw.status(projOne) != pendingDeletion {
		t.Fatalf("project %s after the sweep's claim", sw.status(projOne))
	}
	sw.projects.failRestore = nil
	sw.svc.RunDue(ctx)
	if sw.status(projOne) != "ACTIVE" {
		t.Fatalf("project %s once the restore succeeds", sw.status(projOne))
	}
}

// endFailsOnce is the store whose first end of a restore fails, as a lost connection would.
type endFailsOnce struct {
	*accountdelete.PostgresStore
	failed bool
}

func (e *endFailsOnce) EndRestore(ctx context.Context, userID string, settled []string) (bool, error) {
	if !e.failed {
		e.failed = true
		return false, errors.New("connection reset")
	}
	return e.PostgresStore.EndRestore(ctx, userID, settled)
}

// A restore brought the project back but could not record it; the user then deleted the project again. The
// retry must leave that deletion alone: it is not the one the restore was for.
func TestService_RetryLeavesAProjectTheUserDeletedAgain(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	sw.svc = accountdelete.NewService(accountdelete.Deps{Store: &endFailsOnce{PostgresStore: sw.store}, Projects: sw.projects, Notifier: sw.mail})
	sw.svc.SetClock(func() time.Time { return baseTime })
	sw.svc.SetBackground(func(work func()) { work() })
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	if _, err := sw.svc.Cancel(ctx, sw.mail.cancelToken); err != nil {
		t.Fatal(err)
	}
	if sw.status(projOne) != "ACTIVE" {
		t.Fatalf("project %s after the cancel", sw.status(projOne))
	}
	// The user deletes the project again.
	sw.exec(`UPDATE database_instances SET status = 'PENDING_DELETION', deletion_due_at = now() + interval '7 days 1 hour' WHERE project_id = $1`, projOne)
	sw.exec(`UPDATE account_deletions SET busy_until = now() - interval '1 second' WHERE status = 'restoring'`)
	sw.svc.RunDue(ctx)
	if sw.status(projOne) != pendingDeletion {
		t.Fatalf("project %s after the retry: the user's own deletion was undone", sw.status(projOne))
	}
	if sw.count(`SELECT count(*) FROM account_deletions`) != 0 {
		t.Fatal("the restore did not end")
	}
}

// The cancel outran the deletion's stop: its first pass found the project still stopping and cancelled nothing.
// The stop then finished, and the user, whose account is on again, cancelled that deletion and deleted the
// project again. The sweep's retry cancels only the date the account deletion set, not the user's own.
func TestService_RetryLeavesADeletionMadeAfterAStopTheCancelOutran(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	ctx := context.Background()
	sw.svc.SetBackground(func(func()) {})
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	sw.projects.onSchedule = func(projectID string) error {
		sw.exec(`UPDATE database_instances SET status = 'PAUSING' WHERE project_id = $1`, projectID)
		sw.exec(expireLeaseSQL, alice)
		if _, err := sw.svc.Cancel(ctx, sw.mail.cancelToken); err != nil {
			sw.t.Errorf("cancel past the lease: %v", err)
		}
		return nil
	}
	sw.svc.RunDue(ctx)
	sw.projects.onSchedule = nil
	if sw.status(projOne) != pendingDeletion || sw.projects.wasRestored(projOne) {
		t.Fatalf("project %s: the cancel's first pass must find the project still stopping", sw.status(projOne))
	}
	// The user cancels that deletion and deletes the project again: a later due date.
	sw.exec(`UPDATE database_instances SET deletion_due_at = deletion_due_at + interval '1 hour' WHERE project_id = $1`, projOne)
	sw.exec(`UPDATE account_deletions SET busy_until = now() - interval '1 second' WHERE status = 'restoring'`)
	sw.svc.RunDue(ctx)
	if sw.status(projOne) != pendingDeletion || sw.projects.wasRestored(projOne) {
		t.Fatalf("project %s after the retry: the user's own later deletion was undone", sw.status(projOne))
	}
	if sw.count(`SELECT count(*) FROM account_deletions`) != 0 {
		t.Fatal("the restore did not end")
	}
}

// releaseDies is the store whose schedule releases never land, as when the schedule's process dies after the stop.
type releaseDies struct {
	*accountdelete.PostgresStore
}

func (releaseDies) ReleaseScheduling(context.Context, *accountdelete.SchedulingClaim, accountdelete.Queued) (bool, error) {
	return false, errors.New("connection reset")
}

// The cancel outran the schedule's stop, the stop then marked the project pending deletion, and the schedule
// died before its release: no due date was recorded. The sweep's restore still cancels that deletion.
func TestService_RestoreCancelsTheDeletionOfAScheduleThatNeverReleasedOnPostgres(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	sw.svc = accountdelete.NewService(accountdelete.Deps{Store: releaseDies{PostgresStore: sw.store}, Projects: sw.projects, Notifier: sw.mail})
	sw.svc.SetClock(func() time.Time { return baseTime })
	sw.svc.SetBackground(func(func()) {})
	sw.svc.SetRetryWait(0)
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	sw.projects.onSchedule = func(projectID string) error {
		sw.exec(`UPDATE database_instances SET status = 'PAUSING' WHERE project_id = $1`, projectID)
		sw.exec(expireLeaseSQL, alice)
		if _, err := sw.svc.Cancel(ctx, sw.mail.cancelToken); err != nil {
			sw.t.Errorf("cancel past the lease: %v", err)
		}
		return nil
	}
	sw.svc.RunDue(ctx)
	sw.projects.onSchedule = nil
	if sw.status(projOne) != pendingDeletion {
		t.Fatalf("project %s: the stop must mark it once the cancel went through", sw.status(projOne))
	}
	sw.exec(`UPDATE account_deletions SET busy_until = now() - interval '1 second' WHERE status = 'restoring'`)
	sw.svc.RunDue(ctx)
	if sw.status(projOne) != "ACTIVE" {
		t.Fatalf("project %s after the sweep: the deletion of a schedule that never released was left", sw.status(projOne))
	}
}
