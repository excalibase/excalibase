package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// firstClaimOnly grants the first claim and finds the project held from then on.
type firstClaimOnly struct {
	ProjectOperationClaimer
	asked int
}

func (f *firstClaimOnly) Claim(ctx context.Context, id string, op ProjectOperation) (func(), bool, error) {
	if f.asked++; f.asked > 1 {
		return nil, false, nil
	}
	return f.ProjectOperationClaimer.Claim(ctx, id, op)
}

func TestAnUnfinishedMySQLUpgradeIsNotNotedBesideAHolder(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "8.4.9")
	held := &firstClaimOnly{ProjectOperationClaimer: svc.claimer()}
	svc.SetOperationClaimer(held)
	runMySQLVersion(t, mock, inst.Namespace, "8.4.9")
	if err := svc.UpgradeVersion(context.Background(), inst.ProjectID, config.DefaultMySQLVersion()); err != nil {
		t.Fatalf("UpgradeVersion: %v", err)
	}
	row, _ := store.FindByProjectID(inst.ProjectID)
	if held.asked < 2 || row.FailureReason != "" || row.MySQLVersion != "8.4.9" {
		t.Errorf("asked %d times; wrote %q beside the holder", held.asked, row.FailureReason)
	}
}

func TestTheBackupScheduleMoveLeavesAHeldProjectForTheNextPass(t *testing.T) {
	h := newGraceHarness(t)
	claimer := NewInProcessOperationClaimer()
	sweep := NewMySQLBackupScheduleSweep(&recordingScheduleMover{}, h.store, NewLeadership(AlwaysLeader{}), claimer)
	release := heldByAPause(t, claimer)
	if err := sweep.record(context.Background(), graceProject, "0 3 * * *"); err != nil || h.row(t).BackupSchedule != "" {
		t.Errorf("beside the holder: %v, %q", err, h.row(t).BackupSchedule)
	}
	release()
	if err := sweep.record(context.Background(), graceProject, "0 3 * * *"); err != nil || h.row(t).BackupSchedule != "0 3 * * *" {
		t.Errorf("once free: %v, %q", err, h.row(t).BackupSchedule)
	}
}

// watchedRows reports every write of a project's row before it is made.
type watchedRows struct {
	*storage.FileSystemStore
	written func(*domain.DatabaseInstance)
}

func (w watchedRows) Update(inst *domain.DatabaseInstance) error {
	w.written(inst)
	return w.FileSystemStore.Update(inst)
}

// The three writes a promotion's run makes on the replica's row: its start, and its end either way. Each is made
// under the replica's lease, so nothing else can write the row then and none of them is ever told "busy".
func TestEveryPromotionWriteIsMadeUnderTheRunsLease(t *testing.T) {
	for name, fails := range map[string]bool{"it ends well": false, "it fails": true} {
		t.Run(name, func(t *testing.T) { promotionWritesUnderTheLease(t, fails) })
	}
}

// promotionWrite names which of the run's writes a row about to be written is.
func promotionWrite(inst *domain.DatabaseInstance) string {
	switch {
	case inst.CurrentStage == domain.StagePromoting && inst.CurrentStep == promotingStep(replicaSrcID):
		return "start"
	case inst.FailureStage == domain.StagePromoting:
		return "failure"
	case inst.CurrentStep == promotedStep(replicaSrcID):
		return "done"
	}
	return ""
}

func promotionWritesUnderTheLease(t *testing.T, fails bool) {
	t.Helper()
	p := newPromotable(t)
	want := "done"
	if fails {
		want = "failure"
		p.kube.ExecAnswer = func([]string) (string, error) { return "t\n", nil } // the database never leaves recovery
	}
	seen := map[string]bool{}
	p.svc.store = watchedRows{FileSystemStore: p.svc.store.(*storage.FileSystemStore), written: func(inst *domain.DatabaseInstance) {
		kind := promotionWrite(inst)
		if inst.ProjectID != p.replica.ProjectID || kind == "" {
			return
		}
		release, free, err := p.svc.claimer().Claim(context.Background(), inst.ProjectID, OperationPause)
		if free {
			release()
		}
		if free || err != nil {
			t.Errorf("the %s is written with the project free (%v)", kind, err)
		}
		seen[kind] = true
	}}
	ended := make(chan error, 1)
	if _, err := p.svc.StartReadReplicaPromotion(context.Background(), replicaSrcID, p.replica.ProjectID, func(err error) { ended <- err }); err != nil {
		t.Fatal(err)
	}
	err := <-ended
	p.svc.promotions.runs.Wait()
	if !seen["start"] || !seen[want] {
		t.Fatalf("writes seen %v (%v), want the start and the %s", seen, err, want)
	}
}
