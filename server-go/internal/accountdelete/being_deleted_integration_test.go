//go:build integration

package accountdelete_test

import (
	"context"
	"testing"
)

func TestAccountBeingDeleted_OnlyWhilePendingAndOnlyItsProjects(t *testing.T) {
	w := newWorld(t)
	seedTeam(w)
	ctx := context.Background()
	going := func(project string) bool {
		t.Helper()
		got, err := w.store.AccountBeingDeleted(ctx, project)
		if err != nil {
			t.Fatalf("read %s: %v", project, err)
		}
		return got
	}
	if going(projSolo) {
		t.Fatal("no deletion was asked for")
	}
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatalf("request: %v", err)
	}
	if !going(projSolo) || going(projTeam) || going("proj-none") {
		t.Fatalf("solo %t, team %t", going(projSolo), going(projTeam))
	}
}
