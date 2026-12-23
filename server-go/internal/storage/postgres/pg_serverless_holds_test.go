//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"
)

func TestServerlessHoldsAreLiveUntilReleasedOrLapsed(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	held := func(project string) bool {
		t.Helper()
		got, err := store.ServerlessHeld(ctx, project)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if held("a") {
		t.Fatal("held with no hold")
	}
	for _, owner := range []string{"backup", "restore"} {
		if err := store.PutServerlessHold(ctx, "a", owner, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if !held("a") || held("b") {
		t.Fatal("a hold must be the project's own")
	}
	if err := store.DeleteServerlessHold(ctx, "a", "backup"); err != nil {
		t.Fatal(err)
	}
	if !held("a") {
		t.Fatal("one owner's release ended another's hold")
	}
	mustExec(t, store, `UPDATE serverless_holds SET expires_at = NOW() - INTERVAL '1 second' WHERE project_id = $1`, "a")
	if held("a") {
		t.Fatal("a lapsed hold is still live")
	}
	if err := store.PutServerlessHold(ctx, "a", "restore", time.Minute); err != nil || !held("a") {
		t.Fatalf("a renewal did not make the hold live again: %v", err)
	}
	if err := store.PutServerlessHold(ctx, "a", "", time.Minute); err == nil {
		t.Fatal("a hold with no owner was accepted")
	}
}
