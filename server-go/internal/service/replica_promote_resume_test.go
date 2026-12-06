package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func (p *promotable) mark(t *testing.T, row *domain.DatabaseInstance) {
	t.Helper()
	marked := row.Clone()
	marked.CurrentStage, marked.CurrentStep = domain.StagePromoting, promotingStep(replicaSrcID)
	if err := p.svc.store.Update(marked); err != nil {
		t.Fatal(err)
	}
}

func (p *promotable) lifecycleHeldBySomeoneElse(t *testing.T) (release func()) {
	t.Helper()
	release, claimed, err := p.svc.claimer().Claim(context.Background(), p.replica.ProjectID, OperationPause)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	return release
}

// The status read must not take the lifecycle lease: another operation holding it says nothing of a promotion, and
// a read must never make another operation busy.
func TestPromotionStatus_ReadsTheRunnerNotTheLifecycleLease(t *testing.T) {
	p := newPromotable(t)
	p.mark(t, p.replica)
	release := p.lifecycleHeldBySomeoneElse(t)
	status, err := p.svc.ReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID)
	if err != nil || status.State != PromotionPending {
		t.Fatalf("a stale mark under someone else's lease reads %+v, %v", status, err)
	}
	if _, err := p.svc.StartReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID, nil); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("a start under someone else's lease must be refused as busy, got %v", err)
	}
	release()
	for range 3 {
		if _, err := p.svc.ReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID); err != nil {
			t.Fatal(err)
		}
	}
	other, claimed, err := p.svc.claimer().Claim(context.Background(), p.replica.ProjectID, OperationPause)
	if err != nil || !claimed {
		t.Fatalf("polling left the lifecycle lease taken: %v %v", claimed, err)
	}
	other()
}

func TestPromotionStatus_ARunningRunReadsRunningWhileItHoldsTheLifecycleLease(t *testing.T) {
	p := newPromotable(t)
	release := p.gateRecovery()
	defer release()
	if _, err := p.svc.StartReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID, nil); err != nil {
		t.Fatal(err)
	}
	status, err := p.svc.ReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID)
	if err != nil || status.State != PromotionRunning {
		t.Fatalf("%+v %v", status, err)
	}
	row, _ := p.svc.store.FindByProjectID(p.replica.ProjectID)
	if row.CurrentStep != promotingStep(replicaSrcID) {
		t.Fatalf("the step is %q", row.CurrentStep)
	}
	release()
	p.waitForPromotion(t)
}

func TestStartPromotion_JoiningARunningOneSaysSo(t *testing.T) {
	p := newPromotable(t)
	release := p.gateRecovery()
	defer release()
	first, err := p.svc.StartReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID, nil)
	if err != nil || first.Joined {
		t.Fatalf("first %+v %v", first, err)
	}
	again, err := p.svc.StartReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID, nil)
	if err != nil || !again.Joined {
		t.Fatalf("second %+v %v", again, err)
	}
	release()
	p.waitForPromotion(t)
}

// A crash between the row flip and the end record leaves a primary marked as promoting.
func TestPromotionStatus_APrimaryLeftMarkedIsDoneAndResumeSettlesIt(t *testing.T) {
	p := newPromotable(t)
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	primary, _ := p.svc.store.FindByProjectID(p.replica.ProjectID)
	p.mark(t, primary)
	status, err := p.svc.ReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID)
	if err != nil || status.State != PromotionDone {
		t.Fatalf("a marked primary reads %+v, %v", status, err)
	}
	if resumed := p.svc.ResumeReadReplicaPromotions(context.Background()); len(resumed) != 1 {
		t.Fatalf("resumed %v", resumed)
	}
	deadline := time.Now().Add(asyncWait)
	for time.Now().Before(deadline) {
		row, _ := p.svc.store.FindByProjectID(p.replica.ProjectID)
		if row.CurrentStage != domain.StagePromoting {
			status, err = p.svc.ReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID)
			if err != nil || status.State != PromotionDone {
				t.Fatalf("after the repair %+v %v", status, err)
			}
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("the marked primary was never settled")
}

func TestResumePromotions_ReChecksTheMarkUnderTheLease(t *testing.T) {
	p := newPromotable(t)
	if _, err := p.svc.prepareMarkedPromotion(context.Background(), p.replica.ProjectID); !errors.Is(err, errPromotionNotMarked) {
		t.Fatalf("an unmarked replica was prepared: %v", err)
	}
	p.mark(t, p.replica)
	prepared, err := p.svc.prepareMarkedPromotion(context.Background(), p.replica.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	prepared.release()
}

// notReadyUntil is a cluster whose replica pod is not ready until open is set.
type notReadyUntil struct {
	*k8s.MockClient
	open atomic.Bool
}

func (c *notReadyUntil) IsPodReady(ctx context.Context, namespace, name string) (bool, error) {
	if !c.open.Load() {
		return false, nil
	}
	return c.MockClient.IsPodReady(ctx, namespace, name)
}

// A tick that finds the replica not ready leaves its mark, and a later tick finishes it.
func TestPromotionResumes_RetryWhatAnEarlierTickRefused(t *testing.T) {
	p := newPromotable(t)
	gate := &notReadyUntil{MockClient: p.kube}
	p.svc.k8sClient = gate
	p.mark(t, p.replica)
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	defer func() {
		stop()
		<-ended
	}()
	go func() {
		defer close(ended)
		p.svc.RunPromotionResumes(ctx, 5*time.Millisecond)
	}()
	time.Sleep(40 * time.Millisecond)
	row, _ := p.svc.store.FindByProjectID(p.replica.ProjectID)
	if !row.IsReadReplica() || row.CurrentStage != domain.StagePromoting {
		t.Fatalf("a refused resume dropped the mark: %s %s", row.Kind, row.CurrentStage)
	}
	gate.open.Store(true)
	if done := p.waitForPromotion(t); done.State != PromotionDone {
		t.Fatalf("ended %+v", done)
	}
}

func TestResumePromotions_ReportsTheOutcomeOfARunNobodyWaitsOn(t *testing.T) {
	p := newPromotable(t)
	var mu sync.Mutex
	var seen []string
	p.svc.SetPromotionObserver(func(_ context.Context, sourceID, replicaID string, err error) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, sourceID+"/"+replicaID)
		if err != nil {
			seen = append(seen, "failed")
		}
	})
	p.mark(t, p.replica)
	p.svc.ResumeReadReplicaPromotions(context.Background())
	p.waitForPromotion(t)
	deadline := time.Now().Add(asyncWait)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(seen)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != replicaSrcID+"/"+p.replica.ProjectID {
		t.Fatalf("observer saw %v", seen)
	}
}

func TestPromotionStatus_AReplicaOfAnotherOrgOrAnotherSourceIsNotFound(t *testing.T) {
	p := newPromotable(t)
	elsewhere := p.replica.Clone()
	elsewhere.ProjectID, elsewhere.OrgID, elsewhere.CurrentStage = "proj-oth0org1", "org-other", domain.StagePromoting
	elsewhere.Infra = domain.NewInfraNames(elsewhere.ProjectID)
	if err := p.svc.store.Create(elsewhere); err != nil {
		t.Fatal(err)
	}
	otherSource := p.replica.Clone()
	otherSource.ProjectID, otherSource.SourceProjectID, otherSource.CurrentStage = "proj-oth0src1", "proj-another0", domain.StagePromoting
	otherSource.Infra = domain.NewInfraNames(otherSource.ProjectID)
	if err := p.svc.store.Create(otherSource); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{elsewhere.ProjectID, otherSource.ProjectID} {
		if _, err := p.svc.ReadReplicaPromotion(context.Background(), replicaSrcID, id); !errors.Is(err, ErrProjectNotFound) {
			t.Errorf("%s: got %v", id, err)
		}
	}
}

// outcomes collects what an observer is told.
type outcomes struct {
	mu   sync.Mutex
	seen []string
}

func (o *outcomes) observe(_ context.Context, sourceID, replicaID string, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.seen = append(o.seen, sourceID+"/"+replicaID)
	if err != nil {
		o.seen = append(o.seen, "failed")
	}
}

func (o *outcomes) wait(t *testing.T, want int) []string {
	t.Helper()
	deadline := time.Now().Add(asyncWait)
	for time.Now().Before(deadline) {
		o.mu.Lock()
		got := append([]string(nil), o.seen...)
		o.mu.Unlock()
		if len(got) >= want {
			return got
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("only %v was reported", o.seen)
	return nil
}

// A resumed run can end before the handler has registered: the outcome is kept for it, not dropped.
func TestResumePromotions_AnOutcomeBeforeTheObserverIsDeliveredWhenItArrives(t *testing.T) {
	p := newPromotable(t)
	p.mark(t, p.replica)
	p.svc.ResumeReadReplicaPromotions(context.Background())
	p.waitForPromotion(t)
	late := &outcomes{}
	p.svc.SetPromotionObserver(late.observe)
	if got := late.wait(t, 1); got[0] != replicaSrcID+"/"+p.replica.ProjectID {
		t.Fatalf("observer saw %v", got)
	}
}

func TestResumePromotions_SettingTheObserverWhileRunsEndIsRaceFree(t *testing.T) {
	p := newPromotable(t)
	p.mark(t, p.replica)
	seen := &outcomes{}
	go p.svc.ResumeReadReplicaPromotions(context.Background())
	p.svc.SetPromotionObserver(seen.observe)
	if got := seen.wait(t, 1); len(got) != 1 {
		t.Fatalf("one run, reported %v", got)
	}
}

func TestSettlingAMarkedPrimaryReportsItsOutcomeToo(t *testing.T) {
	p := newPromotable(t)
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	primary, _ := p.svc.store.FindByProjectID(p.replica.ProjectID)
	p.mark(t, primary)
	seen := &outcomes{}
	p.svc.SetPromotionObserver(seen.observe)
	p.svc.ResumeReadReplicaPromotions(context.Background())
	if got := seen.wait(t, 1); got[0] != replicaSrcID+"/"+p.replica.ProjectID || len(got) != 1 {
		t.Fatalf("observer saw %v", got)
	}
}

// listsOnlyMarked is a store that can be asked for the marked rows and refuses to hand over every project.
type listsOnlyMarked struct {
	storage.InstanceStore
	asked int
}

func (s *listsOnlyMarked) FindAll() ([]*domain.DatabaseInstance, error) {
	return nil, errors.New("a resume must not read every project")
}

func (s *listsOnlyMarked) PromoteReplica(projectID string, promotion storage.Promotion, maxProjects int) error {
	return s.InstanceStore.(storage.ReplicaPromoter).PromoteReplica(projectID, promotion, maxProjects)
}

func (s *listsOnlyMarked) FindMarkedPromotions() ([]*domain.DatabaseInstance, error) {
	s.asked++
	all, err := s.InstanceStore.FindAll()
	if err != nil {
		return nil, err
	}
	var marked []*domain.DatabaseInstance
	for _, row := range all {
		if row.CurrentStage == domain.StagePromoting {
			marked = append(marked, row)
		}
	}
	return marked, nil
}

func TestResumePromotions_ReadsOnlyTheMarkedRows(t *testing.T) {
	p := newPromotable(t)
	p.mark(t, p.replica)
	narrow := &listsOnlyMarked{InstanceStore: p.svc.store}
	p.svc.store = narrow
	if resumed := p.svc.ResumeReadReplicaPromotions(context.Background()); len(resumed) != 1 || narrow.asked != 1 {
		t.Fatalf("resumed %v after %d narrow reads", resumed, narrow.asked)
	}
	p.waitForPromotion(t)
}

func TestRunPromotionResumes_StopsWhenItsContextEnds(t *testing.T) {
	p := newPromotable(t)
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		p.svc.RunPromotionResumes(ctx, time.Hour)
		close(ended)
	}()
	stop()
	select {
	case <-ended:
	case <-time.After(asyncWait):
		t.Fatal("the loop outlived its context")
	}
}

func TestSetPromotionObserver_NilClearsItAndKeepsWhatWaits(t *testing.T) {
	p := newPromotable(t)
	p.svc.reportResumed(context.Background(), "src", "rep", nil)
	p.svc.SetPromotionObserver(nil)
	late := &outcomes{}
	p.svc.SetPromotionObserver(late.observe)
	if got := late.wait(t, 1); got[0] != "src/rep" {
		t.Fatalf("observer saw %v", got)
	}
}

func TestSetPromotionObserver_DeliversWhatWaitsOnlyOnce(t *testing.T) {
	p := newPromotable(t)
	p.svc.reportResumed(context.Background(), "src", "rep", nil)
	first, second := &outcomes{}, &outcomes{}
	p.svc.SetPromotionObserver(first.observe)
	first.wait(t, 1)
	p.svc.SetPromotionObserver(second.observe)
	time.Sleep(20 * time.Millisecond)
	second.mu.Lock()
	defer second.mu.Unlock()
	if len(second.seen) != 0 {
		t.Fatalf("an outcome was delivered twice: %v", second.seen)
	}
}
