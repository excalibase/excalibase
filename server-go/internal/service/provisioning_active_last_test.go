package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1165: a project reads ACTIVE only after the last step of its build that can fail, and it is free for the
// next change from then on. Before, the row turned ACTIVE first: a change sent at once was told the project is
// busy, and a schedule that failed to register rolled back a project that already read ACTIVE.

// probingSchedules looks at the project from inside the registration of its backup schedule.
type probingSchedules struct {
	*recordingSchedules
	probe func(projectID string)
}

func (p *probingSchedules) Register(ctx context.Context, sched *domain.BackupSchedule) error {
	p.probe(sched.ProjectID)
	return p.recordingSchedules.Register(ctx, sched)
}

// probingEvents looks at the project as the platform is told of it.
type probingEvents struct{ probe func(projectID string) }

func (p *probingEvents) PublishPolicyChange(_ context.Context, evt domain.PolicyChangeEvent) {
	p.probe(evt.ProjectID)
}

func (p *probingEvents) PublishConfirmed(ctx context.Context, evt domain.PolicyChangeEvent) error {
	p.PublishPolicyChange(ctx, evt)
	return nil
}

func rowStatus(t *testing.T, svc *ProvisioningService, projectID string) string {
	t.Helper()
	row, err := svc.store.FindByProjectID(projectID)
	if err != nil || row == nil {
		t.Fatalf("read %s: %v", projectID, err)
	}
	return row.Status
}

// claimable reports whether another operation could take the project now, and gives it straight back.
func claimable(t *testing.T, svc *ProvisioningService, projectID string) bool {
	t.Helper()
	release, claimed, err := svc.claimer().Claim(context.Background(), projectID, OperationMaintenance)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if claimed {
		release()
	}
	return claimed
}

func createSingleHostPostgres(t *testing.T, svc *ProvisioningService) *domain.ProvisioningResponse {
	t.Helper()
	resp, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		PostgresVersion: "17", ProjectName: "shop", OrgID: "org1", DBType: domain.PostgreSQL,
	})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	return resp
}

func TestCreateSchedulesBackupsWhileItStillHoldsAProvisioningProject(t *testing.T) {
	svc, _, _ := setupSingleHostMySQL(t)
	var status string
	var free bool
	svc.SetBackupSchedules(&probingSchedules{recordingSchedules: newRecordingSchedules(), probe: func(id string) {
		status, free = rowStatus(t, svc, id), claimable(t, svc, id)
	}})

	createSingleHostPostgres(t, svc)

	if status != string(domain.StatusProvisioning) || free {
		t.Fatalf("while backups were scheduled the project read %q, free=%v; want PROVISIONING and held", status, free)
	}
}

func TestCreateWhoseScheduleFailsNeverReadsActive(t *testing.T) {
	svc, _, _ := setupSingleHostMySQL(t)
	schedules := newRecordingSchedules()
	schedules.fail = errors.New("store down")
	svc.SetBackupSchedules(schedules)

	resp := createSingleHostPostgres(t, svc)

	if got := rowStatus(t, svc, resp.ProjectID); got != string(domain.StageFailed) {
		t.Fatalf("the rolled back project reads %s, want FAILED", got)
	}
}

func TestANewProjectIsFreeForAChangeOnceItReadsActive(t *testing.T) {
	svc, _, _ := setupSingleHostMySQL(t)
	svc.SetBackupSchedules(newRecordingSchedules())
	var status string
	var free bool
	svc.SetProjectEventPublisher(&probingEvents{probe: func(id string) {
		status, free = rowStatus(t, svc, id), claimable(t, svc, id)
	}})

	createSingleHostPostgres(t, svc)

	if status != string(domain.StatusActive) || !free {
		t.Fatalf("as the platform was told, the project read %q, free=%v; want ACTIVE and free", status, free)
	}
}

// buildUnderTest is a service and the one build of it that is looked at, which answers the project it built.
type buildUnderTest func(t *testing.T) (*ProvisioningService, func() string)

func aCreate(t *testing.T) (*ProvisioningService, func() string) {
	svc, _, _ := setupProvisioningTest(t)
	return svc, func() string {
		resp, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
			PostgresVersion: "17", ProjectName: "shop", OrgID: "org1", DBType: domain.PostgreSQL,
		})
		if err != nil {
			t.Fatalf("Provision: %v", err)
		}
		return resp.ProjectID
	}
}

func anAddOfADatabase(t *testing.T) (*ProvisioningService, func() string) {
	svc, _, _ := setupProvisioningTest(t)
	created := createWithoutDatabase(t, svc)
	return svc, func() string {
		if _, err := svc.AddDatabase(context.Background(), created.ProjectID, addPostgres()); err != nil {
			t.Fatalf("AddDatabase: %v", err)
		}
		return created.ProjectID
	}
}

func anAddOfASecondDatabase(t *testing.T) (*ProvisioningService, func() string) {
	svc, _, _, container := containerService(t)
	addToContainer(t, svc, container)
	return svc, func() string { return addToContainer(t, svc, container).ProjectID }
}

func aRetryOfAFailedProject(t *testing.T) (*ProvisioningService, func() string) {
	f := newRetryFixture(t)
	return f.svc, func() string {
		if _, err := f.retry(); err != nil {
			t.Fatalf("retry: %v", err)
		}
		return f.projectID
	}
}

// The create's deferred release must not give back a lease another operation has taken since.
func TestAFinishedBuildNeverReleasesTheNextOperationsLease(t *testing.T) {
	builds := map[string]buildUnderTest{
		"create":                             aCreate,
		"add a database":                     anAddOfADatabase,
		"add a second database to a project": anAddOfASecondDatabase,
		"retry a failed project":             aRetryOfAFailedProject,
	}
	for name, setup := range builds {
		t.Run(name, func(t *testing.T) {
			svc, build := setup(t)
			var next func()
			svc.SetProjectEventPublisher(&probingEvents{probe: func(id string) {
				release, claimed, err := svc.claimer().Claim(context.Background(), id, OperationMaintenance)
				if err != nil || !claimed {
					t.Errorf("the next change was refused as the project became ACTIVE: claimed=%v err=%v", claimed, err)
					return
				}
				next = release
			}})

			id := build()

			if next == nil {
				t.Fatal("the platform was never told of the project")
			}
			if claimable(t, svc, id) {
				t.Fatal("the finished build gave back the next operation's lease")
			}
			next()
		})
	}
}

// A restored copy is not ACTIVE when it is registered: its data is still to be proved, so it stays held.
func TestAnUnverifiedRegistrationKeepsTheLease(t *testing.T) {
	h := newRegistrationHarness(t)
	given := false

	err := h.svc.RegisterProject(context.Background(), restoredInstance(), RegistrationOptions{
		Unverified: true, Registered: func() { given = true },
	})

	if err != nil || given {
		t.Fatalf("err=%v, lease given back=%v; want a registration that keeps it", err, given)
	}
}

// statusAtTouch records what the project read when its first activity was written.
type statusAtTouch struct {
	*fakeActivityStore
	read func(projectID string) string
	seen []string
}

func (s *statusAtTouch) TouchProjectActivity(ctx context.Context, projectID, source string, at time.Time) error {
	s.seen = append(s.seen, s.read(projectID))
	return s.fakeActivityStore.TouchProjectActivity(ctx, projectID, source, at)
}

// The idle pause judges an ACTIVE project by its last activity, and a retried project was created long ago.
func TestActivityIsRecordedBeforeTheProjectReadsActive(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	activity := &statusAtTouch{fakeActivityStore: &fakeActivityStore{}, read: func(id string) string { return rowStatus(t, svc, id) }}
	svc.SetActivityRecorder(NewActivityRecorder(ActivityRecorderConfig{Store: activity}))

	if _, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		PostgresVersion: "17", ProjectName: "shop", OrgID: "org1", DBType: domain.PostgreSQL,
	}); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	if len(activity.seen) != 1 || activity.seen[0] != string(domain.StatusProvisioning) {
		t.Fatalf("activity was written when the project read %v, want once, before ACTIVE", activity.seen)
	}
}

// A row this operation did not create may be another project's, so its id is proved free before anything is
// filed under it: scheduling first would overwrite the owner's schedule, and the rollback would delete it.
func TestRegisteringATakenIDNeverTouchesItsBackupSchedule(t *testing.T) {
	svc, store, _ := setupProvisioningTest(t)
	victim := victimProject()
	if err := store.Create(victim); err != nil {
		t.Fatalf("seed victim: %v", err)
	}
	schedules := newRecordingSchedules()
	svc.SetBackupSchedules(schedules)
	enabled := true
	taken := &domain.DatabaseInstance{
		ProjectID: victim.ProjectID, OrgID: "org1", DBType: domain.PostgreSQL, Tier: domain.Free,
		DeploymentMode: domain.ModeDocker, BackupEnabled: &enabled, Username: "u", Password: "p",
	}
	domain.BackfillInfra(taken)

	err := svc.RegisterProject(context.Background(), taken, RegistrationOptions{})

	if !errors.Is(err, storage.ErrProjectExists) || len(schedules.registered) != 0 || len(schedules.unregistered) != 0 {
		t.Fatalf("err=%v registered=%v unregistered=%v", err, schedules.registered, schedules.unregistered)
	}
}

// A pod that dies between the schedule and the ACTIVE write leaves a PROVISIONING project with a schedule.
func TestRecoveryOfACreateCutAfterItsScheduleStopsTheSchedule(t *testing.T) {
	svc, store, mock := setupProvisioningTest(t)
	svc.factory = provisioner.NewFactory(&hostProvisioner{})
	svc.SetDefaultDeploymentMode(domain.ModeDocker)
	schedules := newRecordingSchedules()
	svc.SetBackupSchedules(schedules)
	f := wireCreateFixture(svc, store, mock)
	row := f.startCut(t, postgresCreate())
	if err := schedules.Register(context.Background(), &domain.BackupSchedule{ProjectID: row.ProjectID}); err != nil {
		t.Fatalf("seed the schedule: %v", err)
	}
	f.claims.die(row.ProjectID)

	svc.RecoverInterruptedCreates(context.Background())

	if _, left := schedules.registered[row.ProjectID]; left {
		t.Fatal("the failed project's backup schedule still runs")
	}
}
