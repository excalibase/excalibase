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

func TestAnAccountCancelledWhileItsBackupIsRetriedKeepsItsProject(t *testing.T) {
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
	pauses := NewPauseService(PauseServiceConfig{
		Instances: pg,
		Pausers:   map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: &fakePauser{}},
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
	require := func(when string, want domain.ProvisioningStage) *domain.DatabaseInstance {
		t.Helper()
		row, err := pg.FindByProjectID(graceProject)
		if err != nil || row == nil || row.Status != string(want) {
			t.Fatalf("%s: row = %+v err %v, want %s", when, row, err, want)
		}
		return row
	}

	now := time.Now()
	if _, err := acct.RequestDeletion(ctx, accountdelete.Request{UserID: "usr-alice", RequestedBy: accountdelete.RequestedBySelf, Now: now,
		DueAt: now.Add(accountdelete.GracePeriod), CancelHash: accountdelete.HashToken("cancel-token"), RefuseSuspended: true}); err != nil {
		t.Fatal(err)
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
