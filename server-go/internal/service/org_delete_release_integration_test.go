//go:build integration

package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

func suspensions(w *service.DeleteWorld) *adminconsole.SuspensionService {
	return adminconsole.NewSuspensionService(pgstore.NewAdminConsole(w.SecondPG.DB()), noApps{}, w.SecondPG)
}

func release(t *testing.T, w *service.DeleteWorld) {
	t.Helper()
	if _, err := suspensions(w).Unsuspend(context.Background(), adminconsole.Actor{ID: "staff"}, service.DeleteOwnerID, "a mistake"); err != nil {
		t.Error(err)
	}
}

func suspend(t *testing.T, w *service.DeleteWorld, why adminconsole.Reason) {
	t.Helper()
	if _, err := suspensions(w).Suspend(context.Background(), adminconsole.Actor{ID: "staff"}, service.DeleteOwnerID, why); err != nil {
		t.Fatal(err)
	}
}

func exec(t *testing.T, w *service.DeleteWorld, q string, args ...any) {
	t.Helper()
	if _, err := w.SecondPG.DB().Exec(q, args...); err != nil {
		t.Error(err)
	}
}

// handOver gives the organisation to somebody who is not suspended.
func handOver(t *testing.T, w *service.DeleteWorld) {
	t.Helper()
	exec(t, w, `UPDATE orgs SET owner_id = 'good' WHERE id = $1`, service.DeleteOrgID)
}

func goodOwner(t *testing.T, w *service.DeleteWorld) {
	t.Helper()
	good := &domain.User{ID: "good", Username: "good", Email: "good@example.test", PasswordHash: "x", Role: "user", Active: true}
	if err := w.SecondPG.CreateUser(context.Background(), good); err != nil {
		t.Fatal(err)
	}
}

func TestAReleasedOwnersOrgIsNeverDeleted(t *testing.T) {
	t.Run("released after the cut", func(t *testing.T) {
		w, ids := cutBetween(t)
		release(t, w)
		untouched(t, w, ids)
	})
	t.Run("released, then suspended for another reason", func(t *testing.T) {
		w, ids := cutBetween(t)
		release(t, w)
		suspend(t, w, adminconsole.Reason{Text: "spam"})
		untouched(t, w, ids)
	})
	t.Run("released on an older server", func(t *testing.T) {
		w, ids := cutBetween(t)
		// What the code before the order writes at a release, word for word.
		exec(t, w, `UPDATE users SET active = TRUE, updated_at = NOW() WHERE id = $1`, service.DeleteOwnerID)
		exec(t, w, `DELETE FROM abuse_suspensions WHERE user_id = $1`, service.DeleteOwnerID)
		untouched(t, w, ids)
	})
	t.Run("released while the pass is at the first project", func(t *testing.T) {
		w, ids := cutBetween(t)
		w.Apps.First = nil
		w.Second.SetOperationClaimer(service.OnClaim(w.SecondPG, 1, func() { release(t, w) }))
		w.OrgDeletes(context.Background())
		w.Pass()
		// The newest goes first; the project already begun is finished.
		if strings.Count(w.State(ids), "ACTIVE") != 2 || orgRows(w, service.DeleteOrgID) != 1 {
			t.Errorf("more than the project begun was deleted: %s", w.State(ids))
		}
	})
	t.Run("handed to somebody else", func(t *testing.T) {
		w, ids := cutBetween(t)
		goodOwner(t, w)
		handOver(t, w)
		untouched(t, w, ids)
	})
	t.Run("handed over while the pass is at the first project", func(t *testing.T) {
		w, ids := cutBetween(t)
		goodOwner(t, w)
		w.Second.SetOperationClaimer(service.OnClaim(w.SecondPG, 1, func() { handOver(t, w) }))
		w.OrgDeletes(context.Background())
		w.Pass()
		if orgRows(w, service.DeleteOrgID) != 1 || strings.Count(w.State(ids), "ACTIVE") != 2 {
			t.Errorf("another person's organisation: %s", w.State(ids))
		}
	})
	t.Run("the order cannot be read during the pass", func(t *testing.T) {
		w, _ := cutBetween(t)
		h := admin(w.Second, w.SecondPG, suspender{})
		asked := 0
		h.SetOrgDeleteOrders(func(context.Context) ([]string, error) {
			if asked++; asked > 2 { // the pass's list and the first project are answered
				return nil, errors.New("down")
			}
			return []string{service.DeleteOrgID}, nil
		}, w.SecondPG.LeaderLock)
		h.FinishOrgDeletes(context.Background())
		if orgRows(w, service.DeleteOrgID) != 1 {
			t.Error("went on without the order")
		}
	})
}

// The other direction of the release: an older server that suspends again keeps the order.
func TestAnOlderServersSuspensionKeepsTheOrder(t *testing.T) {
	w, ids := cutBetween(t)
	// The older code's statement, without the new column.
	exec(t, w, `INSERT INTO abuse_suspensions (user_id, email, reason, reason_code, suspended_at) VALUES ($1, 'x', 'y', 'other', NOW())
		ON CONFLICT (user_id) DO UPDATE SET email = EXCLUDED.email, reason = EXCLUDED.reason, reason_code = EXCLUDED.reason_code, suspended_at = EXCLUDED.suspended_at`,
		service.DeleteOwnerID)
	w.Pass()
	if !gone(w, ids) {
		t.Error("the order was lost:", w.State(ids))
	}
}

func TestAPlainSuspensionDeletesNothing(t *testing.T) {
	w, ids := service.NewDeleteWorld(t, 3)
	secondPass(w)
	secondOrg(t, w, "org-b")
	suspend(t, w, adminconsole.Reason{Text: "spam"})
	untouched(t, w, ids)
	// An order for the owner's other organisation, its server stopped at once.
	suspend(t, w, adminconsole.Reason{Text: "x", OrgClosed: true, DeleteOrg: "org-b"})
	untouched(t, w, ids)
	if orgRows(w, "org-b") != 0 {
		t.Error("the ordered one is still there")
	}
}
