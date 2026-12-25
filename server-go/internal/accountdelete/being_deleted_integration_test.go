//go:build integration

package accountdelete_test

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
)

func TestAccountDeletionDay_OnlyWhilePendingAndOnlyItsProjects(t *testing.T) {
	w := newWorld(t)
	seedTeam(w)
	ctx := context.Background()
	leaving := func(project string) bool {
		t.Helper()
		_, pending, err := w.store.AccountDeletionDay(ctx, project)
		if err != nil {
			t.Fatalf("read %s: %v", project, err)
		}
		return pending
	}
	if leaving(projSolo) {
		t.Fatal("no deletion was asked for")
	}
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatalf("request: %v", err)
	}
	day, _, err := w.store.AccountDeletionDay(ctx, projSolo)
	if err != nil || !day.Equal(baseTime.Add(accountdelete.GracePeriod)) {
		t.Fatalf("day = %s err %v", day, err)
	}
	if leaving(projTeam) || leaving("proj-none") {
		t.Fatal("another org's project counts as leaving")
	}
}
