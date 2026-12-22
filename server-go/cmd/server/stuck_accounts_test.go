package main

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
)

type fakeStuckStore struct {
	stuck []accountdelete.Stuck
	err   error
	after time.Duration
}

func (f *fakeStuckStore) StuckDeletions(_ context.Context, after time.Duration) ([]accountdelete.Stuck, error) {
	f.after = after
	return f.stuck, f.err
}

func (*fakeStuckStore) ClaimStuckNotice(context.Context, string, time.Duration) (string, bool, error) {
	return "", false, nil
}

func (*fakeStuckStore) ReleaseStuckNotice(context.Context, string) error { return nil }

func TestStuckAccountList_ReadsWithTheSweepsDayAndNamesPhaseAndReasonForAnAdmin(t *testing.T) {
	asked := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	store := &fakeStuckStore{stuck: []accountdelete.Stuck{
		{UserID: "u-1", Email: "a@x.test", DeleteNow: true, RequestedAt: asked, DueAt: asked, Age: 30 * time.Hour, Notified: true,
			Blockers: []accountdelete.Blocker{{Kind: accountdelete.BlockerProject, ProjectID: "prj-1", ProjectName: "Shop", OrgID: "o1", OrgName: "Mine", Status: "DELETING"}}},
		{UserID: "u-2", Email: "b@x.test", RequestedAt: asked, DueAt: asked, Age: 18 * 24 * time.Hour},
		{UserID: "u-3", Email: "c@x.test", RequestedAt: asked, DueAt: asked, Age: 21 * 24 * time.Hour},
	}}
	briefs, err := stuckAccountList{store: store}.StuckAccountDeletions(context.Background())
	if err != nil || len(briefs) != 3 {
		t.Fatalf("briefs %+v err %v", briefs, err)
	}
	if store.after != accountdelete.StuckAfter {
		t.Fatalf("read with %v: the list and the alerts must use one rule", store.after)
	}
	if got := []string{briefs[0].Phase, briefs[1].Phase, briefs[2].Phase}; got[0] != "stuck" || got[1] != "deadline_near" || got[2] != "deadline_passed" {
		t.Fatalf("phases %v", got)
	}
	first := briefs[0]
	if !first.DeleteNow || !first.HolderNotified || first.Email != "a@x.test" || len(first.Blockers) != 1 ||
		first.Blockers[0].Reason != "its teardown is running or stopped part way" || first.Blockers[0].ProjectName != "Shop" {
		t.Fatalf("first %+v", first)
	}
	if !first.DeadlineAt.Equal(asked.Add(accountdelete.PersonalDataDeadline)) || briefs[1].DaysLeft != 2 || briefs[2].DaysLeft != 0 {
		t.Fatalf("deadline %v, days left %d and %d", first.DeadlineAt, briefs[1].DaysLeft, briefs[2].DaysLeft)
	}
	if briefs[1].Blockers == nil {
		t.Fatal("a deletion with no blocker named must carry an empty list, not null")
	}
}

func TestStuckAccountList_ReadFailureIsAnError(t *testing.T) {
	boom := errors.New("down")
	if _, err := (stuckAccountList{store: &fakeStuckStore{err: boom}}).StuckAccountDeletions(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("err %v", err)
	}
}

func attentionDeps(parts accountDeleteParts) *handlerDeps {
	return &handlerDeps{accountDelete: parts, adminAttentionHandler: handler.NewAdminAttentionHandler(adminconsole.NewAttention(nil))}
}

func TestMountAttention_ServesTheStuckListOnlyWhereTheDeletionIsWired(t *testing.T) {
	for _, wired := range []bool{true, false} {
		parts := accountDeleteParts{}
		if wired {
			parts.stuckAccounts = noStuckAccounts{}
		}
		d := attentionDeps(parts)
		r := chi.NewRouter()
		r.Route("/attention", func(r chi.Router) { mountAttention(r, d) })
		mounted := false
		err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			mounted = mounted || method == http.MethodGet && route == "/attention/stuck-account-deletions"
			return nil
		})
		if err != nil || mounted != wired {
			t.Errorf("wired=%v: mounted=%v err=%v", wired, mounted, err)
		}
	}
}

type noMail struct{}

func (noMail) CanMail() bool                                                          { return false }
func (noMail) DeletionStuck(context.Context, string, accountdelete.StuckNotice) error { return nil }

func TestStuckReporting_WiresTheStoreTheMailAndTheAlertsWhereThereAreAlerts(t *testing.T) {
	store, mail := &fakeStuckStore{}, noMail{}
	deps := stuckReporting(accountdelete.Deps{}, store, mail, service.NewAlertingService(t.TempDir()), func() service.AlertNotifier { return nil })
	if deps.Stuck != accountdelete.StuckStore(store) || deps.StuckMail != accountdelete.StuckNotifier(mail) || deps.StuckAlerts == nil {
		t.Fatalf("deps %+v, want the store, the mail and the alerts all wired", deps)
	}
	bare := stuckReporting(accountdelete.Deps{}, store, mail, nil, func() service.AlertNotifier { t.Fatal("asked for a notifier with no alerts"); return nil })
	if bare.Stuck == nil || bare.StuckMail == nil || bare.StuckAlerts != nil {
		t.Fatalf("deps %+v: with no alert table the stuck list and the holder mail still run, and no alert is raised", bare)
	}
}
