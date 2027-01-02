package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// gatedProjects takes the leases of a restore where the real server does: past the queue's gate.
type gatedProjects struct {
	InPlaceProjects
	claimer *OpenJobClaimer
}

func (p gatedProjects) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	return p.claimer.Claim(ctx, projectID, op)
}

// The gate was asked before the database was replaced. Silent or older after that, it may not keep the finished restore from
// saying that the project runs.
func TestARestoreThatReplacedTheDatabaseEndsWhileTheNoteIsSilent(t *testing.T) {
	for name, gate := range map[string]RemovalGate{
		"silent": func(context.Context) (bool, error) { return false, errors.New("the cluster does not answer") },
		"older":  func(context.Context) (bool, error) { return true, nil },
	} {
		w := newHostWorld(t, false)
		claimer := openJobs(false, false, nil)
		claimer.Inner = w.c.world
		w.c.restorer.projects = gatedProjects{w.c.restorer.projects, claimer}
		w.once("create "+hostDatabase(), func() { claimer.Older = gate })
		err := w.restore()
		row, _ := w.c.world.instances.FindByProjectID("dk-1")
		if err != nil || row == nil || row.Status != string(domain.StatusActive) {
			t.Errorf("%s: %v, left %+v", name, err, row.Status)
		}
		if _, claimed, err := claimer.Claim(context.Background(), "dk-1", OperationRestore); claimed || err == nil {
			t.Errorf("%s: a new restore begins: %v", name, err)
		}
	}
}
