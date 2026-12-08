//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"
)

const (
	retryOrg      = "org-retry"
	retryHoldFor  = 600 * time.Millisecond
	runDeadline   = 20 * time.Second
	lockOwnerRow  = `SELECT 1 FROM org_members WHERE org_id = 'org-retry' AND role = 'owner' FOR UPDATE`
	dropOwnerMirr = `DELETE FROM iam_attachments WHERE org_id = 'org-retry'`
)

func fastRetry(t *testing.T) {
	t.Helper()
	oldPause, oldMax := iamMirrorPause, iamMirrorPauseMax
	iamMirrorPause, iamMirrorPauseMax = 5*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { iamMirrorPause, iamMirrorPauseMax = oldPause, oldMax })
}

// holdUntil runs hold in a transaction that stays open for d, then rolls back.
// The caller waits on the returned channel before asserting.
func holdUntil(t *testing.T, store *Store, d time.Duration, hold string) <-chan struct{} {
	t.Helper()
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(hold); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(d)
		_ = tx.Rollback()
	}()
	return done
}

func ownerWithoutMirror(t *testing.T) (*Store, string) {
	t.Helper()
	fastRetry(t)
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, retryOrg, owner)
	execWithoutTriggers(t, store, dropOwnerMirr)
	return store, owner
}

func TestRunRepairsAnOwnerLockedDuringTheFirstPass(t *testing.T) {
	store, owner := ownerWithoutMirror(t)
	released := holdUntil(t, store, retryHoldFor, lockOwnerRow)
	ctx, cancel := context.WithTimeout(context.Background(), runDeadline)
	defer cancel()
	drift, err := store.ReconcileIAMMirror(ctx)
	<-released
	if err != nil || drift != (IAMDrift{Missing: 1}) {
		t.Fatalf("run = %+v, %v, want 1 missing and no error", drift, err)
	}
	wantAttachments(t, store, retryOrg, owner, mirrorOf(ownerPolicy))
}

func TestRunCompletesAfterABatchFailsOnce(t *testing.T) {
	store, owner := ownerWithoutMirror(t)
	released := holdUntil(t, store, retryHoldFor, `LOCK TABLE iam_attachments IN ACCESS EXCLUSIVE MODE`)
	ctx, cancel := context.WithTimeout(context.Background(), runDeadline)
	defer cancel()
	drift, err := store.ReconcileIAMMirror(ctx)
	<-released
	if err != nil || drift != (IAMDrift{Missing: 1}) {
		t.Fatalf("run = %+v, %v, want 1 missing and no error", drift, err)
	}
	wantAttachments(t, store, retryOrg, owner, mirrorOf(ownerPolicy))
}

func TestRunStillLockedAtTheDeadlineIsIncomplete(t *testing.T) {
	store, _ := ownerWithoutMirror(t)
	released := holdUntil(t, store, 3*time.Second, lockOwnerRow)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := store.ReconcileIAMMirror(ctx)
	<-released
	if !errors.Is(err, ErrIAMMirrorIncomplete) {
		t.Fatalf("err = %v, want ErrIAMMirrorIncomplete", err)
	}
}

func TestRunStopsAtOnceWhenCancelled(t *testing.T) {
	store, _ := ownerWithoutMirror(t)
	iamMirrorPause, iamMirrorPauseMax = time.Hour, time.Hour
	released := holdUntil(t, store, 3*time.Second, lockOwnerRow)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	started := time.Now()
	_, err := store.ReconcileIAMMirror(ctx)
	took := time.Since(started)
	<-released
	if err == nil || took > 2*time.Second {
		t.Fatalf("cancelled run = %v after %v, want an error within 2s", err, took)
	}
}

func TestCleanDatabaseRunsOnePass(t *testing.T) {
	fastRetry(t)
	store, _ := setupOrgTest(t)
	iamMirrorPause, iamMirrorPauseMax = time.Hour, time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	drift, err := store.ReconcileIAMMirror(ctx)
	if err != nil || drift.Total() != 0 {
		t.Fatalf("clean run = %+v, %v, want nothing and no error", drift, err)
	}
}
