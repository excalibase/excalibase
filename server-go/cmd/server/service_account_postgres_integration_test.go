//go:build integration

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/go-chi/chi/v5"
)

const (
	pgOrgA = "org-sa-a"
	pgOrgB = "org-sa-b"
)

// pgAccountWorld is a service account's key checked by the real key store, the real router's gate and the policy
// decision over rows in a real database: two orgs with one project and one database each.
type pgAccountWorld struct {
	t         *testing.T
	store     *postgres.Store
	router    http.Handler
	key       auth.ServiceAccountKey
	accountID string
	owner     string
	projects  map[string]*domain.Project // by org
	databases map[string]string          // database key by org
}

func newPgAccountWorld(t *testing.T) *pgAccountWorld {
	t.Helper()
	w := &pgAccountWorld{t: t, store: pgstore.New(t), projects: map[string]*domain.Project{}, databases: map[string]string{}}
	ctx := credgen.Unchecked(context.Background())
	for _, org := range []string{pgOrgA, pgOrgB} {
		w.seedOrg(ctx, org)
	}
	account, err := w.store.CreateServiceAccount(ctx, storage.ServiceAccountDraft{OrgID: pgOrgA, Name: "deploy-bot", CreatedBy: w.owner})
	if err != nil {
		t.Fatal(err)
	}
	w.accountID = account.ID
	w.key, err = auth.GenerateServiceAccountKey()
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.store.CreateServiceAccountKey(ctx, storage.ServiceAccountKeyDraft{OrgID: pgOrgA, ServiceAccountID: account.ID, CreatedBy: w.owner,
		KeyID: w.key.KeyID, SecretHash: auth.HashAccessKeySecret(w.key.Secret), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	w.router = w.buildRouter()
	return w
}

func (w *pgAccountWorld) seedOrg(ctx context.Context, org string) {
	w.t.Helper()
	owner := &domain.User{ID: "owner-" + org, Username: testutil.FixtureToken(org), Email: org + "@test.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true, Kind: domain.UserKindHuman}
	if err := w.store.CreateUser(ctx, owner); err != nil {
		w.t.Fatal(err)
	}
	if err := w.store.CreateOrgWithOwner(ctx, &domain.Org{ID: org, Name: org, Slug: org, Tier: domain.Free, OwnerID: owner.ID}, 0); err != nil {
		w.t.Fatal(err)
	}
	if org == pgOrgA {
		w.owner = owner.ID
	}
	project := &domain.Project{OrgID: org, OwnerID: owner.ID, Name: "shop", Status: domain.ProjectActive}
	database := &domain.DatabaseInstance{ProjectID: "proj-" + strings.TrimPrefix(org, "org-"), OrgID: org, OwnerID: owner.ID, Status: "ACTIVE"}
	err := w.store.WithV2Writer(ctx, func(writer storage.ProjectWriter) error {
		if err := writer.CreateProject(ctx, project); err != nil {
			return err
		}
		return writer.InsertDatabase(ctx, database, project.ID)
	})
	if err != nil {
		w.t.Fatal(err)
	}
	w.projects[org], w.databases[org] = project, database.ProjectID
}

func (w *pgAccountWorld) buildRouter() http.Handler {
	deps := &handlerDeps{features: features.NewStatic(features.IAM, features.ProjectContainers), containerFinder: containerFinderOf(w.store)}
	reached := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		permit, _ := auth.ServiceAccountPermitOf(r.Context())
		_, _ = rw.Write([]byte(permit.ProjectID + "|" + permit.AccountID))
	})
	router := chi.NewRouter()
	router.Use(auth.ExtractAuthWithServiceAccounts(w.store, nil, nil, w.store, iamEnabled(deps.features)))
	router.Use(custommw.ServiceAccountGate(serviceAccountDecider(w.store, deps)))
	router.With(auth.RequireAuth).Get("/api/projects/{projectId}/services", reached)
	router.With(auth.RequireAuth).Get("/api/projects/{projectId}/info/", reached)
	router.With(auth.RequireAuth).Get("/api/projects/{projectId}/access/", reached)
	return router
}

// allow stores a custom policy and attaches it to the account org-wide.
func (w *pgAccountWorld) attach(effect string, actions ...string) {
	w.t.Helper()
	document := `{"version":1,"statements":[{"effect":"` + effect + `","actions":["` + strings.Join(actions, `","`) + `"],"resources":["*"]}]}`
	if effect == "allow" {
		prj := w.projects[pgOrgA].ID
		document = `{"version":1,"statements":[{"effect":"allow","actions":["` + strings.Join(actions, `","`) + `"],"resources":["project/` + prj + `","project/` + prj + `/*"]}]}`
	}
	policy, err := w.store.CreatePolicy(credgen.Unchecked(context.Background()), storage.PolicyDraft{OrgID: pgOrgA, Name: effect + "-" + actions[0], Document: []byte(document), CreatedBy: w.owner})
	if err != nil {
		w.t.Fatal(err)
	}
	err = w.store.AttachServiceAccountPolicy(credgen.Unchecked(context.Background()), storage.ServiceAccountPolicyChange{OrgID: pgOrgA, ActorID: w.owner,
		ServiceAccountID: w.accountID, Policy: storage.PolicyRef{CustomID: policy.ID}, Scope: iam.ScopeAll})
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *pgAccountWorld) get(path string) (int, string) {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+w.key.Raw)
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

func (w *pgAccountWorld) publicID(databaseKey string) string {
	var id string
	err := w.store.DB().QueryRow(`SELECT alias_id FROM database_aliases WHERE database_key = $1 AND alias_id LIKE 'db-%'`, databaseKey).Scan(&id)
	if err != nil {
		w.t.Fatal(err)
	}
	return id
}

func TestServiceAccountThroughTheRealStoreKeyGateAndDecision(t *testing.T) {
	w := newPgAccountWorld(t)
	projectA, projectB := w.projects[pgOrgA].ID, w.projects[pgOrgB].ID
	want := projectA + "|" + w.accountID
	if code, _ := w.get("/api/projects/" + projectA + "/services"); code != http.StatusNotFound {
		t.Fatalf("an account with no policy: %d, want 404", code)
	}
	w.attach("allow", "project:Get", "database:GetInfo")
	if code, body := w.get("/api/projects/" + projectA + "/services"); code != http.StatusOK || body != want {
		t.Fatalf("project spelling: %d %q", code, body)
	}
	for _, spelling := range []string{w.databases[pgOrgA], w.publicID(w.databases[pgOrgA])} {
		if code, body := w.get("/api/projects/" + spelling + "/info/"); code != http.StatusOK || !strings.HasSuffix(body, "|"+w.accountID) {
			t.Errorf("database spelling %s: %d %q", spelling, code, body)
		}
	}
	for _, other := range []string{projectB, w.databases[pgOrgB], w.publicID(w.databases[pgOrgB]), "proj-nothere"} {
		if code, _ := w.get("/api/projects/" + other + "/info/"); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", other, code)
		}
	}
	if code, _ := w.get("/api/projects/" + projectA + "/access/"); code != http.StatusForbidden {
		t.Errorf("a route no row marks: %d, want 403", code)
	}
}

func TestServiceAccountDenyAndDisableThroughTheRealStore(t *testing.T) {
	w := newPgAccountWorld(t)
	projectA := w.projects[pgOrgA].ID
	w.attach("allow", "project:Get")
	if code, _ := w.get("/api/projects/" + projectA + "/services"); code != http.StatusOK {
		t.Fatalf("before the deny: %d", code)
	}
	w.attach("deny", "project:Get")
	// The deny takes away project:Get, so the project is hidden: not found, as an id that is not there.
	if code, _ := w.get("/api/projects/" + projectA + "/services"); code != http.StatusNotFound {
		t.Fatalf("a deny beside an allow: %d, want 404", code)
	}
	if err := w.store.DisableServiceAccount(credgen.Unchecked(context.Background()), pgOrgA, w.accountID, w.owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if code, _ := w.get("/api/projects/" + projectA + "/services"); code != http.StatusUnauthorized {
		t.Fatalf("a disabled account's key: %d, want 401", code)
	}
}
