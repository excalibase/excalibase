package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

type fakeAdminDeleter struct {
	outcome *accountdelete.Outcome
	err     error
	calls   []string
}

func (f *fakeAdminDeleter) AdminDelete(_ context.Context, userID, adminID string) (*accountdelete.Outcome, error) {
	f.calls = append(f.calls, userID+" by "+adminID)
	return f.outcome, f.err
}

func adminDelete(t *testing.T, deleter *fakeAdminDeleter) (*httptest.ResponseRecorder, *mockUserStore) {
	t.Helper()
	users := newMockUserStore()
	users.users["u1"] = &domain.User{ID: "u1", Active: true}
	h := NewAuthHandler(users, newMockTokenStore())
	h.SetAccountDeleter(deleter)
	admin := &domain.User{ID: "admin-1", Role: "platform_admin", Active: true}
	r := chi.NewRouter()
	r.Delete("/api/auth/users/{userId}", func(w http.ResponseWriter, req *http.Request) {
		h.DeleteUser(w, req.WithContext(auth.SetUser(req.Context(), admin)))
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/auth/users/u1", nil))
	return rec, users
}

// EXC-989: the admin delete went straight to DELETE FROM users and answered 500 for every org owner.
func TestAdminDeleteUser_GoesThroughTheDeletionService(t *testing.T) {
	deleter := &fakeAdminDeleter{outcome: &accountdelete.Outcome{Deleted: true}}
	rec, users := adminDelete(t, deleter)
	if rec.Code != http.StatusOK || len(deleter.calls) != 1 || deleter.calls[0] != "u1 by admin-1" {
		t.Fatalf("status %d calls %v", rec.Code, deleter.calls)
	}
	if users.users["u1"] == nil {
		t.Fatal("the handler deleted the row itself instead of leaving it to the service")
	}
}

func TestAdminDeleteUser_PendingWhileProjectsAreDeleted(t *testing.T) {
	rec, _ := adminDelete(t, &fakeAdminDeleter{outcome: &accountdelete.Outcome{}})
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"status":"pending"`) {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
}

func TestAdminDeleteUser_RefusalsAreNot500(t *testing.T) {
	cases := map[string]struct {
		err  error
		code int
	}{
		"shared org":   {&accountdelete.SharedOrgsError{Orgs: []accountdelete.Org{{ID: "org-t"}}}, http.StatusConflict},
		"protected":    {&accountdelete.ProtectedProjectsError{Projects: []accountdelete.Project{{ID: "p"}}}, http.StatusConflict},
		"last admin":   {accountdelete.ErrLastAdmin, http.StatusConflict},
		"pending":      {accountdelete.ErrAlreadyPending, http.StatusConflict},
		"no such user": {accountdelete.ErrNotFound, http.StatusNotFound},
		"store down":   {errors.New("pq: boom"), http.StatusInternalServerError},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rec, _ := adminDelete(t, &fakeAdminDeleter{err: c.err})
			if rec.Code != c.code || strings.Contains(rec.Body.String(), "pq:") {
				t.Fatalf("status %d body %s", rec.Code, rec.Body)
			}
		})
	}
}
