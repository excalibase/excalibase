//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
)

type stuckMailLog struct {
	to      []string
	notices []accountdelete.StuckNotice
}

func (m *stuckMailLog) CanMail() bool { return true }
func (m *stuckMailLog) DeletionStuck(_ context.Context, address string, notice accountdelete.StuckNotice) error {
	m.to = append(m.to, address)
	m.notices = append(m.notices, notice)
	return nil
}

type stuckAlertLog struct{ syncs [][]accountdelete.Stuck }

func (a *stuckAlertLog) SyncStuck(_ context.Context, stuck []accountdelete.Stuck) {
	a.syncs = append(a.syncs, stuck)
}

// A delete-now whose project cannot be deleted stays pending. Past its day, the sweep reports it with the blocker,
// mails the holder once, and, when the project finally goes and the account with it, reports an empty list.
func TestStuck_ASweepOverARealStoreAlertsMailsOnceAndClearsWhenTheDeletionFinishes(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	mail, alerts := &stuckMailLog{}, &stuckAlertLog{}
	svc := accountdelete.NewService(accountdelete.Deps{Store: sw.store, Projects: sw.projects, Notifier: sw.mail,
		Stuck: sw.store, StuckMail: mail, StuckAlerts: alerts})
	svc.SetBackground(func(work func()) { work() })
	sw.exec(`UPDATE database_instances SET project_name = 'Shop' WHERE project_id = $1`, projOne)
	sw.projects.onDeleteNow = func(string) error { return errors.New("teardown failed") }
	ctx := context.Background()
	if _, err := svc.Request(ctx, alice, true); err != nil {
		t.Fatal(err)
	}

	svc.RunDue(ctx)
	if len(mail.to) != 0 || len(alerts.syncs) == 0 || len(alerts.syncs[len(alerts.syncs)-1]) != 0 {
		t.Fatalf("an hour in: mail %v, syncs %d: nothing is stuck yet, and the sweep still hands the alerts an empty list", mail.to, len(alerts.syncs))
	}

	sw.exec(`UPDATE account_deletions SET requested_at = now() - interval '30 hours', due_at = now() - interval '30 hours' WHERE user_id = $1`, alice)
	alerts.syncs = nil
	svc.RunDue(ctx)
	last := alerts.syncs[len(alerts.syncs)-1]
	if len(last) != 1 || last[0].UserID != alice || len(last[0].Blockers) != 1 || last[0].Blockers[0].ProjectName != "Shop" {
		t.Fatalf("stuck %+v, want alice's deletion with the project that blocks it", last)
	}
	if len(mail.to) != 1 || mail.to[0] != alice+"@example.test" || len(mail.notices[0].Projects) != 1 || mail.notices[0].Projects[0] != "Shop" {
		t.Fatalf("mail %v %+v, want one notice to the holder naming the project", mail.to, mail.notices)
	}
	svc.RunDue(ctx)
	if len(mail.to) != 1 {
		t.Fatalf("%d mails after a second pass, want the one", len(mail.to))
	}

	sw.projects.onDeleteNow = nil
	svc.RunDue(ctx)
	if !sw.accountGone() {
		t.Fatal("the deletion did not finish once the project could be deleted")
	}
	if final := alerts.syncs[len(alerts.syncs)-1]; len(final) != 0 {
		t.Fatalf("stuck %+v after the account was purged, want none so the alerts close", final)
	}
}

// The age a deletion has when its alert says "personal data deadline in 2 days" is the database's, 18 days after the request.
func TestStuck_TheEighteenDayPhaseIsReadFromTheRequestDate(t *testing.T) {
	sw := newServiceWorld(t, projOne)
	sw.projects.onDeleteNow = func(string) error { return errors.New("teardown failed") }
	ctx := context.Background()
	if _, err := sw.svc.Request(ctx, alice, true); err != nil {
		t.Fatal(err)
	}
	sw.exec(`UPDATE account_deletions SET requested_at = now() - interval '18 days', due_at = now() - interval '18 days' WHERE user_id = $1`, alice)
	stuck, err := sw.store.StuckDeletions(ctx, accountdelete.StuckAfter)
	if err != nil || len(stuck) != 1 {
		t.Fatalf("stuck %+v err %v", stuck, err)
	}
	if stuck[0].Phase() != accountdelete.PhaseDeadlineNear || stuck[0].DaysLeft() != 2 {
		t.Fatalf("phase %v with %d days left, want the deadline near with 2", stuck[0].Phase(), stuck[0].DaysLeft())
	}
	// A normal deletion is due 7 days after the request: stuck 18 days in, counted from the request date, not the due date.
	sw.exec(`UPDATE account_deletions SET delete_now = false, requested_at = now() - interval '18 days', due_at = now() - interval '11 days' WHERE user_id = $1`, alice)
	stuck, _ = sw.store.StuckDeletions(ctx, accountdelete.StuckAfter)
	if len(stuck) != 1 || stuck[0].Phase() != accountdelete.PhaseDeadlineNear {
		t.Fatalf("a 7-day deletion stuck for 11 days past due: %+v", stuck)
	}
}
