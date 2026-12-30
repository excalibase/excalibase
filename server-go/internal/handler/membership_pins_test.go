package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// standing is what the store answers for the caller's membership of the org.
// The Postgres store reports a non-member as a wrapped sql.ErrNoRows; other
// stores answer (nil, nil).
type standing struct {
	name   string
	member *domain.OrgMember
	err    error
}

func memberStanding(role string) standing {
	return standing{name: role, member: &domain.OrgMember{OrgID: pinOrg, UserID: pinUser, Role: role}}
}

const (
	pinOrg  = "org-pin"
	pinUser = "user-pin"
)

var pinStandings = []standing{
	memberStanding(domain.OrgRoleOwner),
	memberStanding(domain.OrgRoleAdmin),
	memberStanding(domain.OrgRoleDeveloper),
	memberStanding(domain.OrgRoleViewer),
	{name: "non-member"},
	{name: "no-rows", err: fmt.Errorf("org member not found: %w", sql.ErrNoRows)},
	{name: "store-error", err: errors.New("database down")},
}

// pinStore answers every membership read from one standing.
type pinStore struct {
	storage.OrgStore
	standing standing
	orgs     []*domain.Org
	orgsErr  error
	listed   []*domain.OrgMember
}

func (s *pinStore) GetOrgMember(context.Context, string, string) (*domain.OrgMember, error) {
	return s.standing.member, s.standing.err
}

func (s *pinStore) FindOrgsByUser(context.Context, string) ([]*domain.Org, error) {
	return s.orgs, s.orgsErr
}

func (s *pinStore) ListOrgMembers(context.Context, string) ([]*domain.OrgMember, error) {
	return s.listed, nil
}

func (s *pinStore) ListRowlessPrincipals(context.Context, string) ([]*storage.RowlessPrincipal, error) {
	return nil, nil
}

func pinRequest(method string) *http.Request {
	req := httptest.NewRequest(method, "/orgs/"+pinOrg+"/x", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("orgId", pinOrg)
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, rctx)
	return req.WithContext(auth.SetUser(ctx, &domain.User{ID: pinUser}))
}

func isMember(s standing) bool { return s.member != nil && s.err == nil }

func TestPinMayInOrg(t *testing.T) {
	for _, s := range pinStandings {
		t.Run(s.name, func(t *testing.T) {
			member, may := mayInOrg(t.Context(), &pinStore{standing: s}, pinOrg, pinUser, authz.OrgDelete)
			if member != isMember(s) || may != (isMember(s) && s.member.Role == domain.OrgRoleOwner) {
				t.Fatalf("member=%v may=%v", member, may)
			}
		})
	}
}

func TestPinCreditsAndBudgetAnswerMembersOnly(t *testing.T) {
	for _, s := range pinStandings {
		t.Run(s.name, func(t *testing.T) {
			want := outsiderAnswer(s)
			if isMember(s) {
				want = http.StatusOK
			}
			credits := &CreditsHandler{members: &pinStore{standing: s}}
			w := httptest.NewRecorder()
			if _, _, ok := credits.member(w, pinRequest(http.MethodGet)); ok != isMember(s) || (!ok && w.Code != want) {
				t.Fatalf("credits ok=%v code=%d", ok, w.Code)
			}
			budget := NewPlanBudgetHandler(&fakeBudgetSource{report: planbudget.Report{Services: []planbudget.ServiceUse{}}}, &pinStore{standing: s})
			w = httptest.NewRecorder()
			budget.Report(w, pinRequest(http.MethodGet))
			if w.Code != want {
				t.Fatalf("budget %d, want %d", w.Code, want)
			}
		})
	}
}

func TestPinRetainedBackupsByRole(t *testing.T) {
	want := map[string]int{"owner": 200, "admin": 200, "developer": 403, "viewer": 403, "non-member": 404, "no-rows": 404, "store-error": 404}
	for _, s := range pinStandings {
		t.Run(s.name, func(t *testing.T) {
			h := NewRetainedBackupsHandler(nil, &pinStore{standing: s})
			w := httptest.NewRecorder()
			if ok := h.authorize(w, pinRequest(http.MethodGet), pinOrg); ok != (want[s.name] == 200) || (!ok && w.Code != want[s.name]) {
				t.Fatalf("ok=%v code=%d", ok, w.Code)
			}
		})
	}
}

func TestPinOrgMembershipHelpers(t *testing.T) {
	for _, s := range pinStandings {
		t.Run(s.name, func(t *testing.T) {
			h := NewOrgHandler(&pinStore{standing: s}, nil)
			w := httptest.NewRecorder()
			if got := h.requireMember(w, pinRequest(http.MethodGet), pinOrg, pinUser); got != isMember(s) {
				t.Fatalf("requireMember = %v", got)
			}
			if want := outsiderAnswer(s); !isMember(s) && w.Code != want {
				t.Fatalf("code=%d, want %d", w.Code, want)
			}
		})
	}
}

// outsiderAnswer is what somebody not found to be a member is told; a store
// that could not say is told to try again (EXC-1375).
func outsiderAnswer(s standing) int {
	if s.name == "store-error" {
		return http.StatusServiceUnavailable
	}
	return http.StatusNotFound
}

func TestPinDenyOrgActionTellsOutsidersTheOrgIsGone(t *testing.T) {
	for _, s := range pinStandings {
		t.Run(s.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			NewOrgHandler(&pinStore{standing: s}, nil).denyOrgAction(w, pinRequest(http.MethodGet), pinOrg, pinUser, "nope")
			want := map[bool]int{true: http.StatusForbidden, false: outsiderAnswer(s)}[isMember(s)]
			if w.Code != want {
				t.Fatalf("%d, want %d", w.Code, want)
			}
		})
	}
}

func TestPinRequireOrgMemberSeparatesAbsentFromFailure(t *testing.T) {
	for _, s := range pinStandings {
		t.Run(s.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			ok := NewOrgHandler(&pinStore{standing: s}, nil).requireOrgMember(w, pinRequest(http.MethodGet), pinOrg, "someone")
			want := map[bool]int{true: http.StatusOK, false: http.StatusNotFound}[isMember(s)]
			if s.name == "store-error" {
				want = http.StatusInternalServerError
			}
			if ok != isMember(s) || (!ok && w.Code != want) {
				t.Fatalf("ok=%v code=%d, want %d", ok, w.Code, want)
			}
		})
	}
}

func TestPinSuspendedOrgGateByStanding(t *testing.T) {
	want := map[string]int{"owner": 403, "admin": 403, "developer": 403, "viewer": 403, "non-member": 204, "no-rows": 204, "store-error": 503}
	for _, s := range pinStandings {
		t.Run(s.name, func(t *testing.T) {
			h := NewOrgHandler(&pinStore{standing: s}, nil)
			h.SetOrgGuard(suspendedOrgGuard(pinOrg))
			gated := h.refuseSuspendedMemberWrites(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
			w := httptest.NewRecorder()
			gated.ServeHTTP(w, pinRequest(http.MethodPost))
			if w.Code != want[s.name] {
				t.Fatalf("%d, want %d: %s", w.Code, want[s.name], w.Body.String())
			}
		})
	}
}

func TestPinOrgListsAndMemberList(t *testing.T) {
	orgs := []*domain.Org{{ID: pinOrg}}
	h := NewOrgHandler(&pinStore{orgs: orgs}, nil)
	w := httptest.NewRecorder()
	h.ListMyOrgs(w, pinRequest(http.MethodGet))
	if w.Code != 200 || !strings.Contains(w.Body.String(), pinOrg) {
		t.Fatalf("my orgs %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	NewOrgHandler(&pinStore{orgsErr: errors.New("down")}, nil).ListMyOrgs(w, pinRequest(http.MethodGet))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("my orgs on error %d", w.Code)
	}
	w = httptest.NewRecorder()
	NewOrgHandler(&pinStore{}, nil).ListMyOrgs(w, pinRequest(http.MethodGet))
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("no orgs %d %s", w.Code, w.Body.String())
	}
	for _, s := range pinStandings {
		w = httptest.NewRecorder()
		list := &pinStore{standing: s, listed: []*domain.OrgMember{{UserID: "u9", Role: "admin"}}}
		NewOrgHandler(list, nil).ListOrgMembers(w, pinRequest(http.MethodGet))
		wantCode := map[bool]int{true: 200, false: outsiderAnswer(s)}[isMember(s)]
		if w.Code != wantCode || (isMember(s) && !strings.Contains(w.Body.String(), "u9")) {
			t.Fatalf("%s: member list %d %s", s.name, w.Code, w.Body.String())
		}
	}
}

func TestPinContainerListFollowsTheCallersOrgs(t *testing.T) {
	h := NewContainerProjectHandler(nil, &pinStore{orgsErr: errors.New("down")}, nil)
	w := httptest.NewRecorder()
	h.List(w, pinRequest(http.MethodGet))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("list on error %d", w.Code)
	}
}

// A store error is an error (EXC-1412): never an empty list, and never everyone's.
func TestPinInstanceListIsRefusedWhenOrgLookupFails(t *testing.T) {
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "proj-pin", OrgID: pinOrg}); err != nil {
		t.Fatal(err)
	}
	for orgs, wantListed := range map[*pinStore]bool{
		{orgsErr: errors.New("down")}:        false,
		{orgs: []*domain.Org{{ID: pinOrg}}}:  true,
		{orgs: []*domain.Org{{ID: "other"}}}: false,
	} {
		h := NewProvisioningHandler(service.NewProvisioningService(store, provisioner.NewFactory(), nil), orgs)
		w := httptest.NewRecorder()
		h.ListInstances(w, pinRequest(http.MethodGet))
		want := http.StatusOK
		if orgs.orgsErr != nil {
			want = http.StatusInternalServerError
		}
		if w.Code != want || strings.Contains(w.Body.String(), "proj-pin") != wantListed {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
}

// Postgres reports a vanished token owner as ErrNoRows, which the revoke path answers as a failure.
func TestPinRevokeAnswersAMissingOwnerByStoreAnswer(t *testing.T) {
	want := map[string]int{"non-member": 403, "no-rows": 500, "store-error": 500, "owner": 200, "viewer": 200}
	for _, s := range []standing{pinStandings[0], pinStandings[3], pinStandings[4], pinStandings[5], pinStandings[6]} {
		t.Run(s.name, func(t *testing.T) {
			store := &standingRevokeStore{fakeRevokeStore: newFakeRevokeStore(), standing: s}
			w := asMember(t, revokeHandler2(store), http.MethodDelete, "/api/projects/proj-a/ai-activity/tokens/theirs", domain.OrgRoleOwner)
			if w.Code != want[s.name] {
				t.Fatalf("%d, want %d: %s", w.Code, want[s.name], w.Body.String())
			}
		})
	}
}

type standingRevokeStore struct {
	*fakeRevokeStore
	standing standing
}

func (s *standingRevokeStore) GetOrgMember(context.Context, string, string) (*domain.OrgMember, error) {
	return s.standing.member, s.standing.err
}

func revokeHandler2(store ActivityRevokeStore) *AIActivityHandler {
	h := NewAIActivityHandler(&fakeProjectAudit{}, fakeTokenList{})
	h.SetRevokeStore(store)
	return h
}
