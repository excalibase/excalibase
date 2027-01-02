package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// sharedLocks is the platform database's locks, seen by every server of a world.
type sharedLocks struct {
	held map[int64]bool
	err  error
}

func (l *sharedLocks) lock(key int64) storage.LeaderLock { return &sharedLock{l, key} }

type sharedLock struct {
	all *sharedLocks
	key int64
}

func (l *sharedLock) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	if l.all.err != nil {
		return nil, false, l.all.err
	}
	if l.all.held[l.key] {
		return nil, false, nil
	}
	l.all.held[l.key] = true
	return l, true, nil
}
func (l *sharedLock) Release(context.Context) error { delete(l.all.held, l.key); return nil }
func (l *sharedLock) Valid(context.Context) bool    { return true }

// orderWorld is one organisation with two projects and the written order to delete it.
type orderWorld struct {
	store    *inMemoryInstanceStore
	orgs     *adminOrgStore
	sus      *fakeOwnerSuspender
	audit    *syncAudit
	locks    *sharedLocks
	readErr  error
	released func() bool
}

func newOrderWorld() *orderWorld {
	project := func(id string) *domain.DatabaseInstance {
		return &domain.DatabaseInstance{ProjectID: id, OrgID: "org-9", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-" + id}
	}
	return &orderWorld{
		store: &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{"proj-1": project("proj-1"), "proj-2": project("proj-2")}},
		orgs:  &adminOrgStore{org: &domain.Org{ID: "org-9", Slug: "acme", OwnerID: "owner-1"}},
		sus:   &fakeOwnerSuspender{}, audit: &syncAudit{}, locks: &sharedLocks{held: map[int64]bool{}},
	}
}

// ordered is the written order: gone with the organisation and with the owner's release.
func (w *orderWorld) ordered(context.Context) ([]string, error) {
	if w.readErr != nil {
		return nil, w.readErr
	}
	if w.orgs.deleted || w.released != nil && w.released() {
		return nil, nil
	}
	return []string{"org-9"}, nil
}

func (w *orderWorld) server(t *testing.T) (*AdminHandler, http.Handler) {
	t.Helper()
	h := NewAdminHandler(newDockerProvSvc(t, w.store), w.store, w.orgs, w.audit, nil, "", nil)
	h.SetOwnerSuspender(w.sus)
	h.SetOrgDeleteOrders(w.ordered, w.locks.lock)
	r := chi.NewRouter()
	r.Delete("/api/admin/orgs/{orgId}", h.RevokeOrg)
	return h, r
}

func (w *orderWorld) untouched(t *testing.T) {
	t.Helper()
	if len(w.store.insts) != 2 || w.orgs.deleted || len(w.sus.closures) != 0 {
		t.Errorf("projects left %d, org deleted %v, mails %v: want nothing done", len(w.store.insts), w.orgs.deleted, w.sus.closures)
	}
}

func (w *orderWorld) finished(t *testing.T) {
	t.Helper()
	if len(w.store.insts) != 0 || !w.orgs.deleted {
		t.Errorf("projects left %d, org deleted %v: want all gone", len(w.store.insts), w.orgs.deleted)
	}
}

func staffRead(t *testing.T, got *httptest.ResponseRecorder, status int, words string) {
	t.Helper()
	if got.Code != status || !strings.Contains(got.Body.String(), words) {
		t.Errorf("got %d %s, want %d with %q", got.Code, got.Body.String(), status, words)
	}
}

func TestOrgDelete_TwoServersAtOnceDeleteOnce(t *testing.T) {
	w := newOrderWorld()
	_, first := w.server(t)
	second, secondRoutes := w.server(t)
	w.sus.onSuspend = func() {
		w.sus.onSuspend = nil
		staffRead(t, revoke(secondRoutes, revokeReasonBody), http.StatusAccepted, "already running")
		second.FinishOrgDeletes(context.Background())
		w.untouched(t)
	}
	staffRead(t, revoke(first, revokeReasonBody), http.StatusOK, `"dropped":2`)
	w.finished(t)
	if w.sus.calls != 1 || len(w.sus.closures) != 1 || len(w.locks.held) != 0 {
		t.Errorf("suspended %d times, mails %v, locks held %d", w.sus.calls, w.sus.closures, len(w.locks.held))
	}
}

func TestOrgDelete_LockThatCannotBeAskedDeletesNothing(t *testing.T) {
	w := newOrderWorld()
	h, routes := w.server(t)
	w.locks.err = errors.New("platform database down")
	staffRead(t, revoke(routes, revokeReasonBody), http.StatusServiceUnavailable, "nothing was deleted, try again")
	h.FinishOrgDeletes(context.Background())
	w.untouched(t)
	if w.sus.calls != 0 {
		t.Error("the owner was suspended by a delete that never began")
	}
	w.locks.err = nil
	staffRead(t, revoke(routes, revokeReasonBody), http.StatusOK, `"dropped":2`)
}

func TestOrgDelete_OrderThatCannotBeReadStopsAndStays(t *testing.T) {
	w := newOrderWorld()
	h, routes := w.server(t)
	w.readErr = errors.New("connection reset")
	staffRead(t, revoke(routes, revokeReasonBody), http.StatusInternalServerError, "it goes on by itself")
	h.FinishOrgDeletes(context.Background())
	w.untouched(t)
	w.readErr = nil
	h.FinishOrgDeletes(context.Background())
	w.finished(t)
	if entry := w.audit.first(t); entry.UserID != orgDeletePass || w.audit.count() != 1 {
		t.Errorf("audit = %+v, %d entries", entry, w.audit.count())
	}
}

func TestOrgDelete_UnreadableProjectListLeavesTheOrderToThePass(t *testing.T) {
	w := newOrderWorld()
	h, routes := w.server(t)
	w.store.findAllErr = errors.New("connection reset")
	staffRead(t, revoke(routes, revokeReasonBody), http.StatusInternalServerError, "it goes on by itself")
	w.untouched(t)
	w.store.findAllErr = nil
	h.FinishOrgDeletes(context.Background())
	w.finished(t)
}

func TestOrgDelete_ReleasedHalfwayAnswers409WithWhatIsGone(t *testing.T) {
	w := newOrderWorld()
	h, routes := w.server(t)
	w.released = func() bool { return len(w.store.insts) < 2 }
	staffRead(t, revoke(routes, revokeReasonBody), http.StatusConflict, "1 projects were already deleted")
	h.FinishOrgDeletes(context.Background())
	if len(w.store.insts) != 1 || w.orgs.deleted || len(w.sus.closures) != 0 {
		t.Errorf("projects left %d, org deleted %v, mails %v", len(w.store.insts), w.orgs.deleted, w.sus.closures)
	}
}

// Released after the last project, or while the mail goes out: the organisation stays.
func TestOrgDelete_ReleasedLateKeepsTheOrganisation(t *testing.T) {
	for name, tc := range map[string]struct {
		released func(w *orderWorld) bool
		mails    int
	}{
		"after the last project": {func(w *orderWorld) bool { return len(w.store.insts) == 0 }, 0},
		"during the mail":        {func(w *orderWorld) bool { return len(w.sus.closures) > 0 }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			w := newOrderWorld()
			_, routes := w.server(t)
			w.released = func() bool { return tc.released(w) }
			staffRead(t, revoke(routes, revokeReasonBody), http.StatusConflict, "the owner was released")
			if w.orgs.deleted || len(w.sus.closures) != tc.mails {
				t.Errorf("org deleted %v, mails %v", w.orgs.deleted, w.sus.closures)
			}
		})
	}
}

func TestOrgDelete_FailedMailRestsTenMinutesAndIsThenSentOnce(t *testing.T) {
	w := newOrderWorld()
	h, _ := w.server(t)
	w.sus.closureErr = errors.New("smtp down")
	h.FinishOrgDeletes(context.Background())
	w.sus.closureErr = nil
	h.noticeRest.Store("org-9", time.Now().Add(-noticeAgainAfter+time.Minute))
	h.FinishOrgDeletes(context.Background())
	if len(w.sus.closures) != 1 || w.orgs.deleted {
		t.Fatalf("within the rest: mails %v, org deleted %v", w.sus.closures, w.orgs.deleted)
	}
	h.noticeRest.Store("org-9", time.Now().Add(-noticeAgainAfter-time.Second))
	h.FinishOrgDeletes(context.Background())
	h.FinishOrgDeletes(context.Background())
	if len(w.sus.closures) != 2 || !w.orgs.deleted {
		t.Errorf("after the rest: mails %v, org deleted %v", w.sus.closures, w.orgs.deleted)
	}
}

// A project whose deletion failed belongs to the deletion sweep: the pass keeps the organisation and tells nobody.
func TestOrgDelete_PassLeavesAFailedProjectToTheSweep(t *testing.T) {
	w := newOrderWorld()
	h, _ := w.server(t)
	w.store.insts["proj-2"].DeletionError = "volume busy"
	h.FinishOrgDeletes(context.Background())
	if w.store.insts["proj-2"] == nil || w.store.insts["proj-1"] != nil || w.orgs.deleted || len(w.sus.closures) != 0 {
		t.Errorf("projects %d, org deleted %v, mails %v", len(w.store.insts), w.orgs.deleted, w.sus.closures)
	}
}

func TestOrgDelete_PassDoesNothingForAnOrgThatIsGoneOrAStoppedServer(t *testing.T) {
	w := newOrderWorld()
	h, _ := w.server(t)
	stopped, stop := context.WithCancel(context.Background())
	stop()
	h.FinishOrgDeletes(stopped)
	w.untouched(t)
	unwired := NewAdminHandler(h.provSvc, w.store, w.orgs, w.audit, nil, "", nil)
	unwired.FinishOrgDeletes(context.Background())
	w.untouched(t)
	w.orgs.org = &domain.Org{ID: "another"}
	h.FinishOrgDeletes(context.Background())
	w.untouched(t)
	if len(w.locks.held) != 0 {
		t.Error("the lock of a gone organisation was kept")
	}
}

func TestOrgDelete_PanicAnswers202AndKeepsNobodyOut(t *testing.T) {
	w := newOrderWorld()
	h, routes := w.server(t)
	h.SetDetachedRunner(func(f func()) { f() })
	w.sus.onClosure = func() { panic("mail template") }
	req := httptest.NewRequest("DELETE", "/api/admin/orgs/org-9?cascade=true", strings.NewReader(revokeReasonBody))
	req.Header.Set("Prefer", "respond-async")
	got := httptest.NewRecorder()
	routes.ServeHTTP(got, req)
	staffRead(t, got, http.StatusAccepted, string(domain.StatusDeleting))
	if w.orgs.deleted || len(w.locks.held) != 0 {
		t.Fatalf("org deleted %v, locks held %d", w.orgs.deleted, len(w.locks.held))
	}
	w.sus.onClosure = nil
	h.FinishOrgDeletes(context.Background())
	w.finished(t)
}

// The suspension answered with an error: what staff read depends on what is written down.
func TestOrgDelete_FailedSuspensionSaysWhatIsSaved(t *testing.T) {
	for name, tc := range map[string]struct {
		err, readErr error
		kept         bool
		status       int
		words        string
	}{
		"saved all the same": {errors.New("reset"), nil, true, http.StatusOK, `"dropped":2`},
		"not saved":          {errors.New("reset"), nil, false, http.StatusInternalServerError, "nothing was deleted"},
		"not known":          {errors.New("reset"), errors.New("down"), false, http.StatusInternalServerError, "not known whether the delete was saved"},
		"owner account gone": {adminconsole.ErrUserNotFound, nil, false, http.StatusOK, `"dropped":2`},
	} {
		t.Run(name, func(t *testing.T) {
			w := newOrderWorld()
			h, routes := w.server(t)
			w.sus.err, w.readErr = tc.err, tc.readErr
			if !tc.kept {
				h.orgDeletes = func(ctx context.Context) ([]string, error) {
					ids, err := w.ordered(ctx)
					return slices.DeleteFunc(ids, func(string) bool { return true }), err
				}
			}
			staffRead(t, revoke(routes, revokeReasonBody), tc.status, tc.words)
			if tc.status == http.StatusOK {
				w.finished(t)
				return
			}
			w.untouched(t)
			if len(w.locks.held) != 0 {
				t.Error("the refused delete kept the lock")
			}
		})
	}
}
