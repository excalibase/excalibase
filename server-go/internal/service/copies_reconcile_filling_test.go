package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type fillingTender struct {
	projects []string
	tended   []string
	listErr  error
	err      error
}

func (f *fillingTender) ProjectsFillingCopies(context.Context) ([]string, error) {
	return f.projects, f.listErr
}
func (f *fillingTender) TendCopiesFilling(_ context.Context, inst *domain.DatabaseInstance) error {
	f.tended = append(f.tended, inst.ProjectID)
	return f.err
}

func TestFillingCopies_TendedByTheLeaderUnderTheProjectLease(t *testing.T) {
	_, store, _ := setupClusterChangeTest(t)
	tender := &fillingTender{projects: []string{testOpsDB}}
	busy := newInProcessOperationClaimer()
	r := NewCopiesReconciler(CopiesReconcilerConfig{Instances: store, Claimer: busy, Filling: tender})

	r.tendFillingIfLeader(context.Background(), copiesLeader{})
	release, _, _ := busy.Claim(context.Background(), testOpsDB, OperationCopies)
	r.tendFillingIfLeader(context.Background(), copiesLeader{leads: true})
	if len(tender.tended) != 0 {
		t.Fatalf("tended %v without the lead or under another operation's lease", tender.tended)
	}
	release()
	r.tendFillingIfLeader(context.Background(), copiesLeader{leads: true})
	if len(tender.tended) != 1 {
		t.Errorf("tended %v, want the project once", tender.tended)
	}
}

func TestFillingCopies_OneUnreadableProjectDoesNotStopTheOthersAndIsLoggedOnce(t *testing.T) {
	_, store, _ := setupClusterChangeTest(t)
	tender := &fillingTender{projects: []string{testOpsDB}, listErr: errors.New("one cluster is gone"), err: errors.New("primary is away")}
	r := NewCopiesReconciler(CopiesReconcilerConfig{Instances: store, Claimer: newInProcessOperationClaimer(), Filling: tender})
	logs := captureLog(t)
	for range 3 {
		r.tendFillingIfLeader(context.Background(), copiesLeader{leads: true})
	}
	if len(tender.tended) != 3 {
		t.Errorf("tended %d times, want every tick", len(tender.tended))
	}
	for _, want := range []string{"one cluster is gone", "primary is away"} {
		if got := strings.Count(logs(), want); got != 1 {
			t.Errorf("%q logged %d times, want once", want, got)
		}
	}
}
