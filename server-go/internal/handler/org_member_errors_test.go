package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func TestWriteOrgMemberChangeError(t *testing.T) {
	cases := map[error]int{
		fmt.Errorf("wrap: %w", storage.ErrOrgMemberNotFound): http.StatusNotFound,
		storage.ErrOrgNotFound:                               http.StatusNotFound,
		storage.ErrActorNotAllowed:                           http.StatusForbidden,
		storage.ErrLastOwner:                                 http.StatusConflict,
		storage.ErrOwnerOnly:                                 http.StatusForbidden,
		errors.New("pq: connection refused"):                 http.StatusInternalServerError,
	}
	for err, want := range cases {
		w := httptest.NewRecorder()
		writeOrgMemberChangeError(w, err, "failed")
		if w.Code != want {
			t.Errorf("%v: got %d, want %d", err, w.Code, want)
		}
		if strings.Contains(w.Body.String(), "pq") {
			t.Errorf("%v: answer leaks the driver: %s", err, w.Body.String())
		}
	}
}

func TestWriteProjectMemberAddError(t *testing.T) {
	cases := map[error]int{
		storage.ErrProjectMemberExists:       http.StatusConflict,
		storage.ErrUserNotFound:              http.StatusNotFound,
		storage.ErrProjectNotFound:           http.StatusNotFound,
		storage.ErrOrgNotFound:               http.StatusNotFound,
		storage.ErrActorNotAllowed:           http.StatusForbidden,
		errors.New("pq: connection refused"): http.StatusInternalServerError,
	}
	for err, want := range cases {
		w := httptest.NewRecorder()
		writeProjectMemberAddError(w, err)
		if w.Code != want {
			t.Errorf("%v: got %d, want %d", err, w.Code, want)
		}
	}
}

func TestRequireOrgMember(t *testing.T) {
	orgs := fakestore.NewOrgs()
	orgs.AddOrg("org1", domain.Free)
	orgs.AddMember("org1", "bob", domain.OrgRoleDeveloper)
	h := NewOrgHandler(orgs, nil)
	req := httptest.NewRequest("POST", "/", nil)

	for userID, want := range map[string]int{"": http.StatusBadRequest, "nobody": http.StatusNotFound} {
		w := httptest.NewRecorder()
		if h.requireOrgMember(w, req, "org1", userID) || w.Code != want {
			t.Errorf("%q: got %d, want %d", userID, w.Code, want)
		}
	}
	if !h.requireOrgMember(httptest.NewRecorder(), req, "org1", "bob") {
		t.Error("an org member was refused")
	}

	orgs.Err = errors.New("pq: down")
	w := httptest.NewRecorder()
	if h.requireOrgMember(w, req, "org1", "bob") || w.Code != http.StatusInternalServerError {
		t.Errorf("store failure: got %d, want 500", w.Code)
	}
}

// projectRemovals records the removals from a project and answers them as told.
type projectRemovals struct {
	*fakestore.Orgs
	err    error
	asked  string
	change storage.MemberChange
}

func (p *projectRemovals) RemoveProjectMember(_ context.Context, projectID string, change storage.MemberChange) error {
	p.asked, p.change = projectID, change
	return p.err
}

// The store is told who asks, in which organization, and its refusal is passed on with its reason.
func TestRemoveProjectMemberNamesWhoAsks(t *testing.T) {
	for err, want := range map[error]int{nil: http.StatusOK, storage.ErrActorNotAllowed: http.StatusForbidden, errors.New("down"): http.StatusInternalServerError} {
		orgs := &projectRemovals{Orgs: fakestore.NewOrgs(), err: err}
		orgs.AddOrg("org1", domain.Free)
		orgs.AddMember("org1", "boss", domain.OrgRoleOwner)
		instances := fakestore.NewInstances()
		if err := instances.Create(&domain.DatabaseInstance{ProjectID: "p1", OrgID: "org1", Status: "ACTIVE"}); err != nil {
			t.Fatal(err)
		}
		h := NewOrgHandler(orgs, nil)
		h.SetInstanceStore(instances)
		h.SetOrgGuard(suspendedOrgGuard())
		r := chi.NewRouter()
		r.Delete("/orgs/{orgId}/projects/{projectId}/members/{userId}", h.RemoveProjectMember)
		req := httptest.NewRequest(http.MethodDelete, "/orgs/org1/projects/p1/members/u2", nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "boss", Role: "user"})))
		if w.Code != want {
			t.Errorf("%v: %d %s, want %d", err, w.Code, w.Body.String(), want)
		}
		if orgs.asked != "p1" || orgs.change != (storage.MemberChange{OrgID: "org1", ActorID: "boss", UserID: "u2"}) {
			t.Errorf("asked for %q %+v", orgs.asked, orgs.change)
		}
	}
}
