package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const asyncWait = 5 * time.Second

// waitForPromotion polls the status until it reads ended, as a client does, then waits for the run itself: the
// status reads done from the moment the row flips, while the run still drops Secrets, records its end and reports.
func (p *promotable) waitForPromotion(t *testing.T) *ReplicaPromotion {
	t.Helper()
	deadline := time.Now().Add(asyncWait)
	for time.Now().Before(deadline) {
		status, err := p.svc.ReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID)
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if status.State == PromotionDone || status.State == PromotionFailed {
			p.svc.promotions.runs.Wait()
			return status
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("the promotion never ended")
	return nil
}

// gateRecovery holds the database in recovery until the returned release is called.
func (p *promotable) gateRecovery() (release func()) {
	open := make(chan struct{})
	answer := p.kube.ExecAnswer
	var once sync.Once
	p.kube.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(strings.Join(cmd, " "), "pg_is_in_recovery") {
			<-open
		}
		return answer(cmd)
	}
	return func() { once.Do(func() { close(open) }) }
}

func TestStartPromotion_AnswersAtOnceAndTheRunEndsAsAPrimary(t *testing.T) {
	p := newPromotable(t)
	release := p.gateRecovery()
	defer release()
	var finished []error
	var mu sync.Mutex
	started, err := p.svc.StartReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID, func(err error) {
		mu.Lock()
		defer mu.Unlock()
		finished = append(finished, err)
	})
	if err != nil {
		t.Fatal(err)
	}
	if started.State != PromotionRunning || started.ReplicaID != p.replica.ProjectID {
		t.Fatalf("started %+v", started)
	}
	row, _ := p.svc.store.FindByProjectID(p.replica.ProjectID)
	if !row.IsReadReplica() || row.CurrentStage != domain.StagePromoting {
		t.Fatalf("while it runs the row is %s/%s, want a replica marked promoting", row.Kind, row.CurrentStage)
	}
	release()
	if status := p.waitForPromotion(t); status.State != PromotionDone {
		t.Fatalf("ended %+v", status)
	}
	row, _ = p.svc.store.FindByProjectID(p.replica.ProjectID)
	if row.IsReadReplica() || row.FailureReason != "" {
		t.Fatalf("row after %+v", row)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(finished) != 1 || finished[0] != nil {
		t.Fatalf("the outcome was reported %v", finished)
	}
}

func TestStartPromotion_AsksTwiceAndGetsTheRunThatIsGoing(t *testing.T) {
	p := newPromotable(t)
	release := p.gateRecovery()
	defer release()
	if _, err := p.svc.StartReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID, nil); err != nil {
		t.Fatal(err)
	}
	again, err := p.svc.StartReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID, nil)
	if err != nil || again.State != PromotionRunning {
		t.Fatalf("second ask: %+v, %v", again, err)
	}
	release()
	p.waitForPromotion(t)
	if switched := p.call("UpdateCRD:"); switched != 1 {
		t.Fatalf("the cluster was switched %d times", switched)
	}
}

func TestStartPromotion_RefusesBeforeAnythingChanges(t *testing.T) {
	p := newPromotable(t)
	p.kube.WildcardPodReady = false
	p.kube.PodReady = map[string]bool{p.replica.Namespace + "/" + p.replica.Infra.PostgresPrimaryPod(): false}
	p.kube.Calls = nil
	if _, err := p.svc.StartReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID, nil); !errors.Is(err, ErrReplicaNotReady) {
		t.Fatalf("got %v", err)
	}
	row, _ := p.svc.store.FindByProjectID(p.replica.ProjectID)
	if row.CurrentStage == domain.StagePromoting || p.call("UpdateCRD:") != 0 {
		t.Fatalf("a refused promotion left the row at %s and touched the cluster", row.CurrentStage)
	}
}

func TestPromotionStatus_FailedKeepsTheCauseOutOfTheMessageAndAskingAgainFinishes(t *testing.T) {
	p := newPromotable(t)
	p.kube.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(strings.Join(cmd, " "), "pg_is_in_recovery") {
			return "", errors.New("exec refused on pod 10.1.2.3")
		}
		return "", nil
	}
	outcomes := make(chan error, 1)
	if _, err := p.svc.StartReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID, func(err error) { outcomes <- err }); err != nil {
		t.Fatal(err)
	}
	failed := p.waitForPromotion(t)
	if failed.State != PromotionFailed || failed.Message != ErrPromotionUnfinished.Error() || strings.Contains(failed.Message, "10.1.2.3") {
		t.Fatalf("failed status %+v", failed)
	}
	if outcome := <-outcomes; !errors.Is(outcome, ErrPromotionUnfinished) {
		t.Fatalf("the outcome reported %v", outcome)
	}
	row, _ := p.svc.store.FindByProjectID(p.replica.ProjectID)
	if !row.IsReadReplica() {
		t.Fatal("a failed promotion flipped the row")
	}

	p.kube.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(strings.Join(cmd, " "), "pg_is_in_recovery") {
			return "f\n", nil
		}
		return "", nil
	}
	if _, err := p.svc.StartReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID, nil); err != nil {
		t.Fatal(err)
	}
	if done := p.waitForPromotion(t); done.State != PromotionDone {
		t.Fatalf("asking again ended %+v", done)
	}
}

func TestPromotionStatus_AReplicaNeverAskedAboutHasNone(t *testing.T) {
	p := newPromotable(t)
	if _, err := p.svc.ReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID); !errors.Is(err, ErrNoPromotion) {
		t.Fatalf("got %v", err)
	}
	if _, err := p.svc.ReadReplicaPromotion(context.Background(), replicaSrcID, "proj-nobody00"); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("an unknown replica: %v", err)
	}
}

func TestPromotionStatus_APrimaryThatWasNeverThisReplicaIsNotFound(t *testing.T) {
	p := newPromotable(t)
	if _, err := p.svc.ReadReplicaPromotion(context.Background(), replicaSrcID, replicaSrcID); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("the source itself: %v", err)
	}
}

// A process that died mid-run leaves the row marked; it reads as pending until a start finishes it.
func TestResumePromotions_FinishesARunADeadProcessLeft(t *testing.T) {
	p := newPromotable(t)
	p.mark(t, p.replica)
	status, err := p.svc.ReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID)
	if err != nil || status.State != PromotionPending {
		t.Fatalf("a marked row nobody runs: %+v, %v", status, err)
	}
	if resumed := p.svc.ResumeReadReplicaPromotions(context.Background()); len(resumed) != 1 {
		t.Fatalf("resumed %v", resumed)
	}
	if done := p.waitForPromotion(t); done.State != PromotionDone {
		t.Fatalf("ended %+v", done)
	}
}

func TestResumePromotions_LeavesARunAnotherProcessHolds(t *testing.T) {
	p := newPromotable(t)
	p.mark(t, p.replica)
	release, claimed, err := p.svc.promotionRunners().ClaimPromotionRunner(context.Background(), p.replica.ProjectID)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	defer release()
	if resumed := p.svc.ResumeReadReplicaPromotions(context.Background()); len(resumed) != 0 {
		t.Fatalf("resumed %v while the lease was held", resumed)
	}
	status, _ := p.svc.ReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID)
	if status.State != PromotionRunning {
		t.Fatalf("a held lease reads as %s", status.State)
	}
}

func TestResumePromotions_LeavesAReplicaNobodyAskedToPromote(t *testing.T) {
	p := newPromotable(t)
	if resumed := p.svc.ResumeReadReplicaPromotions(context.Background()); len(resumed) != 0 {
		t.Fatalf("resumed %v", resumed)
	}
	row, _ := p.svc.store.FindByProjectID(p.replica.ProjectID)
	if !row.IsReadReplica() {
		t.Fatal("an unasked replica was promoted")
	}
}

func TestStartPromotion_ManyAsksAtOnceStartOneRunAndSwitchTheClusterOnce(t *testing.T) {
	const askers = 16
	p := newPromotable(t)
	release := p.gateRecovery()
	defer release()
	var mu sync.Mutex
	var started, joined int
	var wg sync.WaitGroup
	begin := make(chan struct{})
	for range askers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			answer, err := p.svc.StartReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID, nil)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
			case answer.Joined:
				joined++
			default:
				started++
			}
		}()
	}
	close(begin)
	wg.Wait()
	mu.Lock()
	gotStarted, gotJoined := started, joined
	mu.Unlock()
	if gotStarted != 1 {
		t.Fatalf("%d of %d concurrent asks started a run (%d joined), want exactly one", gotStarted, askers, gotJoined)
	}
	release()
	p.waitForPromotion(t)
	if switched := p.call("UpdateCRD:"); switched != 1 {
		t.Fatalf("the cluster was switched %d times", switched)
	}
}
