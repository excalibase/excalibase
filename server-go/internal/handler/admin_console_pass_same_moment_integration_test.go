//go:build integration

package handler

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

func (f *releaseFixture) claimClose() {
	f.t.Helper()
	if _, err := f.store.DB().Exec(`UPDATE due_work SET due_at = clock_timestamp() - interval '1 second', keep_until = NULL, lease_owner = NULL, lease_expires_at = NULL, wake_due = NULL WHERE kind = 'account_close'`); err != nil {
		f.t.Fatal(err)
	}
	rows, err := f.store.ClaimDueWork(context.Background(), "holder", time.Now().Add(time.Second), time.Minute, 1, []string{storage.DueAccountClose})
	if err != nil || len(rows) != 1 {
		f.t.Fatalf("claimed %v, %v", rows, err)
	}
}

func finishAsHolder(console *pgstore.AdminConsole) error {
	_, _, err := console.FinishWork(context.Background(), storage.DueAccountClose, testAliceID, "holder")
	return err
}

func (f *releaseFixture) projectStatus(status string) {
	f.t.Helper()
	if _, err := f.store.DB().Exec(`UPDATE database_instances SET status = $2 WHERE project_id = $1`, suspendedProject, status); err != nil {
		f.t.Fatal(err)
	}
}

// settleMeetsARelease lets Settle of the finished suspension begin while the release is written but not yet
// committed, and returns the apps the release can still start.
func (f *releaseFixture) settleMeetsARelease() (apps, notes int) {
	f.t.Helper()
	ctx := context.Background()
	console := f.hstore.AdminConsole
	f.claimClose()
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := pgstore.UnsuspendInTx(ctx, tx, testAliceID); err != nil {
		f.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- finishAsHolder(console) }()
	waiting := 0
	for range 200 {
		if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE 'SELECT 1 FROM users WHERE id = $1 FOR NO KEY%'`).Scan(&waiting); err != nil {
			f.t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Logf("settle waits for the release: %v", waiting > 0)
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
	if err := <-done; err != nil {
		f.t.Fatal(err)
	}
	return f.recordedToRestart(), f.noted()
}

func TestASettleThatMeetsAReleaseKeepsItsNoteAndItsApps(t *testing.T) {
	t.Run("control, one after the other", func(t *testing.T) {
		f := newFinishFixture(t)
		f.suspend()
		f.claimClose()
		if err := f.hstore.AdminConsole.Unsuspend(context.Background(), testAliceID); err != nil {
			t.Fatal(err)
		}
		if err := finishAsHolder(f.hstore.AdminConsole); err != nil {
			t.Fatal(err)
		}
		if f.recordedToRestart() != 2 || f.noted() != 1 {
			t.Errorf("apps to start %d, noted %d", f.recordedToRestart(), f.noted())
		}
	})
	t.Run("at the same moment", func(t *testing.T) {
		f := newFinishFixture(t)
		f.suspend()
		if apps, notes := f.settleMeetsARelease(); apps != 2 || notes != 1 {
			t.Errorf("apps the release can still start: %d, want 2; notes: %d, want 1", apps, notes)
		}
		// what the release goes on to do, and two passes after it
		f.release()
		f.pass(4)
		f.pass(9)
		f.wantAllOpen()
	})
}

// The same meeting without a hook: many tries of the two real calls started together.
func TestSettleAndReleaseStartedTogether(t *testing.T) {
	f := newFinishFixture(t)
	ctx := context.Background()
	console := f.hstore.AdminConsole
	lost := 0
	const rounds = 1500
	for range rounds {
		if err := console.Suspend(ctx, adminconsole.Suspension{UserID: testAliceID, Email: "x", Reason: "r", Code: adminconsole.ReasonOther, At: time.Now()}, []adminconsole.SuspendedApp{{ProjectID: suspendedProject, AppID: suspendedApp, AppName: "web", PreviousReplicas: 1}}); err != nil {
			t.Fatal(err)
		}
		f.claimClose()
		done := make(chan error, 2)
		go func() { done <- console.Unsuspend(ctx, testAliceID) }()
		go func() { done <- finishAsHolder(console) }()
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		if f.noted() == 0 {
			lost++
		}
	}
	t.Logf("%d of %d releases lost their note", lost, rounds)
	if lost > 0 {
		t.Errorf("%d of %d releases lost their note", lost, rounds)
	}
}

func TestAppsStartOnceARestoreThatRanDuringTheReleaseIsOver(t *testing.T) {
	f := newFinishFixture(t)
	f.suspend()
	f.projectStatus(string(domain.StatusRestoring))
	result, err := f.suspensions.Unsuspend(context.Background(), adminconsole.Actor{ID: platformAdminID}, testAliceID, "appeal")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the answer to staff: restored %v, failed %v, serving failed %v", result.AppsRestored, result.AppsFailed, result.ServingFailed)
	f.pass(4)
	f.pass(9)
	t.Logf("while the restore runs, after the quiet time: noted %d, apps to start %d", f.noted(), f.recordedToRestart())
	f.projectStatus("ACTIVE")
	f.pass(9)
	f.pass(9)
	f.wantAllOpen()
}
