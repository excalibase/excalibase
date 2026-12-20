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

// EXC-1036 review: a sweep that removes what a restore made must never remove a restore that is alive. An old
// heartbeat is not death (a database outage ages every live job), so a job is taken only after the same stamp is
// seen twice, two beat intervals apart; it is taken away from its owner before anything is removed; a project
// is claimed only while it is still RESTORING or FAILED; and the owner that finds itself taken stops.

const livePeer = "peer-replica"

// liveJob files a RUNNING job whose owner is alive: it has beaten at the fixture's clock.
func (f *settleFixture) liveJob(t *testing.T) {
	t.Helper()
	err := f.jobs.UpsertRestoreJob(context.Background(), &domain.RestoreJob{ID: "job1", SourceProjectID: settleSource,
		NewProjectID: settleTarget, Mode: domain.RestoreModeNewProject, Status: domain.RestoreStatusRunning, Owner: livePeer})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *settleFixture) sweepOnce(t *testing.T) {
	t.Helper()
	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (f *settleFixture) untouched(t *testing.T) {
	t.Helper()
	if !f.mock.Namespaces["org1-"+settleTarget] {
		t.Fatal("the namespace of a live restore was deleted")
	}
	if got := f.job(t); got.Status != domain.RestoreStatusRunning || got.Owner != livePeer {
		t.Fatalf("job %s owned by %s: a live restore was taken", got.Status, got.Owner)
	}
	if f.jobs.fences != 0 {
		t.Fatalf("%d fences taken", f.jobs.fences)
	}
}

func TestAnOutageOfFiveMinutesDoesNotKillALiveRestoreWhenTheSweeperAnswersFirst(t *testing.T) {
	f := newSettleFixture(t)
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.liveJob(t)
	f.clock.advance(5 * time.Minute) // the platform database was away: nobody could beat

	f.sweepOnce(t) // the other pod answers first: every live job looks silent
	f.untouched(t)
	f.jobs.beatAs(livePeer, "job1") // the owner's next beat
	f.clock.advance(restoreSilenceMargin(defaultRestoreHeartbeat))
	f.sweepOnce(t)
	f.untouched(t)
}

func TestAnOutageBetweenTwoLooksIsNotSilence(t *testing.T) {
	f := newSettleFixture(t)
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.liveJob(t)
	f.clock.advance(2 * defaultRestoreHeartbeatStale)
	f.sweepOnce(t) // a first look: silent so far
	f.jobs.findErr = errors.New("db down")
	f.clock.advance(5 * time.Minute)
	if err := f.orch.SweepAbandoned(context.Background()); err == nil {
		t.Fatal("an unanswered look was not reported")
	}
	f.jobs.findErr = nil
	f.sweepOnce(t) // the database answers: the same stamp, but the outage lay between the looks
	f.untouched(t)
	f.clock.advance(restoreSilenceMargin(defaultRestoreHeartbeat))
	f.jobs.beatAs(livePeer, "job1")
	f.sweepOnce(t)
	f.untouched(t)
}

func TestARestoreWhoseOwnerReallyDiedIsSettledAfterTwoLooksAndSaysHowLong(t *testing.T) {
	f := newSettleFixture(t)
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.abandoned(t, domain.RestoreModeNewProject) // silent for longer than the stale bound already
	f.sweepOnce(t)                               // first look
	f.clock.advance(restoreSilenceMargin(defaultRestoreHeartbeat) - time.Second)
	f.sweepOnce(t) // one second short of the margin: still only a look
	if f.job(t).Status != domain.RestoreStatusRunning || !f.mock.Namespaces["org1-"+settleTarget] {
		t.Fatal("a job was taken before the margin had passed")
	}
	f.clock.advance(time.Second)
	f.sweepOnce(t)
	if got := f.job(t); got.Status != domain.RestoreStatusFailed || f.mock.Namespaces["org1-"+settleTarget] {
		t.Fatalf("job %s, namespace %v", got.Status, f.mock.Namespaces["org1-"+settleTarget])
	}
}

func TestARestartOfTheSweeperStartsTheLooksOver(t *testing.T) {
	f := newSettleFixture(t)
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.abandoned(t, domain.RestoreModeNewProject)
	f.sweepOnce(t)
	f.clock.advance(restoreSilenceMargin(defaultRestoreHeartbeat))
	fresh := ownedOrchestrator(f.jobs, "restarted-replica", f.clock) // memory gone
	fresh.SetTargetSettler(f.svc)
	if err := fresh.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.job(t).Status != domain.RestoreStatusRunning {
		t.Fatal("a restarted sweeper took a job on a look it never made")
	}
}

// activeBeforeTheClaim is a store whose project the owner makes ACTIVE between the sweep's read and its claim.
type activeBeforeTheClaim struct{ *storage.FileSystemStore }

func (s activeBeforeTheClaim) BeginDeletionIfStatus(id string, del *bool, allowed ...string) (bool, error) {
	row, _ := s.FindByProjectID(id)
	active := row.Clone()
	active.Status, active.CurrentStage = string(domain.StatusActive), domain.StageCompleted
	if err := s.Update(active); err != nil {
		return false, err
	}
	return s.FileSystemStore.BeginDeletionIfStatus(id, del, allowed...)
}

func TestAProjectTheOwnerMadeActiveBetweenTheReadAndTheClaimStaysAndTheJobCompletes(t *testing.T) {
	f := newSettleFixture(t)
	if err := f.fs.Create(f.targetRow(domain.StatusRestoring, settleSource)); err != nil {
		t.Fatal(err)
	}
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.svc.store = activeBeforeTheClaim{f.fs}
	f.abandoned(t, domain.RestoreModeNewProject)
	if err := f.sweep(); err != nil {
		t.Fatal(err)
	}
	if row, _ := f.fs.FindByProjectID(settleTarget); row == nil || row.Status != string(domain.StatusActive) {
		t.Fatal("a finished project was deleted")
	}
	if !f.mock.Namespaces["org1-"+settleTarget] {
		t.Fatal("a finished project lost its namespace")
	}
	if got := f.job(t); got.Status != domain.RestoreStatusCompleted {
		t.Fatalf("job %s", got.Status)
	}
}

// filedOnTheSecondRead is a store where the owner files its row ACTIVE after the sweep's first read of the
// target found none.
type filedOnTheSecondRead struct {
	*storage.FileSystemStore
	reads int
	row   *domain.DatabaseInstance
}

func (s *filedOnTheSecondRead) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	if id == settleTarget {
		s.reads++
		if s.reads == 2 {
			if err := s.FileSystemStore.Create(s.row); err != nil {
				return nil, err
			}
		}
	}
	return s.FileSystemStore.FindByProjectID(id)
}

func TestARowFiledBetweenTheReadAndTheRemovalOfAnUnfiledRestoreIsNotRemovedFromUnderIt(t *testing.T) {
	f := newSettleFixture(t)
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.svc.store = &filedOnTheSecondRead{FileSystemStore: f.fs, row: f.targetRow(domain.StatusActive, settleSource)}
	f.abandoned(t, domain.RestoreModeNewProject)
	if err := f.sweep(); err != nil {
		t.Fatal(err)
	}
	if !f.mock.Namespaces["org1-"+settleTarget] {
		t.Fatal("the namespace of a project filed meanwhile was deleted")
	}
	if row, _ := f.fs.FindByProjectID(settleTarget); row == nil || row.Status != string(domain.StatusActive) {
		t.Fatal("the project filed meanwhile is gone")
	}
	if got := f.job(t); got.Status != domain.RestoreStatusCompleted {
		t.Fatalf("job %s", got.Status)
	}
}

func TestARowFiledMeanwhileAsRestoringIsRemovedByTheProjectsOwnTeardown(t *testing.T) {
	f := newSettleFixture(t)
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.mock.SetupPostgreSQLMock(settleTarget, "org1-"+settleTarget, 1)
	f.svc.store = &filedOnTheSecondRead{FileSystemStore: f.fs, row: f.targetRow(domain.StatusRestoring, settleSource)}
	f.abandoned(t, domain.RestoreModeNewProject)
	if err := f.sweep(); err != nil {
		t.Fatal(err)
	}
	if row, _ := f.fs.FindByProjectID(settleTarget); row != nil {
		t.Fatalf("the half-restored copy is still listed: %s", row.Status)
	}
	if got := f.job(t); got.Status != domain.RestoreStatusFailed {
		t.Fatalf("job %s", got.Status)
	}
}

func TestARemovalThatFailsOnceIsFinishedByAnotherPod(t *testing.T) {
	f := newSettleFixture(t)
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.abandoned(t, domain.RestoreModeNewProject)
	f.mock.DeleteNamespaceError = errors.New("api server unreachable")
	if err := f.sweep(); err != nil {
		t.Fatal(err)
	}
	// The job is the sweeper's now but is not finished: it does not read as done before the removal is.
	if got := f.job(t); got.Status != domain.RestoreStatusRunning || got.Owner != f.orch.fencedBy() {
		t.Fatalf("job %s owned by %s", got.Status, got.Owner)
	}
	f.mock.DeleteNamespaceError = nil
	// The first pod is gone; a second pod finds the fenced job silent in its turn.
	other := ownedOrchestrator(f.jobs, "other-replica", f.clock)
	other.SetTargetSettler(f.svc)
	f.clock.advance(2 * defaultRestoreHeartbeatStale)
	if err := other.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.clock.advance(restoreSilenceMargin(defaultRestoreHeartbeat))
	if err := other.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.job(t); got.Status != domain.RestoreStatusFailed || f.mock.Namespaces["org1-"+settleTarget] {
		t.Fatalf("job %s, namespace %v", got.Status, f.mock.Namespaces["org1-"+settleTarget])
	}
}

func TestAJobThatCannotBeEndedAfterTheRemovalIsEndedByTheNextPass(t *testing.T) {
	f := newSettleFixture(t)
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.abandoned(t, domain.RestoreModeNewProject)
	f.jobs.settleErr = errors.New("db down")
	if err := f.sweep(); err != nil {
		t.Fatal(err)
	}
	if f.job(t).Status != domain.RestoreStatusRunning {
		t.Fatal("a job whose end was not written reads as finished")
	}
	f.jobs.settleErr = nil
	f.clock.advance(2 * defaultRestoreHeartbeatStale)
	if err := f.sweep(); err != nil {
		t.Fatal(err)
	}
	if f.job(t).Status != domain.RestoreStatusFailed {
		t.Fatal("the next pass did not end it")
	}
}

func TestAnInPlaceJobIsTakenOnlyAfterTwoLooksAndItsTargetIsThenMarked(t *testing.T) {
	f := newSettleFixture(t)
	if err := f.fs.Create(f.targetRow(domain.StatusRestoring, "")); err != nil {
		t.Fatal(err)
	}
	f.orch.instances = f.fs
	row, _ := f.fs.FindByProjectID(settleTarget)
	row.RestoredFromProjectID = ""
	_ = f.fs.Update(row)
	if err := f.jobs.UpsertRestoreJob(context.Background(), &domain.RestoreJob{ID: "job1", SourceProjectID: settleSource,
		NewProjectID: settleTarget, Mode: domain.RestoreModeInPlace, Status: domain.RestoreStatusRunning, Owner: "dead-replica"}); err != nil {
		t.Fatal(err)
	}
	f.clock.advance(2 * defaultRestoreHeartbeatStale)
	f.sweepOnce(t)
	if f.job(t).Status != domain.RestoreStatusRunning {
		t.Fatal("an in-place job was failed on one look")
	}
	f.clock.advance(restoreSilenceMargin(defaultRestoreHeartbeat))
	f.sweepOnce(t)
	if got := f.job(t); got.Status != domain.RestoreStatusFailed || got.FailureReason != abandonedRestoreReason {
		t.Fatalf("job %s / %q", got.Status, got.FailureReason)
	}
	if after, _ := f.fs.FindByProjectID(settleTarget); after.CurrentStep != restoreInterruptedStep {
		t.Fatalf("the project was not marked: %q", after.CurrentStep)
	}
}

// The owner's side: a restore that finds its job taken stops, writes nothing and removes nothing.

func TestARestoreWhoseJobWasTakenIsToldBeforeItMakesAProjectActive(t *testing.T) {
	clock := &movableClock{t: time.Unix(2_000_000, 0)}
	jobs := newFakeJobs()
	jobs.clock = clock.now
	owner := NewRestoreOrchestrator(RestoreOrchestratorConfig{Slots: &fixedSlots{}, Jobs: jobs, InstanceID: "owner", Now: clock.now, Heartbeat: time.Hour})
	reached, proceed, told := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	owner.SetSteps([]RestoreStep{{Name: "restoring", Run: func(ctx context.Context, _ *domain.RestoreJob) error {
		close(reached)
		<-proceed
		err := ConfirmRestoreHeld(ctx)
		told <- err
		return err
	}}})
	job := startedJob(t, owner)
	<-reached
	stored, _ := jobs.FindRestoreJob(context.Background(), "src", job.ID)
	if ok, err := jobs.FenceRestoreJob(context.Background(), job.ID, "owner", stored.HeartbeatAt, "settling-x"); err != nil || !ok {
		t.Fatalf("fence: %v %v", ok, err)
	}
	close(proceed)
	if err := <-told; !errors.Is(err, ErrRestoreJobTaken) {
		t.Fatalf("a taken restore was told %v", err)
	}
	// Its own failure write is refused: it never overwrites what the sweep settles.
	time.Sleep(20 * time.Millisecond)
	if got, _ := jobs.FindRestoreJob(context.Background(), "src", job.ID); got.Status != domain.RestoreStatusRunning || got.Owner != "settling-x" {
		t.Fatalf("job %s owned by %s", got.Status, got.Owner)
	}
}

func TestARestoreThatIsStillHeldIsNotTold(t *testing.T) {
	jobs := newFakeJobs()
	owner := NewRestoreOrchestrator(RestoreOrchestratorConfig{Slots: &fixedSlots{}, Jobs: jobs, InstanceID: "owner", Heartbeat: time.Hour})
	told := make(chan error, 1)
	owner.SetSteps([]RestoreStep{{Name: "restoring", Run: func(ctx context.Context, _ *domain.RestoreJob) error {
		told <- ConfirmRestoreHeld(ctx)
		return nil
	}}})
	startedJob(t, owner)
	if err := <-told; err != nil {
		t.Fatalf("a held restore was told %v", err)
	}
	if err := ConfirmRestoreHeld(context.Background()); err != nil {
		t.Fatalf("outside a restore: %v", err)
	}
}

func TestARestoreThatStoppedBecauseItsJobWasTakenRemovesNothingItself(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(ErrRestoreJobTaken)
	pc := provisioner.NewProvisionContext(nil, nil)
	removed := false
	pc.RegisterCleanup("remove the namespace", func(context.Context) error { removed = true; return nil })
	f := newSettleFixture(t)
	got := failRestore(ctx, pc, f.fs, &domain.DatabaseInstance{ProjectID: settleTarget}, context.Canceled)
	if !errors.Is(got, ErrRestoreJobTaken) || removed {
		t.Fatalf("err %v, removed %v: the owner and the sweep would fight over the same namespace", got, removed)
	}
	// Control: the same failure with the job still ours removes what was made.
	pc2 := provisioner.NewProvisionContext(nil, nil)
	pc2.RegisterCleanup("remove the namespace", func(context.Context) error { removed = true; return nil })
	failRestore(context.Background(), pc2, f.fs, &domain.DatabaseInstance{ProjectID: settleTarget}, errors.New("boom"))
	if !removed {
		t.Fatal("a failed restore that still holds its job no longer removes what it made")
	}
}

// statusRefusing is a store that refuses the activation write the way a teardown that claimed the row first does.
type statusRefusing struct{ storage.InstanceStore }

func (statusRefusing) UpdateIfStatus(*domain.DatabaseInstance, string) error {
	return storage.ErrProjectStatusChanged
}

func TestAnActivationThatLosesTheRowToATeardownStopsTheRestore(t *testing.T) {
	f := newSettleFixture(t)
	pc := provisioner.NewProvisionContext(nil, nil)
	reg := &stubRegistrar{}
	probe := probeOK{}
	inst := f.targetRow(domain.StatusRestoring, settleSource)
	err := registerVerifiedProject(context.Background(), pc, reg, statusRefusing{f.fs}, probe, inst, RegistrationOptions{})
	if !errors.Is(err, ErrRestoreTargetDeleting) {
		t.Fatalf("err %v", err)
	}
}

type stubRegistrar struct{ ProjectRegistrar }

func (*stubRegistrar) RegisterProject(context.Context, *domain.DatabaseInstance, RegistrationOptions) error {
	return nil
}
func (*stubRegistrar) CarryRestoredSettings(context.Context, *provisioner.ProvisionContext, string, string) error {
	return nil
}

type probeOK struct{}

func (probeOK) Probe(context.Context, string) error { return nil }

// After a platform database failover a live owner's first beat can come late: its pooled connection to the
// vanished server gives up only after pgkeepalive.UnackedTimeout and database/sql may try a second dead one.
func TestAnOwnerWhoseFirstBeatAfterAnOutageIsSeventySecondsLateKeepsItsRestore(t *testing.T) {
	f := newSettleFixture(t)
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.liveJob(t)
	f.clock.advance(2 * defaultRestoreHeartbeatStale)
	f.sweepOnce(t) // first look
	f.clock.advance(70 * time.Second)
	f.sweepOnce(t) // second look, the owner is still waiting for its connection
	f.untouched(t)
	f.jobs.beatAs(livePeer, "job1") // its first beat lands
	f.clock.advance(time.Second)
	f.sweepOnce(t)
	f.untouched(t)
}
