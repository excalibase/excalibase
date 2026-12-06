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
	defer stop()
	go p.svc.RunPromotionResumes(ctx, 5*time.Millisecond)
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
