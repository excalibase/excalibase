package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The customer takes the delete back in time, while the note outside does not answer. Then it answers again and the day comes.
func TestATakeBackWhileTheNoteIsSilentKeepsTheProject(t *testing.T) {
	ctx := context.Background()
	h := newGraceHarness(t)
	var silent error
	c := openJobs(false, false, nil)
	c.Older = func(context.Context) (bool, error) { return false, silent }
	h.svc.SetOperationClaimer(c)
	h.svc.SetRemovalGate(c.Older)
	if _, err := h.svc.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(DeletionGracePeriod - time.Minute)
	silent = errors.New("the cluster does not answer")
	if err := h.svc.CancelDeletion(ctx, graceProject); err != nil {
		t.Errorf("take back: %v", err)
	}
	silent = nil
	h.now = h.now.Add(2 * time.Minute)
	h.svc.RunDueDeletions(ctx)
	if row := h.row(t); row == nil || row.Status != string(domain.StatusPaused) {
		t.Errorf("the project is gone or still scheduled: %+v", row)
	}
}
