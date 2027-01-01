package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

type brokenClaimer struct{}

func (brokenClaimer) Claim(context.Context, string, ProjectOperation) (func(), bool, error) {
	return nil, false, errors.New("the database is down")
}

// A release opens nothing of a project that is held, whose holder cannot be asked, or whose delete is recorded.
func TestAReleaseOpensOnlyAFreeProjectThatStays(t *testing.T) {
	for name, noDatabase := range map[string]bool{"database": false, "no database": true} {
		t.Run(name, func(t *testing.T) { releaseOfOneProject(t, noDatabase) })
	}
}

func releaseOfOneProject(t *testing.T, noDatabase bool) {
	t.Helper()
	ctx := context.Background()
	rows := fakestore.NewInstances()
	rows.Items[graceProject] = &domain.DatabaseInstance{ProjectID: graceProject, OrgID: "org1", Status: string(domain.StatusActive), NoDatabase: noDatabase}
	claimer := NewInProcessOperationClaimer()
	router := &recordingRouter{}
	sites := NewSuspendedSites(router, rows, nil, claimer)
	release := heldByAPause(t, claimer)
	if err := sites.Restore(ctx, graceProject); !errors.Is(err, ErrProjectOperationRunning) || len(router.routed) != 0 {
		t.Fatalf("held: %v, opened %v", err, router.routed)
	}
	release()
	if err := NewSuspendedSites(router, rows, nil, brokenClaimer{}).Restore(ctx, graceProject); err == nil || len(router.routed) != 0 {
		t.Fatalf("no answer: %v, opened %v", err, router.routed)
	}
	row, at := rows.Items[graceProject], time.Now()
	row.PauseReason, row.DeletionScheduledAt = PauseReasonDeletion, &at
	if !noDatabase {
		row.Status = string(domain.StatusPaused)
	}
	if err := sites.Restore(ctx, graceProject); err != nil || len(router.routed) != 0 {
		t.Fatalf("recorded delete: %v, opened %v", err, router.routed)
	}
	heldByAPause(t, claimer)() // the lease was given back
}
