package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A staff hand over brings a project back with protection off, a cancel with it on (EXC-1324).
func TestAnAccountsDeletionTakenBackIsProtectedOnlyByACancel(t *testing.T) {
	cases := map[string]struct {
		takeBack  func(*ProvisioningService, context.Context, string) error
		protected bool
	}{
		"a cancel":    {(*ProvisioningService).CancelAccountsDeletion, true},
		"a hand over": {(*ProvisioningService).CancelAccountsDeletionUnprotected, false},
	}
	for name, c := range cases {
		h := newGraceHarness(t)
		if _, err := h.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
			t.Fatalf("%s: schedule: %v", name, err)
		}
		if err := c.takeBack(h.svc, context.Background(), graceProject); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		row := h.row(t)
		if row.Status != string(domain.StatusPaused) || row.DeletionDueAt != nil || isProtected(row) != c.protected {
			t.Errorf("%s: status %s, due %v, protected %v", name, row.Status, row.DeletionDueAt, isProtected(row))
		}
	}
}
