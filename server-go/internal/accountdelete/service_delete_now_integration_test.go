//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
)

const (
	deletionRowSQL = `SELECT delete_now, cancel_hash IS NULL, due_at <= now() FROM account_deletions WHERE user_id = $1`
	userRowsSQL    = `SELECT count(*) FROM users WHERE id = $1`
	deletionsSQL   = `SELECT count(*) FROM account_deletions WHERE user_id = $1`
	projectRowsSQL = `SELECT count(*) FROM database_instances WHERE org_id = $1`
)

func (sw *serviceWorld) deletionRow() (deleteNow, noCancelLink, due bool) {
	sw.t.Helper()
	if err := sw.db.QueryRow(deletionRowSQL, alice).Scan(&deleteNow, &noCancelLink, &due); err != nil {
		sw.t.Fatalf("read the deletion: %v", err)
	}
	return deleteNow, noCancelLink, due
}

func (sw *serviceWorld) accountGone() bool {
	return sw.count(userRowsSQL, alice) == 0 && sw.count(deletionsSQL, alice) == 0
}

func TestDeleteNow_AtTheStartDeletesProjectsAndTheAccountInOnePass(t *testing.T) {
	sw := newServiceWorld(t, projOne, projTwo)
	out, err := sw.svc.Request(context.Background(), alice, true)
	if err != nil || !out.DeleteNow {
		t.Fatalf("got %+v, %v", out, err)
	}
	if !slices.Equal(sw.projects.deletedNow, []string{projOne, projTwo}) {
		t.Fatalf("deleted now %v", sw.projects.deletedNow)
	}
	if sw.mail.cancelToken != "" {
		t.Fatal("a cancel link was mailed")
	}
	if !sw.accountGone() || sw.count(projectRowsSQL, orgSolo) != 0 {
		t.Fatal("the account, its row or its projects are still there")
	}
}

func TestDeleteNow_RecordsNoGraceNoCancelLinkAndKeepsTheDeletionWhileAProjectFails(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	sw.projects.onDeleteNow = func(string) error { return errors.New("teardown failed") }
	if _, err := sw.svc.Request(context.Background(), alice, true); err != nil {
		t.Fatal(err)
	}
	deleteNow, noCancelLink, due := sw.deletionRow()
	if !deleteNow || !noCancelLink || !due {
		t.Fatalf("row: deleteNow=%v noCancelLink=%v due=%v", deleteNow, noCancelLink, due)
	}
	if sw.accountGone() {
		t.Fatal("the account went with a project that was not deleted")
	}
	sw.projects.onDeleteNow = nil
	sw.svc.RunDue(context.Background())
	if !sw.accountGone() {
		t.Fatal("the sweep did not finish the deletion once the project could be deleted")
	}
}

func TestDeleteNow_ADefaultRequestKeepsItsSevenDaysAndItsCancelLink(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	if _, err := sw.svc.Request(context.Background(), alice, false); err != nil {
		t.Fatal(err)
	}
	deleteNow, noCancelLink, due := sw.deletionRow()
	if deleteNow || noCancelLink || due || len(sw.projects.deletedNow) != 0 {
		t.Fatalf("row: deleteNow=%v noCancelLink=%v due=%v deleted %v", deleteNow, noCancelLink, due, sw.projects.deletedNow)
	}
}

func TestDeleteNow_TheMailedLinkCarriesTheChoice(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	ctx := context.Background()
	if err := sw.store.SaveDeletionConfirm(ctx, alice, accountdelete.HashToken("confirm"), baseTime.Add(accountdelete.ConfirmWindow), true); err != nil {
		t.Fatal(err)
	}
	out, err := sw.svc.Confirm(ctx, alice, "confirm")
	if err != nil || !out.DeleteNow || !sw.accountGone() {
		t.Fatalf("got %+v, %v, gone %v", out, err, sw.accountGone())
	}
}

func TestDeleteNow_DuringGraceDeletesWhatIsAlreadyGoingAndTheAccount(t *testing.T) {
	sw := newServiceWorld(t, projOne, projBeingGone)
	sw.exec(`UPDATE database_instances SET status = 'PAUSING', pause_reason = 'deletion' WHERE project_id = $1`, projBeingGone)
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	token := sw.mail.cancelToken
	userID, err := sw.svc.PendingAccount(ctx, token)
	if err != nil || userID != alice {
		t.Fatalf("pending account %q, %v", userID, err)
	}
	out, err := sw.svc.DeleteNowWithPassword(ctx, token)
	if err != nil || !out.DeleteNow {
		t.Fatalf("got %+v, %v", out, err)
	}
	if !slices.Contains(sw.projects.deletedNow, projBeingGone) || !slices.Contains(sw.projects.deletedNow, projOne) {
		t.Fatalf("deleted now %v: a project the holder's own delete had in its 7 days must go now too", sw.projects.deletedNow)
	}
	if !sw.accountGone() {
		t.Fatal("the account stayed")
	}
}

func TestDeleteNow_DuringGraceSpendsTheCancelToken(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	sw.projects.onDeleteNow = func(string) error { return errors.New("teardown failed") }
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	token := sw.mail.cancelToken
	if _, err := sw.svc.DeleteNowWithPassword(ctx, token); err != nil {
		t.Fatal(err)
	}
	deleteNow, noCancelLink, due := sw.deletionRow()
	if !deleteNow || !noCancelLink || !due {
		t.Fatalf("row: deleteNow=%v noCancelLink=%v due=%v", deleteNow, noCancelLink, due)
	}
	if _, err := sw.svc.Cancel(ctx, token); !errors.Is(err, accountdelete.ErrTokenInvalid) {
		t.Fatalf("a cancel after delete now got %v", err)
	}
	if _, err := sw.svc.PendingAccount(ctx, token); !errors.Is(err, accountdelete.ErrTokenInvalid) {
		t.Fatalf("the spent token still names an account: %v", err)
	}
}

func TestDeleteNow_DuringGraceWithoutAPasswordNeedsTheSecondLinkWhichExpires(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	if err := sw.svc.StartDeleteNowConfirm(ctx, sw.mail.cancelToken); err != nil {
		t.Fatal(err)
	}
	sw.exec(`UPDATE account_deletions SET now_confirm_by = now() - interval '1 second' WHERE user_id = $1`, alice)
	if _, err := sw.svc.DeleteNowWithLink(ctx, sw.mail.nowToken); !errors.Is(err, accountdelete.ErrTokenInvalid) {
		t.Fatalf("an expired link got %v", err)
	}
	if err := sw.svc.StartDeleteNowConfirm(ctx, sw.mail.cancelToken); err != nil {
		t.Fatal(err)
	}
	if _, err := sw.svc.DeleteNowWithLink(ctx, sw.mail.nowToken); err != nil {
		t.Fatal(err)
	}
	if !sw.accountGone() {
		t.Fatal("the account stayed")
	}
}

func TestDeleteNow_DuringGraceRefusedAndUntouchedWhileAProjectIsProtected(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	sw.exec(`UPDATE database_instances SET deletion_protection = true WHERE project_id = $1`, projOne)
	_, err := sw.svc.DeleteNowWithPassword(ctx, sw.mail.cancelToken)
	var refused *accountdelete.ProtectedProjectsError
	if !errors.As(err, &refused) {
		t.Fatalf("got %v", err)
	}
	if deleteNow, _, _ := sw.deletionRow(); deleteNow || len(sw.projects.deletedNow) != 0 {
		t.Fatal("a refused delete now changed the deletion")
	}
}

func TestDeleteNow_DuringGraceWaitsOutARunningSchedule(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	sw.exec(`UPDATE account_deletions SET busy_until = now() + interval '10 minutes' WHERE user_id = $1`, alice)
	if _, err := sw.svc.DeleteNowWithPassword(ctx, sw.mail.cancelToken); !errors.Is(err, accountdelete.ErrBusy) {
		t.Fatalf("got %v", err)
	}
	sw.exec(`UPDATE account_deletions SET busy_until = NULL WHERE user_id = $1`, alice)
	if _, err := sw.svc.DeleteNowWithPassword(ctx, sw.mail.cancelToken); err != nil {
		t.Fatalf("the token was spent by the busy answer: %v", err)
	}
}

func TestDeleteNow_AtTheStartAlsoTakesAProjectTheHolderAlreadyHadInItsSevenDays(t *testing.T) {
	sw := newServiceWorld(t, projOne, projBeingGone)
	sw.exec(`UPDATE database_instances SET status = 'PENDING_DELETION', deletion_due_at = now() + interval '6 days' WHERE project_id = $1`, projBeingGone)
	if _, err := sw.svc.Request(context.Background(), alice, true); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(sw.projects.deletedNow, projBeingGone) || !sw.accountGone() {
		t.Fatalf("deleted now %v, gone %v: nothing may wait 6 more days", sw.projects.deletedNow, sw.accountGone())
	}
}

// The grace is read from the database's clock by the purge; a host clock ahead of it must not hold delete now back.
func TestDeleteNow_ADeletionDatedAheadByTheHostClockIsStillPurged(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	sw.svc.SetClock(func() time.Time { return baseTime.Add(time.Hour) })
	if _, err := sw.svc.Request(context.Background(), alice, true); err != nil {
		t.Fatal(err)
	}
	if !sw.accountGone() {
		t.Fatal("the account stayed because the host clock was ahead of the database's")
	}
}

func TestDeleteNow_DuringGraceRefusedForASuspendedAccount(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	sw.exec(`INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ($1, $2, 'abuse')`, alice, alice+"@example.test")
	if _, err := sw.svc.DeleteNowWithPassword(ctx, sw.mail.cancelToken); !errors.Is(err, accountdelete.ErrSuspended) {
		t.Fatalf("got %v", err)
	}
	if deleteNow, _, _ := sw.deletionRow(); deleteNow || len(sw.projects.deletedNow) != 0 {
		t.Fatal("a suspended account's delete now changed the deletion")
	}
}
