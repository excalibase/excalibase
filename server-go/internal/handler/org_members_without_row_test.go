package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// rowlessStore is an org where the caller is the owner and the two member reads answer as told.
type rowlessStore struct {
	pinStore
	rowless               []*storage.RowlessPrincipal
	rowlessErr, removeErr error
	principalErr          error
	fellBack              bool
}

func (s *rowlessStore) ListRowlessPrincipals(context.Context, string) ([]*storage.RowlessPrincipal, error) {
	return s.rowless, s.rowlessErr
}

func (s *rowlessStore) RemoveOrgMember(context.Context, storage.MemberChange) error {
	return s.removeErr
}

func (s *rowlessStore) RemovePrincipal(context.Context, storage.MemberChange) error {
	s.fellBack = true
	return s.principalErr
}

func ownedRowlessStore() *rowlessStore {
	return &rowlessStore{pinStore: pinStore{standing: memberStanding(domain.OrgRoleOwner),
		listed: []*domain.OrgMember{{UserID: "u-row", Role: "admin"}}}}
}

func listMembers(s *rowlessStore) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	NewOrgHandler(s, nil).ListOrgMembers(w, pinRequest(http.MethodGet))
	return w
}

func TestMemberListAddsPeopleWithoutARowAsCustom(t *testing.T) {
	store := ownedRowlessStore()
	store.rowless = []*storage.RowlessPrincipal{
		{OrgID: pinOrg, UserID: "u-scoped", Email: "s@example.com", Username: "s", Attachments: 1},
		{OrgID: pinOrg, UserID: "u-row", Email: "r@example.com", Username: "r", Attachments: 1},
	}
	w := listMembers(store)
	var members []*domain.OrgMember
	if err := json.NewDecoder(w.Body).Decode(&members); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %v", w.Code, err)
	}
	if len(members) != 2 || members[0].Role != "admin" || members[1].UserID != "u-scoped" ||
		members[1].Role != "custom" || members[1].Email != "s@example.com" || members[1].OrgID != pinOrg {
		t.Fatalf("listed %+v %+v", members[0], members[len(members)-1])
	}
}

func TestMemberListFailsWhenThePeopleWithoutARowCannotBeRead(t *testing.T) {
	store := ownedRowlessStore()
	store.rowlessErr = errors.New("database down")
	w := listMembers(store)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestRemovingAMemberFallsBackToTheirAttachments(t *testing.T) {
	notFound, down := storage.ErrOrgMemberNotFound, errors.New("database down")
	cases := map[string]struct {
		row, principal error
		status         int
		fellBack       bool
	}{
		"a row member":                 {status: http.StatusOK},
		"no row, attachments":          {row: notFound, status: http.StatusOK, fellBack: true},
		"nobody":                       {row: notFound, principal: notFound, status: http.StatusNotFound, fellBack: true},
		"an unknown id":                {row: notFound, principal: storage.ErrUserNotFound, status: http.StatusNotFound, fellBack: true},
		"a caller without the right":   {row: notFound, principal: storage.ErrActorNotAllowed, status: http.StatusForbidden, fellBack: true},
		"an owner, not by an owner":    {row: notFound, principal: storage.ErrOwnerOnly, status: http.StatusForbidden, fellBack: true},
		"a denied person, by an admin": {row: notFound, principal: storage.ErrDeniedRemoval, status: http.StatusForbidden, fellBack: true},
		"a denied row, by an admin":    {row: storage.ErrDeniedRemoval, status: http.StatusForbidden},
		"the row read fails":           {row: down, status: http.StatusInternalServerError},
		"the second read fails":        {row: notFound, principal: down, status: http.StatusInternalServerError, fellBack: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			store := ownedRowlessStore()
			store.removeErr, store.principalErr = c.row, c.principal
			h := NewOrgHandler(store, nil)
			h.SetOrgGuard(suspendedOrgGuard())
			w := httptest.NewRecorder()
			h.RemoveOrgMember(w, pinRequest(http.MethodDelete))
			if w.Code != c.status || store.fellBack != c.fellBack {
				t.Fatalf("%d %s, fell back %v", w.Code, w.Body.String(), store.fellBack)
			}
			if c.status == http.StatusNotFound && w.Body.String() != nobodyAnswer(t) {
				t.Fatalf("answer %s", w.Body.String())
			}
		})
	}
}

// nobodyAnswer is what a removal of nobody has always said.
func nobodyAnswer(t *testing.T) string {
	t.Helper()
	w := httptest.NewRecorder()
	writeOrgMemberChangeError(w, storage.ErrOrgMemberNotFound, "")
	return w.Body.String()
}
