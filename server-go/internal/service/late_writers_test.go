package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// markedPrimary is the row a crash leaves between the flip to a primary and the end record of its promotion.
func markedPrimary(t *testing.T, p *promotable) *domain.DatabaseInstance {
	t.Helper()
	row, _ := p.svc.store.FindByProjectID(p.replica.ProjectID)
	row.Kind, row.SourceProjectID = "", ""
	row.CurrentStage, row.CurrentStep = domain.StagePromoting, promotingStep(replicaSrcID)
	if err := p.svc.store.Update(row); err != nil {
		t.Fatal(err)
	}
	marked, _ := p.svc.store.FindByProjectID(p.replica.ProjectID)
	if marked.IsReadReplica() {
		t.Fatal("still a replica")
	}
	return marked
}

// A crash left the promoted row marked and somebody else works on the project: the settle waits for its turn.
func TestSettlingAPromotionWaitsForTheProject(t *testing.T) {
	p := newPromotable(t)
	marked := markedPrimary(t, p)
	id := marked.ProjectID
	release, ok, err := p.svc.claimer().Claim(context.Background(), id, OperationPause)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if p.svc.resumeOne(context.Background(), marked) {
		t.Error("settled beside the operation that holds the project")
	}
	if now, _ := p.svc.store.FindByProjectID(id); now.CurrentStage != domain.StagePromoting {
		t.Error("wrote the row beside the holder")
	}
	release()
	if !p.svc.resumeOne(context.Background(), marked) {
		t.Error("not settled once free")
	}
	if now, _ := p.svc.store.FindByProjectID(id); now.CurrentStep != promotedStep(replicaSrcID) {
		t.Errorf("step %q", now.CurrentStep)
	}
}

func TestAMySQLRolloutIsNotRecordedBesideAHolder(t *testing.T) {
	h := newGraceHarness(t)
	row := h.row(t)
	row.DBType, row.MySQLVersion = domain.MySQL, "8.4.9"
	if err := h.store.Update(row); err != nil {
		t.Fatal(err)
	}
	release, ok, err := h.svc.claimer().Claim(context.Background(), graceProject, OperationPause)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	err = h.svc.recordMySQLRollout(context.Background(), graceProject, "8.4.9", "8.4.10")
	if now := h.row(t); err == nil || now.MySQLVersion != "8.4.9" {
		t.Errorf("recorded beside the holder: %v, %s", err, now.MySQLVersion)
	}
	release()
	if err := h.svc.recordMySQLRollout(context.Background(), graceProject, "8.4.9", "8.4.10"); err != nil || h.row(t).MySQLVersion != "8.4.10" {
		t.Errorf("once free: %v", err)
	}
}

// A holder that lets go only after several looks: the record is ended by the first look that finds it free.
func TestSettlingAPromotionEndsHoweverLateTheHolderLetsGo(t *testing.T) {
	p := newPromotable(t)
	marked := markedPrimary(t, p)
	release, ok, err := p.svc.claimer().Claim(context.Background(), marked.ProjectID, OperationPause)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	for range 5 {
		if p.svc.resumeOne(context.Background(), marked) {
			t.Fatal("settled beside the holder")
		}
	}
	release()
	if !p.svc.resumeOne(context.Background(), marked) {
		t.Fatal("left half done once the project was free")
	}
	if now, _ := p.svc.store.FindByProjectID(marked.ProjectID); now.CurrentStep != promotedStep(replicaSrcID) {
		t.Errorf("step %q", now.CurrentStep)
	}
}
