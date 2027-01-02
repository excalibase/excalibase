//go:build integration

package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// noList is the real store whose list of the account's apps cannot be read: a blip after the suspension is saved.
type noList struct{ *pgstore.AdminConsole }

func (noList) OwnedApps(context.Context, string) ([]adminconsole.OwnedApp, error) {
	return nil, errors.New("connection reset")
}

// listFails is the real store whose project list fails once.
type listFails struct {
	*pgstore.Store
	failed bool
}

func (s *listFails) FindAll() ([]*domain.DatabaseInstance, error) {
	if !s.failed {
		s.failed = true
		return nil, errors.New("connection reset")
	}
	return s.Store.FindAll()
}

func failingSuspender(w *service.DeleteWorld) suspender {
	return suspender{SuspensionService: adminconsole.NewSuspensionService(noList{pgstore.NewAdminConsole(w.FirstPG.DB())}, noApps{}, w.FirstPG)}
}

// told is what staff read; after it the second server's pass runs once.
func told(w *service.DeleteWorld, h *handler.AdminHandler) string {
	answer := ask(routes(h), "DELETE", orgPath, orgWhy, false)
	secondPass(w)
	w.OrgDeletes(context.Background())
	return answer
}

func TestAnOrderThatIsSavedIsNeverCalledNothingDeleted(t *testing.T) {
	honest := func(t *testing.T, w *service.DeleteWorld, answer string) {
		t.Helper()
		if strings.Contains(answer, "nothing was deleted") && orgRows(w, service.DeleteOrgID) == 0 {
			t.Error("staff read that nothing was deleted, and it is deleted:", answer)
		}
	}
	t.Run("a read after the suspension fails", func(t *testing.T) {
		w, _ := service.NewDeleteWorld(t, 3)
		honest(t, w, told(w, admin(w.First, w.FirstPG, failingSuspender(w))))
	})
	t.Run("the project list fails", func(t *testing.T) {
		w, ids := service.NewDeleteWorld(t, 3)
		h := handler.NewAdminHandler(w.First, &listFails{Store: w.FirstPG}, w.FirstPG, w.FirstPG, nil, "", nil)
		h.SetOwnerSuspender(adminconsole.NewSuspensionService(pgstore.NewAdminConsole(w.FirstPG.DB()), noApps{}, w.FirstPG))
		h.SetOrgDeleteOrders(pgstore.NewAdminConsole(w.FirstPG.DB()).OrgDeletesOrdered, w.FirstPG.LeaderLock)
		answer := told(w, h)
		honest(t, w, answer)
		if !strings.Contains(answer, "goes on by itself") || !gone(w, ids) {
			t.Error(answer, w.State(ids))
		}
	})
	t.Run("the order cannot be read after a failed suspension", func(t *testing.T) {
		w, _ := service.NewDeleteWorld(t, 1)
		h := admin(w.First, w.FirstPG, failingSuspender(w))
		h.SetOrgDeleteOrders(func(context.Context) ([]string, error) { return nil, errors.New("down") }, w.FirstPG.LeaderLock)
		answer := ask(routes(h), "DELETE", orgPath, orgWhy, false)
		if !strings.HasPrefix(answer, "500") || !strings.Contains(answer, "not known whether the delete was saved") {
			t.Error(answer)
		}
	})
	t.Run("the order cannot be written, as on a full disk", func(t *testing.T) {
		w, ids := service.NewDeleteWorld(t, 3)
		exec(t, w, `CREATE FUNCTION full_disk() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'could not extend file' USING ERRCODE = '53100'; END $$`)
		exec(t, w, `CREATE TRIGGER full_disk BEFORE INSERT ON abuse_suspensions FOR EACH ROW EXECUTE FUNCTION full_disk()`)
		answer := told(w, admin(w.First, w.FirstPG, suspender{}))
		if !strings.Contains(answer, "nothing was deleted") {
			t.Error(answer)
		}
		untouched(t, w, ids)
	})
	t.Run("the delete cannot be claimed", func(t *testing.T) {
		w, ids := service.NewDeleteWorld(t, 3)
		h := admin(w.First, w.FirstPG, suspender{})
		h.SetOrgDeleteOrders(pgstore.NewAdminConsole(w.FirstPG.DB()).OrgDeletesOrdered, func(int64) storage.LeaderLock { return noLock{} })
		answer := told(w, h)
		if !strings.HasPrefix(answer, "503") || !strings.Contains(answer, "nothing was deleted") {
			t.Error(answer)
		}
		untouched(t, w, ids)
	})
}

// noLock is a platform database that does not answer.
type noLock struct{}

func (noLock) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	return nil, false, errors.New("down")
}
