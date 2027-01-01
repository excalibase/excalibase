//go:build integration

package main

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// EXC-1260: cancelling an account deletion drops every project deletion it asked for, whatever state it is in.

const (
	leaver      = "user-leaver"
	leaverOrg   = "org-leaver"
	leaverDB    = "proj-leaver"
	cancelToken = "cancel-token"
)

type cancelPauser struct{ stopped bool }

func (p *cancelPauser) StopReplication(context.Context, string, string) error { return nil }
func (p *cancelPauser) Pause(context.Context, string, string) error           { p.stopped = true; return nil }
func (p *cancelPauser) Resume(context.Context, string, string) error          { p.stopped = false; return nil }
func (p *cancelPauser) WorkloadStopped(context.Context, string, string) (bool, error) {
	return p.stopped, nil
}

type cancelBackups struct {
	status   string
	triggers int
}

func (b *cancelBackups) BackupsConfigured(string) (bool, error) { return true, nil }
func (b *cancelBackups) TriggerManualBackup(context.Context, string) (map[string]interface{}, error) {
	b.triggers++
	return map[string]interface{}{"id": "bk-1"}, nil
}
func (b *cancelBackups) BackupStatus(context.Context, string, string) (string, error) {
	return b.status, nil
}
func (b *cancelBackups) LatestBackupID(context.Context, string) (string, error) { return "bk-1", nil }

type cancelWorld struct {
	t        *testing.T
	pg       *postgres.Store
	prov     *service.ProvisioningService
	pause    *service.PauseService
	accounts *accountdelete.Service
	store    *accountdelete.PostgresStore
	backups  *cancelBackups
	runs     []func()
}

func newCancelWorld(t *testing.T) *cancelWorld {
	t.Helper()
	ctx := context.Background()
	w := &cancelWorld{t: t, pg: pgstore.New(t), backups: &cancelBackups{status: "COMPLETED"}}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(w.pg.CreateUser(ctx, &domain.User{ID: leaver, Username: leaver, Email: leaver + "@example.test", PasswordHash: "x", Role: "user", Active: true}))
	must(w.pg.CreateOrg(ctx, &domain.Org{ID: leaverOrg, Name: leaverOrg, Slug: leaverOrg, Tier: "FREE", OwnerID: leaver}))
	must(w.pg.Create(&domain.DatabaseInstance{ProjectID: leaverDB, OrgID: leaverOrg, Status: string(domain.StatusActive),
		DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Namespace: "ns-leaver"}))
	claimer := service.NewAdvisoryOperationClaimer(w.pg.LifecycleLock)
	w.prov = service.NewProvisioningService(w.pg, nil, nil)
	w.prov.SetOperationClaimer(claimer)
	w.prov.SetContainerStore(w.pg)
	w.prov.SetOrgStore(w.pg)
	w.pause = service.NewPauseService(service.PauseServiceConfig{Instances: w.pg,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: &cancelPauser{}}, Backups: w.backups,
		Claimer: claimer,
		Poller:  provisioner.Poller{Interval: time.Millisecond, Timeout: 20 * time.Millisecond}})
	w.pause.SetBackgroundRunner(func(run func()) { w.runs = append(w.runs, run) })
	wireDeletionPause(w.prov, w.pause)
	w.store = accountdelete.NewPostgresStore(w.pg.DB())
	w.pause.SetAccountDeletions(w.store)
	w.accounts = accountdelete.NewService(accountdelete.Deps{Store: w.store, Projects: projectLifecycle{prov: w.prov, store: w.pg}})
	return w
}

func (w *cancelWorld) askToLeave() {
	w.t.Helper()
	now := time.Now().UTC()
	if _, err := w.store.RequestDeletion(context.Background(), accountdelete.Request{UserID: leaver, RequestedBy: accountdelete.RequestedBySelf,
		Now: now, DueAt: now.Add(accountdelete.GracePeriod), CancelHash: accountdelete.HashToken(cancelToken)}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *cancelWorld) cancel() {
	w.t.Helper()
	if _, err := w.accounts.Cancel(context.Background(), cancelToken); err != nil {
		w.t.Fatalf("cancel: %v", err)
	}
}

// finish runs what was started in the background.
func (w *cancelWorld) finish() {
	for len(w.runs) > 0 {
		run := w.runs[0]
		w.runs = w.runs[1:]
		run()
	}
}

// later is every sweep that could still act: the account's, the stuck pause's and the deletion's.
func (w *cancelWorld) later() {
	ctx := context.Background()
	for range 2 {
		w.accounts.RunDue(ctx)
		w.finish()
		_ = w.pause.PauseStuck(ctx, leaverDB, service.PauseReasonDeletion, func() error { return nil })
		w.prov.RunDueDeletions(ctx)
		w.finish()
	}
}

func (w *cancelWorld) row() *domain.DatabaseInstance {
	w.t.Helper()
	inst, err := w.pg.FindByProjectID(leaverDB)
	if err != nil || inst == nil {
		w.t.Fatalf("read the project: %v", err)
	}
	return inst
}

func (w *cancelWorld) inUseWithNoDeletion() {
	w.t.Helper()
	if inst := w.row(); inst.Status != string(domain.StatusActive) || inst.DeletionScheduledAt != nil || inst.DeletionDueAt != nil {
		w.t.Fatalf("status %s, scheduled %v, due %v, says %q", inst.Status, inst.DeletionScheduledAt, inst.DeletionDueAt, inst.FailureReason)
	}
}

func TestCancel_BeforeTheFirstTry(t *testing.T) {
	w := newCancelWorld(t)
	w.askToLeave()
	w.cancel()
	w.later()
	w.inUseWithNoDeletion()
	if w.backups.triggers != 0 {
		t.Fatalf("backups started = %d", w.backups.triggers)
	}
}

func TestCancel_WhileTheBackupStillRuns(t *testing.T) {
	w := newCancelWorld(t)
	w.backups.status = "running"
	w.askToLeave()
	w.accounts.RunDue(context.Background())
	if inst := w.row(); inst.Status != string(domain.StatusPausing) {
		t.Fatalf("status %s, want PAUSING", inst.Status)
	}
	w.cancel()
	w.finish()
	w.backups.status = "COMPLETED"
	w.later()
	w.inUseWithNoDeletion()
}

func TestCancel_InTheRetryWindow(t *testing.T) {
	w := newCancelWorld(t)
	w.backups.status = "FAILED"
	w.askToLeave()
	w.accounts.RunDue(context.Background())
	w.finish()
	if inst := w.row(); inst.Status != string(domain.StatusPausing) {
		t.Fatalf("status %s, want PAUSING", inst.Status)
	}
	w.cancel()
	w.finish()
	w.backups.status = "COMPLETED"
	w.later()
	w.inUseWithNoDeletion()
}

func TestCancel_AfterTheStopBeforeTheSchedule(t *testing.T) {
	w := newCancelWorld(t)
	w.backups.status = "running"
	w.askToLeave()
	w.accounts.RunDue(context.Background())
	w.finish()
	w.backups.status = "COMPLETED"
	if err := w.pause.PauseStuck(context.Background(), leaverDB, service.PauseReasonDeletion, func() error { return nil }); err != nil {
		t.Fatalf("finish the stop: %v", err)
	}
	if inst := w.row(); inst.Status != string(domain.StatusPaused) {
		t.Fatalf("status %s, want PAUSED", inst.Status)
	}
	w.cancel()
	w.finish()
	w.later()
	w.inUseWithNoDeletion()
}

func TestCancel_OnceScheduled(t *testing.T) {
	w := newCancelWorld(t)
	w.askToLeave()
	w.accounts.RunDue(context.Background())
	w.finish()
	if inst := w.row(); inst.Status != string(domain.StatusPendingDeletion) {
		t.Fatalf("status %s, want PENDING_DELETION", inst.Status)
	}
	w.cancel()
	w.later()
	if inst := w.row(); domain.IsDeletionStatus(inst.Status) || inst.Status == string(domain.StatusPendingDeletion) || inst.DeletionDueAt != nil {
		t.Fatalf("status %s, due %v", inst.Status, inst.DeletionDueAt)
	}
}

func TestCancel_LeavesTheCustomersOwnDeletion(t *testing.T) {
	w := newCancelWorld(t)
	if _, err := w.prov.ScheduleDeletion(context.Background(), leaverDB, service.DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	w.finish()
	before := w.row()
	w.askToLeave()
	w.accounts.RunDue(context.Background())
	w.cancel()
	w.later()
	after := w.row()
	if after.Status != string(domain.StatusPendingDeletion) || after.DeletionDueAt == nil || !after.DeletionDueAt.Equal(*before.DeletionDueAt) {
		t.Fatalf("status %s, due %v, was %v", after.Status, after.DeletionDueAt, before.DeletionDueAt)
	}
}

// cancelAtTheWrite cancels between the read of the project and the write of its schedule.
type cancelAtTheWrite struct {
	*postgres.Store
	cancel func()
}

func (s *cancelAtTheWrite) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if inst.Status == string(domain.StatusPendingDeletion) && s.cancel != nil {
		cancel := s.cancel
		s.cancel = nil
		cancel()
	}
	return s.Store.UpdateIfStatus(inst, expected)
}

// The platform's own sweep schedules a stopped project outside the account deletion's lease: the cancel can land
// between its read of the project and its write of the schedule.
func TestCancel_BetweenTheReadAndTheWriteOfTheSchedule(t *testing.T) {
	w := newCancelWorld(t)
	racing := &cancelAtTheWrite{Store: w.pg}
	w.prov = service.NewProvisioningService(racing, nil, nil)
	w.prov.SetOperationClaimer(service.NewAdvisoryOperationClaimer(w.pg.LifecycleLock))
	w.prov.SetContainerStore(w.pg)
	w.prov.SetOrgStore(w.pg)
	wireDeletionPause(w.prov, w.pause)
	w.accounts = accountdelete.NewService(accountdelete.Deps{Store: w.store, Projects: projectLifecycle{prov: w.prov, store: w.pg}})
	w.backups.status = "running"
	w.askToLeave()
	w.accounts.RunDue(context.Background())
	w.backups.status = "COMPLETED"
	if err := w.pause.PauseStuck(context.Background(), leaverDB, service.PauseReasonDeletion, func() error { return nil }); err != nil {
		t.Fatalf("finish the stop: %v", err)
	}
	// The cancel's own drop cannot take the project: the sweep holds it.
	racing.cancel = w.cancel
	w.prov.RunDueDeletions(context.Background())
	if racing.cancel != nil {
		t.Fatal("the schedule was never written")
	}
	if inst := w.row(); inst.Status == string(domain.StatusPendingDeletion) {
		t.Fatalf("scheduled for a cancelled account deletion, due %v", inst.DeletionDueAt)
	}
	w.finish()
	w.later()
	w.inUseWithNoDeletion()
}

func TestCancel_InTheMiddleOfALongWait(t *testing.T) {
	w := newCancelWorld(t)
	w.backups.status = "FAILED"
	w.askToLeave()
	w.accounts.RunDue(context.Background())
	w.finish()
	// Two hours in: the next try is hours away.
	inst := w.row()
	first := inst.DeletionScheduledAt.Add(-2 * time.Hour)
	inst.DeletionScheduledAt = &first
	if err := w.pg.Update(inst); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.DB().Exec(`UPDATE account_deletions SET requested_at = requested_at - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	tried := w.backups.triggers
	w.cancel()
	w.finish()
	w.later()
	w.inUseWithNoDeletion()
	if w.backups.triggers != tried {
		t.Fatalf("%d more backups after the cancel", w.backups.triggers-tried)
	}
}

// queuedByALostServer leaves the account as a server does that is lost while it stops the project: the project is on the
// account's list, and the lease on it has run out.
func (w *cancelWorld) queuedByALostServer() {
	w.t.Helper()
	ctx := context.Background()
	claim, err := w.store.ClaimScheduling(ctx, leaver)
	if err != nil || claim == nil {
		w.t.Fatalf("claim: %v, %v", claim, err)
	}
	if err := w.store.SetQueued(ctx, claim, leaverDB, true); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.pg.DB().Exec(`UPDATE account_deletions SET busy_until = now() - interval '1 minute', busy_since = now() - interval '1 day' WHERE user_id = $1`, leaver); err != nil {
		w.t.Fatal(err)
	}
}

// A project without a database records its deletion while it reads ACTIVE. Its server was lost right then: a cancel
// takes the record back, and without one the deletion is finished.
func TestCancel_OfAProjectWithoutADatabaseWhoseServerWasLost(t *testing.T) {
	lost := func(t *testing.T) *cancelWorld {
		w := newCancelWorld(t)
		if _, err := w.pg.DB().Exec(`UPDATE database_instances SET no_database = true WHERE project_id = $1`, leaverDB); err != nil {
			t.Fatal(err)
		}
		w.askToLeave()
		w.queuedByALostServer()
		inst, at := w.row(), time.Now().UTC()
		inst.PauseReason, inst.DeletionScheduledAt = service.PauseReasonDeletion, &at
		if err := w.pg.Update(inst); err != nil {
			t.Fatal(err)
		}
		return w
	}
	t.Run("cancelled", func(t *testing.T) {
		w := lost(t)
		w.cancel()
		w.later()
		w.inUseWithNoDeletion()
		if reason := w.row().PauseReason; reason != "" {
			t.Fatalf("still says %q", reason)
		}
	})
	t.Run("not cancelled", func(t *testing.T) {
		w := lost(t)
		w.prov.RunDueDeletions(context.Background())
		if inst := w.row(); inst.Status != string(domain.StatusPendingDeletion) {
			t.Fatalf("status %s, want PENDING_DELETION", inst.Status)
		}
	})
}
