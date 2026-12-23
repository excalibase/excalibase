package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

// EXC-1131: creating projects and databases is limited per user and per org,
// counted where every server copy counts.

const createsPath = "/creates"

type brokenCounter struct{ ratelimit.Counter }

func (brokenCounter) Take(context.Context, string, int, time.Duration) (ratelimit.Result, error) {
	return ratelimit.Result{}, errors.New("counter down")
}

func spend(budget *CreateBudget, user *domain.User, token *domain.AccessToken, org string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, createsPath, nil)
	ctx := auth.SetUser(req.Context(), user)
	if token != nil {
		ctx = auth.SetToken(ctx, token)
	}
	w := httptest.NewRecorder()
	if budget.Allow(w, req.WithContext(ctx), org) {
		w.WriteHeader(http.StatusOK)
	}
	return w
}

func person(id string) *domain.User { return &domain.User{ID: id, Role: "user"} }

func TestCreateBudgetLimitsEachUser(t *testing.T) {
	budget := NewCreateBudget(ratelimit.NewMemory(), 2, 10)
	for i := 0; i < 2; i++ {
		if w := spend(budget, person("a"), nil, "org-1"); w.Code != http.StatusOK {
			t.Fatalf("attempt %d: %d %s", i, w.Code, w.Body)
		}
	}
	w := spend(budget, person("a"), nil, "org-2")
	if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), errCreateBudget) {
		t.Fatalf("third: %d %s", w.Code, w.Body)
	}
	if w.Header().Get(headerRetryAfter) == "" {
		t.Error("a refusal says when to come back")
	}
	if w := spend(budget, person("b"), nil, "org-1"); w.Code != http.StatusOK {
		t.Fatalf("another user: %d", w.Code)
	}
}

func TestCreateBudgetLimitsEachOrgAcrossUsers(t *testing.T) {
	budget := NewCreateBudget(ratelimit.NewMemory(), 2, 2)
	spend(budget, person("a"), nil, "org-1")
	spend(budget, person("b"), nil, "org-1")
	if w := spend(budget, person("c"), nil, "org-1"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("org's third: %d", w.Code)
	}
	// The org's refusal costs the person nothing: both of theirs are still there.
	for i := 0; i < 2; i++ {
		if w := spend(budget, person("c"), nil, "org-2"); w.Code != http.StatusOK {
			t.Fatalf("own org, attempt %d: %d", i, w.Code)
		}
	}
}

func TestCreateBudgetIsSharedByEveryServerCopy(t *testing.T) {
	counter := ratelimit.NewMemory()
	first, second := NewCreateBudget(counter, 1, 5), NewCreateBudget(counter, 1, 5)
	spend(first, person("a"), nil, "org-1")
	if w := spend(second, person("a"), nil, "org-1"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("second copy: %d", w.Code)
	}
}

func TestCreateBudgetRefusesWhenItCannotCount(t *testing.T) {
	budget := NewCreateBudget(brokenCounter{}, 5, 5)
	if w := spend(budget, person("a"), nil, "org-1"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d", w.Code)
	}
}

func TestCreateBudgetDoesNotCountPlatformStaffOrThePlatformItself(t *testing.T) {
	budget := NewCreateBudget(ratelimit.NewMemory(), 1, 1)
	admin := &domain.User{ID: "root", Role: rolePlatformAdmin}
	for i := 0; i < 3; i++ {
		if w := spend(budget, admin, nil, "org-1"); w.Code != http.StatusOK {
			t.Fatalf("admin attempt %d: %d", i, w.Code)
		}
	}
	if w := spend(budget, person("a"), nil, "org-1"); w.Code != http.StatusOK {
		t.Fatalf("the admin spent the org's budget: %d", w.Code)
	}
}

func TestCreateBudgetDoesNotCountThePlatformsOwnService(t *testing.T) {
	budget := NewCreateBudget(ratelimit.NewMemory(), 1, 1)
	service := &domain.User{ID: "svc", Role: "platform_admin", Active: true}
	token := &domain.AccessToken{Permissions: []string{"projects:create"}}
	spend(budget, service, token, "org-1")
	if w := spend(budget, service, token, "org-1"); w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
}

// --- every route that creates ---

func wantSpent(t *testing.T, first, second *httptest.ResponseRecorder) {
	t.Helper()
	if first.Code == http.StatusTooManyRequests {
		t.Fatalf("first: %d %s", first.Code, first.Body)
	}
	if second.Code != http.StatusTooManyRequests || !strings.Contains(second.Body.String(), errCreateBudget) {
		t.Fatalf("second: %d %s", second.Code, second.Body)
	}
}

func oneCreate() *CreateBudget { return NewCreateBudget(ratelimit.NewMemory(), 1, 1) }

func TestCreateProjectSpendsTheBudget(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleAdmin, 5)
	f.handler.SetCreateBudget(oneCreate())
	wantSpent(t, f.do(http.MethodPost, "/api/projects", containerCreate), f.do(http.MethodPost, "/api/projects", containerCreate))
}

func TestARefusedCallerSpendsNothingOfTheOrgsBudget(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleDeveloper, 5)
	budget := oneCreate()
	f.handler.SetCreateBudget(budget)
	f.do(http.MethodPost, "/api/projects", containerCreate)
	if w := spend(budget, person("an-owner"), nil, containerOrg); w.Code != http.StatusOK {
		t.Fatalf("a caller who may not create used up the org's budget: %d", w.Code)
	}
}

func TestAddDatabaseSpendsTheBudget(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	f.adder.SetCreateBudget(oneCreate())
	project := f.emptyProject(t)
	wantSpent(t, f.post(project, addPostgresBody, ""), f.post(project, addPostgresBody, ""))
}

func TestLegacyProvisionAndAddSpendTheBudget(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	f.adder.SetCreateBudget(oneCreate())
	f.adder.orgStore = nil
	f.router.Post("/api/provision", func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(auth.SetToken(r.Context(), &domain.AccessToken{}))
		f.adder.Provision(w, r)
	})
	f.router.Post("/api/provision/{projectId}/database", f.adder.AddDatabase)
	owner := &domain.User{ID: containerUser, Role: "user"}
	const bare = "proj-nodb000001"
	if err := f.store.Create(&domain.DatabaseInstance{ProjectID: bare, OrgID: containerOrg, OwnerID: containerUser, NoDatabase: true}); err != nil {
		t.Fatal(err)
	}
	add := func() *httptest.ResponseRecorder {
		return f.as(owner, http.MethodPost, "/api/provision/"+bare+"/database", addPostgresBody, "")
	}
	wantSpent(t, add(), add())
}

func TestProvisionSpendsTheBudget(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	f.adder.SetCreateBudget(oneCreate())
	f.adder.orgStore = f.orgs
	f.router.Post("/api/provision", f.adder.Provision)
	create := func() *httptest.ResponseRecorder {
		return f.as(&domain.User{ID: containerUser, Role: "user"}, http.MethodPost, "/api/provision",
			`{"projectName":"shop","orgId":"`+containerOrg+`","databaseType":"POSTGRESQL","postgresVersion":"17"}`, "")
	}
	wantSpent(t, create(), create())
}

func TestRetryFailedSpendsTheBudget(t *testing.T) {
	f := newRetryRouteFixture(t)
	budget := oneCreate()
	f.handler.SetCreateBudget(budget)
	spend(budget, person("user-1"), nil, "org1")
	if w := f.post("", ""); w.Code != http.StatusTooManyRequests {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
}

func TestCopyAndRestoreIntoANewProjectSpendTheBudget(t *testing.T) {
	for name, path := range map[string]string{"copy": "/copy", "restore": "/restore"} {
		t.Run(name, func(t *testing.T) {
			h := newCopyHarness(t, backedUpProject(), roomyPlan{}, true)
			h.handler.SetCreateBudget(oneCreate())
			h.router = chi.NewRouter()
			h.router.Post("/api/provision/{projectId}/backup/copy", h.handler.Copy)
			h.router.Post("/api/provision/{projectId}/backup/restore", h.handler.Restore)
			send := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/api/provision/p1/backup"+path, strings.NewReader(`{"name":"x","newProjectName":"x","backupId":"b1"}`))
				w := httptest.NewRecorder()
				h.router.ServeHTTP(w, req.WithContext(auth.SetUser(req.Context(), person("a"))))
				return w
			}
			wantSpent(t, send(), send())
		})
	}
}
