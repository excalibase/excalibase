//go:build integration

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// accountProjects mirrors cmd/server's projectLifecycle over the real services.
type accountProjects struct {
	svc *ProvisioningService
	pg  *postgres.Store
}

func (p accountProjects) ScheduleProjectDeletion(ctx context.Context, id string) (*time.Time, error) {
	s, err := p.svc.ScheduleDeletion(ctx, id, DeprovisionOptions{})
	if errors.Is(err, ErrDeletionStopFailed) {
		err = errors.Join(accountdelete.ErrProjectStopFailed, err)
	}
	if s == nil {
		return nil, err
	}
	return s.DeletionDueAt, err
}

func (p accountProjects) CancelProjectDeletion(ctx context.Context, id string) error {
	return p.svc.CancelAccountsDeletion(ctx, id)
}

func (p accountProjects) ReturnProjectUnprotected(ctx context.Context, id string) error {
	return p.svc.CancelAccountsDeletionUnprotected(ctx, id)
}

func (p accountProjects) DeleteProjectNow(context.Context, string) error { return errors.New("unused") }

func (p accountProjects) ProjectStatus(_ context.Context, id string) (string, error) {
	i, err := p.pg.FindByProjectID(id)
	if i == nil {
		return "", nil
	}
	return i.Status, err
}

func (p accountProjects) ProjectDeletion(_ context.Context, id string) (*time.Time, *time.Time, error) {
	i, err := p.pg.FindByProjectID(id)
	if i == nil {
		return nil, nil, err
	}
	return i.DeletionScheduledAt, i.DeletionDueAt, err
}

type silentAccountMail struct{ accountdelete.Notifier }

func (silentAccountMail) CanMail() bool                                                { return false }
func (silentAccountMail) AccountDeleted(context.Context, string)                       {}
func (silentAccountMail) DeletionRequested(context.Context, string, time.Time, string) {}

type cancelledAccountLab struct {
	pg       *postgres.Store
	acct     *accountdelete.PostgresStore
	svc      *ProvisioningService
	pauses   *PauseService
	pauser   *fakePauser
	backups  *unmakeableBackups
	accounts *accountdelete.Service
}

// newCancelledAccountLab is an account with one database whose deletion was just asked for, over a real database.
func newCancelledAccountLab(t *testing.T) cancelledAccountLab {
	t.Helper()
	ctx := context.Background()
	pg := pgstore.New(t)
	acct := accountdelete.NewPostgresStore(pg.DB())
	acct.SetOwnerGrant(postgres.GrantOrgOwnerInTx)
	if err := pg.CreateUser(ctx, &domain.User{ID: "usr-alice", Username: "usr-alice", Email: "a@example.test", PasswordHash: "x", Role: "user", Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := pg.CreateOrg(ctx, &domain.Org{ID: "org1", Name: "org1", Slug: "org1", Tier: "free", OwnerID: "usr-alice"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.DB().Exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ('org1','usr-alice','owner')`); err != nil {
		t.Fatal(err)
	}
	mock := k8s.NewMockClient()
	mock.WildcardPodReady = true
	mock.Capacity = roomyNodes(5)
	mock.SetupPostgreSQLMock(graceProject, "org1-"+graceProject, 1)
	svc := NewProvisioningService(pg, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, "")), mock)
	svc.SetOrgStore(testOrgs())
	svc.SetVault(newFakeVault())
	svc.SetContainerStore(pg)
	withBackupTarget(t, svc)
	backups := &unmakeableBackups{outcome: backupStatusFailed}
	pauser := &fakePauser{}
	pauses := NewPauseService(PauseServiceConfig{
		Instances: pg,
		Pausers:   map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: pauser},
		Backups:   backups,
		Poller:    provisioner.Poller{Interval: time.Second, Timeout: 5 * time.Second, Now: stepClock(), After: instantAfter},
	})
	pauses.SetBackgroundRunner(func(run func()) { run() })
	pauses.SetAccountDeletions(acct)
	svc.SetDeletionPauser(pauses)
	svc.SetBackupPurger(newTestPurger(newFakeObjectDeleter()))
	svc.SetRetainedBackupStore(pg)
	saveActiveProject(t, svc, graceProject)
	accounts := accountdelete.NewService(accountdelete.Deps{Store: acct, Projects: accountProjects{svc, pg}, Notifier: silentAccountMail{}})
	now := time.Now()
	if _, err := acct.RequestDeletion(ctx, accountdelete.Request{UserID: "usr-alice", RequestedBy: accountdelete.RequestedBySelf, Now: now,
		DueAt: now.Add(accountdelete.GracePeriod), CancelHash: accountdelete.HashToken("cancel-token"), RefuseSuspended: true}); err != nil {
		t.Fatal(err)
	}
	return cancelledAccountLab{pg: pg, acct: acct, svc: svc, pauses: pauses, pauser: pauser, backups: backups, accounts: accounts}
}

func TestAnAccountCancelledWhileItsBackupIsRetriedKeepsItsProject(t *testing.T) {
	ctx := context.Background()
	lab := newCancelledAccountLab(t)
	pg, svc, pauses, backups, accounts := lab.pg, lab.svc, lab.pauses, lab.backups, lab.accounts
	require := func(when string, want domain.ProvisioningStage) *domain.DatabaseInstance {
		t.Helper()
		row, err := pg.FindByProjectID(graceProject)
		if err != nil || row == nil || row.Status != string(want) {
			t.Fatalf("%s: row = %+v err %v, want %s", when, row, err, want)
		}
		return row
	}

	accounts.RunDue(ctx)
	require("first pass", domain.StatusPausing)
	if _, err := accounts.Cancel(ctx, "cancel-token"); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	// The cancel itself drops the deletion: a good backup afterwards has nothing to finish.
	require("at the cancel", domain.StatusActive)
	backups.outcome = backupStatusCompleted
	if err := pauses.PauseStuck(ctx, graceProject, PauseReasonDeletion, func() error { return nil }); err == nil {
		t.Fatal("the stop was still to be finished after the cancel")
	}
	svc.RunDueDeletions(ctx)
	accounts.RunDue(ctx)
	if row := require("after the sweeps", domain.StatusActive); row.DeletionScheduledAt != nil || row.PauseReason != "" {
		t.Fatalf("a deletion stays recorded: %v %q", row.DeletionScheduledAt, row.PauseReason)
	}
}

// A resume the cancel asked for can be refused for good: the database's data is gone, and its backups are all the
// customer has left. The deletion the account asked for must not come back and take them.
func TestARefusedResumeAfterACancelKeepsTheProjectAndItsBackups(t *testing.T) {
	ctx := context.Background()
	lab := newCancelledAccountLab(t)
	row := func() *domain.DatabaseInstance {
		t.Helper()
		inst, err := lab.pg.FindByProjectID(graceProject)
		if err != nil || inst == nil {
			t.Fatalf("read the project: %v", err)
		}
		return inst
	}
	lab.backups.outcome = "running"
	lab.accounts.RunDue(ctx)
	lab.backups.outcome = backupStatusCompleted
	if err := lab.pauses.PauseStuck(ctx, graceProject, PauseReasonDeletion, func() error { return nil }); err != nil {
		t.Fatalf("finish the stop: %v", err)
	}
	lab.pauser.resumeErr = domain.ErrDatabaseDataGone
	if _, err := lab.accounts.Cancel(ctx, "cancel-token"); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	// Every later pass, past the lease that holds the cancelled deletion's row open.
	if _, err := lab.pg.DB().Exec(`UPDATE account_deletions SET busy_since = busy_since - interval '1 day', restored_at = restored_at - interval '1 second', busy_until = now()`); err != nil {
		t.Fatal(err)
	}
	lab.accounts.RunDue(ctx)
	lab.svc.RunDueDeletions(ctx)
	for _, days := range []time.Duration{8, 30} {
		lab.svc.deletionNow = func() time.Time { return time.Now().Add(days * 24 * time.Hour) }
		lab.svc.RunDueDeletions(ctx)
		if purged := lab.svc.PurgeDueRetainedBackups(ctx).Purged; len(purged) != 0 {
			t.Errorf("day %d: the kept backups were purged: %v", days, purged)
		}
	}
	after := row()
	if after.Status != string(domain.StatusPaused) || after.DeletionScheduledAt != nil || after.DeletionDueAt != nil || after.PauseReason == PauseReasonDeletion {
		t.Fatalf("status %s, scheduled %v, due %v, reason %q", after.Status, after.DeletionScheduledAt, after.DeletionDueAt, after.PauseReason)
	}
	if after.FailureReason != domain.ErrDatabaseDataGone.Error() {
		t.Fatalf("says %q", after.FailureReason)
	}
}
