//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/iam/shadow"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// pgWorld is the real router over a real platform database. Everything a test is about is made
// through the handlers and the store; the shadow check reads the same database the routes do.
type pgWorld struct {
	t       *testing.T
	store   *postgres.Store
	router  http.Handler
	check   *shadow.Shadow
	sink    *shadowSink
	keys    *switchedFlags
	enforce *switchedEnforce
	persons map[string]*pgPerson
}

// switchedEnforce turns FEATURE_IAMENFORCE on and off between requests.
type switchedEnforce struct{ on atomic.Bool }

func (s *switchedEnforce) Enabled(_ context.Context, feature features.Feature) bool {
	return feature == features.IAMEnforce && s.on.Load()
}

type pgPerson struct {
	name, id, email, session string
}

// switchedFlags turns access keys on and off between requests.
type switchedFlags struct {
	on   atomic.Bool
	rest features.Static
}

func (s *switchedFlags) Enabled(ctx context.Context, feature features.Feature) bool {
	if feature == features.AccessKeys {
		return s.on.Load()
	}
	return s.rest.Enabled(ctx, feature)
}

// pgSource is what the shadow reads: the store itself.
func newPGWorld(t *testing.T) *pgWorld {
	t.Helper()
	silenceRecovererStacks(t)
	store := pgstore.New(t)
	world := &pgWorld{t: t, store: store, sink: &shadowSink{}, persons: map[string]*pgPerson{}, enforce: &switchedEnforce{},
		keys: &switchedFlags{rest: features.NewStatic(features.All()...)}}
	world.check = shadow.New(shadow.Options{Flags: features.NewStatic(features.IAMShadow), Directory: store, Grants: store, Observe: world.sink.add})
	t.Cleanup(world.check.Close)
	deps := world.deps()
	world.router = buildRouter(config.AppConfig{DeploymentMode: "cloud", AppHostingEnabled: true}, store, store, deps)
	return world
}

func (w *pgWorld) deps() *handlerDeps {
	instances := fakestore.NewInstances()
	deps := policyDeps(w.t, instances, &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}, edgefn.NewFunctionStore(w.t.TempDir()))
	store := w.store
	provSvc := newProvisioningService(store, provisioner.NewFactory(), k8s.NewMockClient())
	provSvc.SetSelfHostedMode(true)
	provSvc.SetOrgStore(store)
	deps.provHandler = handler.NewProvisioningHandler(provSvc, store)
	deps.orgHandler = newOrgHandler(1, store, store, nil, nil)
	deps.containerFinder = store
	deps.containerProjects = buildContainerProjects(store, provSvc)
	deps.orgGuard = newOrgGuard(1, store, store)
	deps.authHandler = handler.NewAuthHandler(store, store)
	deps.authHandler.SetOrgStore(store)
	deps.authHandler.SetInstanceStore(store)
	wireAccessKeys(deps.authHandler, store, w.keys)
	deps.features = w.keys
	deps.iamShadow = w.check
	deps.iamEnforce = enforce.New(enforce.Options{Flags: w.enforce, Directory: store, Grants: store})
	return deps
}

// call sends one request and waits for the shadow check of it; the check's results are kept.
func (w *pgWorld) call(token, method, path, body string) (int, string) {
	w.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	w.router.ServeHTTP(recorder, req)
	w.check.Idle()
	return recorder.Code, recorder.Body.String()
}

// setup is a request that must work; its shadow results are dropped.
func (w *pgWorld) setup(token, method, path, body string, want int) map[string]any {
	w.t.Helper()
	code, answer := w.call(token, method, path, body)
	w.sink.take()
	if code != want {
		w.t.Fatalf("%s %s: %d %s, want %d", method, path, code, answer, want)
	}
	parsed := map[string]any{}
	_ = json.Unmarshal([]byte(answer), &parsed)
	return parsed
}

func asString(value any) string {
	text, _ := value.(string)
	return text
}

// signUp makes a person with a verified address in the store and signs them in through the login route.
func (w *pgWorld) signUp(name string) *pgPerson {
	w.t.Helper()
	password := testutil.FixturePassword(name)
	hash, err := auth.HashPassword(password)
	if err != nil {
		w.t.Fatal(err)
	}
	verified := time.Now()
	user := &domain.User{ID: auth.GenerateID(), Username: name, Email: name + "@shadow.example.test", PasswordHash: hash,
		Role: "user", Active: true, Kind: domain.UserKindHuman, EmailVerifiedAt: &verified, CreatedAt: &verified}
	if err := w.store.CreateUser(context.Background(), user); err != nil {
		w.t.Fatal(err)
	}
	person := &pgPerson{name: name, id: user.ID, email: user.Email, session: w.login(name, password)}
	if person.session == "" {
		w.t.Fatalf("login of %s set no session", name)
	}
	w.persons[name] = person
	return person
}

func jsonOf(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func (w *pgWorld) createOrg(owner *pgPerson, slug string) string {
	w.t.Helper()
	created := w.setup(owner.session, http.MethodPost, "/api/orgs/", jsonOf(map[string]string{"name": slug, "slug": slug}), http.StatusCreated)
	return asString(created["id"])
}

// join invites the person at the role and has them accept, as the two routes do for a real person.
func (w *pgWorld) join(org string, inviter, person *pgPerson, role string) {
	w.t.Helper()
	invited := w.setup(inviter.session, http.MethodPost, "/api/orgs/"+org+"/members/",
		jsonOf(map[string]string{"email": person.email, "role": role}), http.StatusCreated)
	link, err := url.Parse(asString(invited["inviteLink"]))
	if err != nil {
		w.t.Fatal(err)
	}
	w.setup(person.session, http.MethodPost, "/api/orgs/invites/accept", jsonOf(map[string]string{"token": link.Query().Get("invite")}), http.StatusOK)
}

func (w *pgWorld) setRole(org string, actor, person *pgPerson, role string) {
	w.t.Helper()
	w.setup(actor.session, http.MethodPatch, "/api/orgs/"+org+"/members/"+person.id, jsonOf(map[string]string{"role": role}), http.StatusOK)
}

func (w *pgWorld) remove(org string, actor, person *pgPerson) {
	w.t.Helper()
	w.setup(actor.session, http.MethodDelete, "/api/orgs/"+org+"/members/"+person.id, "", http.StatusOK)
}

// project makes a project through the API and puts one database in it.
type pgProject struct {
	container, alias, key string
}

func (w *pgWorld) project(owner *pgPerson, org, name string) pgProject {
	w.t.Helper()
	created := w.setup(owner.session, http.MethodPost, "/api/projects", jsonOf(map[string]string{"orgId": org, "name": name}), http.StatusCreated)
	project := pgProject{container: asString(created["id"]), key: "proj-" + name}
	port := 5432
	inst := &domain.DatabaseInstance{ProjectID: project.key, ProjectName: name, OrgID: org, OwnerID: owner.id, DBType: domain.PostgreSQL,
		Tier: domain.Free, Namespace: org + "-" + project.key, DeploymentMode: domain.ModeK8s, Host: project.key + "-rw.svc",
		Port: &port, DatabaseName: "appdb", Username: "app", Password: testutil.FixturePassword(name), Status: "ACTIVE"}
	err := w.store.WithV2Writer(context.Background(), func(writer storage.ProjectWriter) error {
		_, err := writer.InsertContainerDatabase(context.Background(), inst, project.container, false)
		return err
	})
	if err != nil {
		w.t.Fatal(err)
	}
	if err := w.store.DB().QueryRow(`SELECT alias_id FROM database_aliases WHERE database_key = $1 AND alias_id <> $1`, project.key).Scan(&project.alias); err != nil {
		w.t.Fatalf("alias of %s: %v", project.key, err)
	}
	return project
}

// token mints a credential for the person through the token route; keys says whether it is an access key.
func (w *pgWorld) token(person *pgPerson, body map[string]any, accessKey bool) string {
	w.t.Helper()
	w.keys.on.Store(accessKey)
	defer w.keys.on.Store(false)
	body["name"] = "shadow-" + person.name
	body["expiresIn"] = "30d"
	made := w.setup(person.session, http.MethodPost, "/api/auth/tokens", jsonOf(body), http.StatusCreated)
	return asString(made["token"])
}

// login signs in through the real route and returns the session the cookie carries.
func (w *pgWorld) login(name, password string) string {
	w.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(jsonOf(map[string]string{"username": name, "password": password})))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	w.router.ServeHTTP(recorder, req)
	w.check.Idle()
	w.sink.take()
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Value != "" {
			return cookie.Value
		}
	}
	return ""
}
