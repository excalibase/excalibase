package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
)

const appTestProject = "proj-apps1"

// errPersisted stands in for a storage failure carrying detail a caller must
// never be shown.
var errPersisted = errors.New("pq: connection refused: 10.0.0.1:5432")

// fakeAppStore is an in-memory apphost.Store. It keeps the handler tests free
// of Docker while still exercising the real routing, validation and
// serialization paths. The one-app rule is enforced here as the Postgres store
// enforces it, so the handler's conflict path is exercised for real.
type fakeAppStore struct {
	mu       sync.Mutex
	apps     map[string]apphost.App // keyed by projectID + "/" + id
	failWith error
}

func newFakeAppStore() *fakeAppStore {
	return &fakeAppStore{apps: map[string]apphost.App{}}
}

func appKey(projectID, id string) string { return projectID + "/" + id }

func (f *fakeAppStore) Create(app *apphost.App, maxApps int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWith != nil {
		return f.failWith
	}
	if err := errors.Join(app.Validate(), apphost.CheckReservedEnv(nil, app.Env)); err != nil {
		return err
	}
	held := 0
	for _, existing := range f.apps {
		if existing.ProjectID != app.ProjectID {
			continue
		}
		held++
		if existing.Name == app.Name {
			return apphost.ErrAppNameTaken
		}
	}
	if held >= maxApps {
		return apphost.AppLimitError{Limit: maxApps}
	}
	app.Version = 1
	f.apps[appKey(app.ProjectID, app.ID)] = *app
	return nil
}

func (f *fakeAppStore) Get(projectID, id string) (*apphost.App, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWith != nil {
		return nil, f.failWith
	}
	app, ok := f.apps[appKey(projectID, id)]
	if !ok {
		return nil, nil
	}
	copied := app
	return &copied, nil
}

func (f *fakeAppStore) ListOwn(projectID string) ([]*apphost.App, error) {
	all, err := f.List(projectID)
	if err != nil {
		return nil, err
	}
	own := all[:0]
	for _, app := range all {
		if app.PreviewOf == "" {
			own = append(own, app)
		}
	}
	return own, nil
}

func (f *fakeAppStore) List(projectID string) ([]*apphost.App, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWith != nil {
		return nil, f.failWith
	}
	out := []*apphost.App{}
	for _, app := range f.apps {
		if app.ProjectID == projectID {
			copied := app
			out = append(out, &copied)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (f *fakeAppStore) Update(app *apphost.App, expectedVersion int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWith != nil {
		return f.failWith
	}
	existing, ok := f.apps[appKey(app.ProjectID, app.ID)]
	if err := errors.Join(app.Validate(), apphost.CheckReservedEnv(existing.Env, app.Env)); err != nil {
		return err
	}
	if !ok {
		return apphost.ErrAppNotFound
	}
	if existing.Version != expectedVersion {
		return apphost.ErrAppVersionConflict
	}
	app.Version = existing.Version + 1
	app.Status = existing.Status
	f.apps[appKey(app.ProjectID, app.ID)] = *app
	return nil
}

func (f *fakeAppStore) Transition(string, string, []string, string) (*apphost.App, error) {
	return nil, errors.New("not used")
}

func (f *fakeAppStore) Delete(projectID, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWith != nil {
		return f.failWith
	}
	if _, ok := f.apps[appKey(projectID, id)]; !ok {
		return apphost.ErrAppNotFound
	}
	delete(f.apps, appKey(projectID, id))
	return nil
}

func (f *fakeAppStore) RecordLifecycleFailure(projectID, id string, failure *apphost.LifecycleFailure) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	app, ok := f.apps[appKey(projectID, id)]
	if !ok {
		return apphost.ErrAppNotFound
	}
	app.LifecycleFailure = failure
	f.apps[appKey(projectID, id)] = app
	return nil
}

// fakeSources is an apphost.SourceLookup over a known set of sources, so the
// handler tests exercise the real refusal path without a database.
type fakeSources struct {
	names   map[string]bool
	tier    domain.TierType
	tierErr error
	err     error
}

func newFakeSources(names ...string) *fakeSources {
	set := map[string]bool{}
	for _, n := range names {
		set[n] = true
	}
	return &fakeSources{names: set, tier: domain.Standard}
}

func (f *fakeSources) Tier(context.Context, string) (domain.TierType, error) {
	if f.tierErr != nil {
		return "", f.tierErr
	}
	return f.tier, nil
}

func (f *fakeSources) HasSource(_ string, kind apphost.SourceKind, name string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return kind == apphost.SourceDatabase && f.names[name], nil
}

// testAppLimit is FREE's default (EXC-524).
const testAppLimit = 2

type fakeAppLimits struct {
	limit int
	err   error
}

func (f fakeAppLimits) MaxApps(context.Context, string) (int, error) { return f.limit, f.err }

func setupAppRouter(t *testing.T) (chi.Router, *fakeAppStore) {
	return setupAppRouterWith(t, features.NewStatic(features.All()...))
}

func setupAppRouterWith(t *testing.T, flags features.Flags) (chi.Router, *fakeAppStore) {
	r, store, _ := setupAppRouterWithFlags(t, newFakeSources("storefront_db"), flags)
	return r, store
}

// setupAppRouterWithSources switches every dark feature on: these tests cover them.
func setupAppRouterWithSources(t *testing.T, sources *fakeSources) (chi.Router, *fakeAppStore, *fakeSources) {
	return setupAppRouterWithFlags(t, sources, features.NewStatic(features.All()...))
}

func setupAppRouterWithFlags(t *testing.T, sources *fakeSources, flags features.Flags) (chi.Router, *fakeAppStore, *fakeSources) {
	return setupAppRouterAsRole(t, sources, flags, domain.OrgRoleDeveloper)
}

// setupAppRouterAsRole mounts the app routes under a caller holding role on
// the project, the way RequireProjectAccess resolves one in production.
func setupAppRouterAsRole(t *testing.T, sources *fakeSources, flags features.Flags, role string) (chi.Router, *fakeAppStore, *fakeSources) {
	t.Helper()
	store := newFakeAppStore()
	h := NewAppHandler(store, sources, testAppRoute)
	h.SetFeatures(flags)
	h.SetAppLimits(fakeAppLimits{limit: testAppLimit})
	r := chi.NewRouter()
	r.Use(callerWithProjectRole(role))
	r.Route("/api/projects/{projectId}/apps", func(r chi.Router) { h.Routes(r) })
	return r, store, sources
}

func doAppRequest(t *testing.T, r chi.Router, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return doAppRequestWithVersion(t, r, method, path, body, 1)
}

// doAppRequestWithVersion sends a request stating the version it read, which
// every update has to do.
func doAppRequestWithVersion(t *testing.T, r chi.Router, method, path string, body any, version int) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == nil {
		req = httptest.NewRequest(method, path, nil)
	} else {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		req = httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
	}
	if method == http.MethodPatch && version > 0 {
		req.Header.Set("If-Match", strconv.Itoa(version))
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func validAppBody() map[string]any {
	return map[string]any{
		"name":            "storefront",
		"image":           "ghcr.io/acme/storefront:1.4.2",
		"port":            8080,
		"replicas":        1,
		"healthCheckPath": "/healthz",
		"env": []map[string]any{
			{"name": "MODE", "kind": "literal", "value": "production"},
		},
	}
}

func decodeApp(t *testing.T, w *httptest.ResponseRecorder) apphost.App {
	t.Helper()
	var app apphost.App
	if err := json.Unmarshal(w.Body.Bytes(), &app); err != nil {
		t.Fatalf("decode app: %v (body=%s)", err, w.Body.String())
	}
	return app
}

func createAppForTest(t *testing.T, r chi.Router) apphost.App {
	t.Helper()
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", validAppBody())
	if w.Code != http.StatusCreated {
		t.Fatalf("create: got %d, body=%s", w.Code, w.Body.String())
	}
	return decodeApp(t, w)
}

func TestAppCreateStoresTheRecord(t *testing.T) {
	r, store := setupAppRouter(t)
	app := createAppForTest(t, r)

	if app.ID == "" {
		t.Error("the server must assign the app id")
	}
	if app.ProjectID != appTestProject {
		t.Errorf("project must come from the path, got %q", app.ProjectID)
	}
	if app.Image != "ghcr.io/acme/storefront:1.4.2" {
		t.Errorf("the image must be stored exactly as given, got %q", app.Image)
	}
	if app.ResolvedDigest != "" {
		t.Error("nothing may resolve a digest at create time")
	}
	if app.Status != apphost.StatusCreated {
		t.Errorf("status: got %q want %q", app.Status, apphost.StatusCreated)
	}
	if _, ok := store.apps[appKey(appTestProject, app.ID)]; !ok {
		t.Error("the app must reach the store")
	}
}

// The project in the path is authoritative: a body naming another project
// cannot plant a record there.
func TestAppCreateIgnoresProjectInBody(t *testing.T) {
	r, _ := setupAppRouter(t)
	body := validAppBody()
	body["projectId"] = "proj_victim"
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: got %d, body=%s", w.Code, w.Body.String())
	}
	if got := decodeApp(t, w); got.ProjectID != appTestProject {
		t.Errorf("project must come from the path, got %q", got.ProjectID)
	}
}

// A caller cannot choose the status: it is derived from what was asked for.
func TestAppCreateIgnoresStatusInBody(t *testing.T) {
	r, _ := setupAppRouter(t)
	body := validAppBody()
	body["status"] = apphost.StatusRunning
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: got %d, body=%s", w.Code, w.Body.String())
	}
	if got := decodeApp(t, w); got.Status != apphost.StatusCreated {
		t.Errorf("a caller must not be able to claim a running app, got %q", got.Status)
	}
}

// Zero replicas is a legal request and records an intentionally stopped app.
func TestAppCreateWithZeroReplicasIsStopped(t *testing.T) {
	r, _ := setupAppRouter(t)
	body := validAppBody()
	body["replicas"] = 0
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: got %d, body=%s", w.Code, w.Body.String())
	}
	got := decodeApp(t, w)
	if got.Replicas != 0 || got.Status != apphost.StatusStopped {
		t.Errorf("zero replicas must record a stopped app, got replicas=%d status=%q", got.Replicas, got.Status)
	}
}

func TestAppCreateRejectsBadRequests(t *testing.T) {
	cases := map[string]func(map[string]any){
		"missing name":        func(b map[string]any) { delete(b, "name") },
		"bad name":            func(b map[string]any) { b["name"] = "Store Front" },
		"missing image":       func(b map[string]any) { delete(b, "image") },
		"untagged image":      func(b map[string]any) { b["image"] = "nginx" },
		"missing port":        func(b map[string]any) { delete(b, "port") },
		"port out of range":   func(b map[string]any) { b["port"] = 70000 },
		"missing replicas":    func(b map[string]any) { delete(b, "replicas") },
		"replicas too many":   func(b map[string]any) { b["replicas"] = 9 },
		"relative health":     func(b map[string]any) { b["healthCheckPath"] = "healthz" },
		"bad env name":        func(b map[string]any) { b["env"] = []map[string]any{{"name": "a b", "kind": "literal", "value": "x"}} },
		"env with no kind":    func(b map[string]any) { b["env"] = []map[string]any{{"name": "TOKEN", "value": "x"}} },
		"env with no payload": func(b map[string]any) { b["env"] = []map[string]any{{"name": "TOKEN", "kind": "literal"}} },
		"env with a NUL": func(b map[string]any) {
			b["env"] = []map[string]any{{"name": "TOKEN", "kind": "literal", "value": "a\x00b"}}
		},
		"env with two payloads": func(b map[string]any) {
			b["env"] = []map[string]any{{
				"name":   "TOKEN",
				"kind":   "literal",
				"value":  "literal",
				"secret": map[string]any{"path": "projects/" + appTestProject + "/apps/x/secrets", "key": "token"},
			}}
		},
		"env with mismatched kind": func(b map[string]any) {
			b["env"] = []map[string]any{{"name": "TOKEN", "kind": "secret", "value": "x"}}
		},
		"project credentials as a secret": func(b map[string]any) {
			b["env"] = []map[string]any{{
				"name":   "TOKEN",
				"kind":   "secret",
				"secret": map[string]any{"path": "projects/" + appTestProject + "/credentials/admin", "key": "password"},
			}}
		},
		"foreign secret path": func(b map[string]any) {
			b["env"] = []map[string]any{{
				"name":   "TOKEN",
				"kind":   "secret",
				"secret": map[string]any{"path": "projects/proj_other/secrets", "key": "token"},
			}}
		},
		"reference to an unknown variable": func(b map[string]any) {
			b["env"] = []map[string]any{{
				"name": "DB", "kind": "reference",
				"reference": map[string]any{"sourceKind": "database", "sourceName": "storefront_db", "variable": "PGSECRET"},
			}}
		},
		"reference to an unknown source kind": func(b map[string]any) {
			b["env"] = []map[string]any{{
				"name": "DB", "kind": "reference",
				"reference": map[string]any{"sourceKind": "cache", "sourceName": "storefront_db", "variable": "PGHOST"},
			}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			r, _ := setupAppRouter(t)
			body := validAppBody()
			mutate(body)
			w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("got %d, want 400, body=%s", w.Code, w.Body.String())
			}
		})
	}
}

// referenceBody is a create body whose only variable references a database.
func referenceBody(sourceName string) map[string]any {
	body := validAppBody()
	body["env"] = []map[string]any{{
		"name": "DATABASE_URL", "kind": "reference",
		"reference": map[string]any{
			"sourceKind": "database", "sourceName": sourceName, "variable": "DATABASE_URL",
		},
	}}
	return body
}

// A reference to a source the project has is stored as a reference: nothing is
// resolved, and no value is invented.
func TestAppCreateAcceptsAResolvableReference(t *testing.T) {
	r, _ := setupAppRouter(t)
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", referenceBody("storefront_db"))
	if w.Code != http.StatusCreated {
		t.Fatalf("create: got %d, body=%s", w.Code, w.Body.String())
	}
	got := decodeApp(t, w)
	if got.Env[0].Kind != apphost.KindReference || got.Env[0].Value != nil {
		t.Fatalf("a reference must be stored as a reference, got %+v", got.Env[0])
	}
	if got.Env[0].Reference.SourceName != "storefront_db" {
		t.Errorf("the target must be stored structurally, got %+v", got.Env[0].Reference)
	}
	resolutions := got.Resolutions()
	if len(resolutions) != 1 || resolutions[0].Scope != apphost.ScopeInternal {
		t.Errorf("the reference must resolve to the internal address, got %+v", resolutions)
	}
}

// An unresolvable reference is fatal: the app is not created, and the refusal
// names the variable and what it pointed at.
func TestAppCreateRefusesAnUnresolvableReference(t *testing.T) {
	r, store, _ := setupAppRouterWithSources(t, newFakeSources("storefront_db"))
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", referenceBody("nowhere_db"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400, body=%s", w.Code, w.Body.String())
	}
	for _, want := range []string{"DATABASE_URL", "nowhere_db"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("the refusal must name %q: %s", want, w.Body.String())
		}
	}
	if len(store.apps) != 0 {
		t.Error("nothing may be stored when a reference does not resolve")
	}
}

// A project with no database has nothing to reference, and nothing is injected
// on its behalf — an apps-only project is a normal project.
func TestAppCreateWithoutADatabaseNeedsNoReference(t *testing.T) {
	r, _, _ := setupAppRouterWithSources(t, newFakeSources())
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", validAppBody())
	if w.Code != http.StatusCreated {
		t.Fatalf("an apps-only project must be able to create an app: %d %s", w.Code, w.Body.String())
	}
	got := decodeApp(t, w)
	if len(got.Env) != 1 || got.Env[0].Name != "MODE" {
		t.Errorf("no variable may be injected automatically, got %+v", got.Env)
	}

	w = doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", referenceBody("storefront_db"))
	if w.Code != http.StatusBadRequest {
		t.Errorf("referencing a database the project lacks must be refused, got %d", w.Code)
	}
}

// An update may not introduce an unresolvable reference either.
func TestAppUpdateRefusesAnUnresolvableReference(t *testing.T) {
	r, _ := setupAppRouter(t)
	created := createAppForTest(t, r)
	w := doAppRequest(t, r, http.MethodPatch, "/api/projects/"+appTestProject+"/apps/"+created.ID+"/",
		map[string]any{"env": referenceBody("nowhere_db")["env"]})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400, body=%s", w.Code, w.Body.String())
	}
}

// A lookup that fails is an internal error, not a refusal: "the project has no
// such source" and "we could not find out" are different facts.
func TestAppCreateSourceLookupFailureIs500(t *testing.T) {
	sources := newFakeSources("storefront_db")
	sources.err = errPersisted
	r, _, _ := setupAppRouterWithSources(t, sources)
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", referenceBody("storefront_db"))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500, body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "10.0.0.1") {
		t.Errorf("the refusal must not leak storage detail: %s", w.Body.String())
	}
}

// Every cap is refused at the API boundary rather than at deploy time.
func TestAppCreateEnforcesVariableCaps(t *testing.T) {
	oversized := func(count int, value string) []map[string]any {
		out := make([]map[string]any, 0, count)
		for i := 0; i < count; i++ {
			out = append(out, map[string]any{
				"name": fmt.Sprintf("K%d", i), "kind": "literal", "value": value,
			})
		}
		return out
	}
	cases := map[string][]map[string]any{
		"too many variables": oversized(apphost.MaxEnvVars+1, "x"),
		"literal over 8KiB": {{
			"name": "BIG", "kind": "literal", "value": strings.Repeat("v", apphost.MaxLiteralValueLength+1),
		}},
		"name over 128 bytes": {{
			"name": strings.Repeat("N", apphost.MaxEnvNameLength+1), "kind": "literal", "value": "x",
		}},
		"set over 64KiB": oversized(
			apphost.MaxTotalEnvBytes/apphost.MaxLiteralValueLength+1,
			strings.Repeat("v", apphost.MaxLiteralValueLength)),
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			r, _ := setupAppRouter(t)
			body := validAppBody()
			body["env"] = env
			w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("got %d, want 400", w.Code)
			}
		})
	}
}

func TestAppCreateRejectsMalformedJSON(t *testing.T) {
	r, _ := setupAppRouter(t)
	req := httptest.NewRequest(http.MethodPost, "/api/projects/"+appTestProject+"/apps/",
		bytes.NewReader([]byte("{not json")))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", w.Code)
	}
}

// The plan's app count (EXC-524) is a conflict naming the limit, not a validation error.
func TestAppCreateBeyondThePlanIsAConflictNamingTheLimit(t *testing.T) {
	r, _ := setupAppRouter(t)
	createAppForTest(t, r)
	body := validAppBody()
	body["name"] = "second"
	if w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body); w.Code != http.StatusCreated {
		t.Fatalf("second app: got %d, body=%s", w.Code, w.Body.String())
	}
	body["name"] = "third"
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "2 apps") {
		t.Fatalf("got %d, want 409 naming the limit of 2, body=%s", w.Code, w.Body.String())
	}
}

// No fallback: an app limit that cannot be read refuses the create.
func TestAppCreateRefusesWhenThePlanLimitCannotBeRead(t *testing.T) {
	store := newFakeAppStore()
	for name, limits := range map[string]apphost.AppLimits{
		"unwired":    nil,
		"unreadable": fakeAppLimits{err: errors.New("tier store down")},
	} {
		h := NewAppHandler(store, newFakeSources("storefront_db"), testAppRoute)
		h.SetAppLimits(limits)
		r := chi.NewRouter()
		r.Route("/api/projects/{projectId}/apps", func(r chi.Router) { h.Routes(r) })
		w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", validAppBody())
		if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "tier store down") {
			t.Errorf("%s: got %d %s, want 500 without detail", name, w.Code, w.Body.String())
		}
		if len(store.apps) != 0 {
			t.Errorf("%s: an app was stored without a limit", name)
		}
	}
}

func TestAppGetAndList(t *testing.T) {
	r, _ := setupAppRouter(t)
	created := createAppForTest(t, r)

	w := doAppRequest(t, r, http.MethodGet, "/api/projects/"+appTestProject+"/apps/"+created.ID+"/", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("get: got %d, body=%s", w.Code, w.Body.String())
	}
	if got := decodeApp(t, w); got.ID != created.ID {
		t.Errorf("get returned the wrong app: %q", got.ID)
	}

	w = doAppRequest(t, r, http.MethodGet, "/api/projects/"+appTestProject+"/apps/", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list: got %d", w.Code)
	}
	var list []apphost.App
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v (body=%s)", err, w.Body.String())
	}
	if len(list) != 1 || list[0].ID != created.ID {
		t.Errorf("list must hold the created app, got %+v", list)
	}
}

// A preview app is the platform's, not one the project made: the list leaves it out.
func TestAppListLeavesOutPreviewApps(t *testing.T) {
	r, store := setupAppRouter(t)
	created := createAppForTest(t, r)
	store.apps[appTestProject+"/pv-1"] = apphost.App{ID: "pv-1", ProjectID: appTestProject, Name: "pv-abcdefghijklmnopqrstuvwxyz", PreviewOf: created.ID}
	w := doAppRequest(t, r, http.MethodGet, "/api/projects/"+appTestProject+"/apps/", nil)
	var list []apphost.App
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list) != 1 || list[0].ID != created.ID {
		t.Errorf("list = %+v, want only the app a person made", list)
	}
}

// A project with no app lists an empty array, never null: a client must not
// have to tell "no apps" from "the field is missing".
func TestAppListEmptyIsAnArray(t *testing.T) {
	r, _ := setupAppRouter(t)
	w := doAppRequest(t, r, http.MethodGet, "/api/projects/proj_empty/apps/", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
	if body := w.Body.String(); body != "[]\n" {
		t.Errorf("empty list must serialise as [], got %q", body)
	}
}

func TestAppGetMissingIs404(t *testing.T) {
	r, _ := setupAppRouter(t)
	w := doAppRequest(t, r, http.MethodGet, "/api/projects/"+appTestProject+"/apps/app_absent/", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", w.Code)
	}
}

// An app is only reachable through the project that owns it.
func TestAppIsScopedToItsProject(t *testing.T) {
	r, _ := setupAppRouter(t)
	created := createAppForTest(t, r)
	for _, method := range []string{http.MethodGet, http.MethodPatch} {
		w := doAppRequest(t, r, method, "/api/projects/proj_intruder/apps/"+created.ID+"/", nil)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s through another project must be 404, got %d", method, w.Code)
		}
	}
}

// Update is partial: an omitted field keeps its stored value.
func TestAppUpdateAppliesOnlyWhatWasSent(t *testing.T) {
	r, _ := setupAppRouter(t)
	created := createAppForTest(t, r)

	w := doAppRequest(t, r, http.MethodPatch, "/api/projects/"+appTestProject+"/apps/"+created.ID+"/",
		map[string]any{"image": "ghcr.io/acme/storefront:1.5.0"})
	if w.Code != http.StatusOK {
		t.Fatalf("update: got %d, body=%s", w.Code, w.Body.String())
	}
	got := decodeApp(t, w)
	if got.Image != "ghcr.io/acme/storefront:1.5.0" {
		t.Errorf("image was not applied, got %q", got.Image)
	}
	if got.Port != created.Port || got.Tier != created.Tier || got.HealthCheckPath != created.HealthCheckPath {
		t.Errorf("omitted fields must keep their stored values, got %+v", got)
	}
	if len(got.Env) != 1 || got.Env[0].Name != "MODE" {
		t.Errorf("an omitted env set must be untouched, got %+v", got.Env)
	}
}

// Sending env replaces the set outright: an emptied value survives and a
// removed key disappears.
func TestAppUpdateReplacesTheEnvSet(t *testing.T) {
	r, _ := setupAppRouter(t)
	created := createAppForTest(t, r)

	w := doAppRequest(t, r, http.MethodPatch, "/api/projects/"+appTestProject+"/apps/"+created.ID+"/",
		map[string]any{"env": []map[string]any{{"name": "MODE", "kind": "literal", "value": ""}}})
	if w.Code != http.StatusOK {
		t.Fatalf("update: got %d, body=%s", w.Code, w.Body.String())
	}
	got := decodeApp(t, w)
	if len(got.Env) != 1 {
		t.Fatalf("env must hold exactly the sent set, got %+v", got.Env)
	}
	if got.Env[0].Value == nil || *got.Env[0].Value != "" {
		t.Errorf("an emptied value must survive as empty, got %v", got.Env[0].Value)
	}

	w = doAppRequestWithVersion(t, r, http.MethodPatch, "/api/projects/"+appTestProject+"/apps/"+created.ID+"/",
		map[string]any{"env": []map[string]any{}}, created.Version+1)
	if w.Code != http.StatusOK {
		t.Fatalf("update: got %d, body=%s", w.Code, w.Body.String())
	}
	if got := decodeApp(t, w); len(got.Env) != 0 {
		t.Errorf("an emptied env set must clear every key, got %+v", got.Env)
	}
}

// Swapping a literal value for a secret reference must not leave the literal
// behind: the two are mutually exclusive.
func TestAppUpdateSwapsAValueForASecret(t *testing.T) {
	r, store := setupAppRouter(t)
	created := createAppForTest(t, r)
	own := apphost.AppSecretRef(appTestProject, created.ID, "MODE")

	w := doAppRequest(t, r, http.MethodPatch, "/api/projects/"+appTestProject+"/apps/"+created.ID+"/",
		map[string]any{"env": []map[string]any{{
			"name":   "MODE",
			"kind":   "secret",
			"secret": map[string]any{"path": own.Path, "key": own.Key},
		}}})
	if w.Code != http.StatusOK {
		t.Fatalf("update: got %d, body=%s", w.Code, w.Body.String())
	}
	got := decodeApp(t, w)
	if got.Env[0].Value != nil {
		t.Errorf("the literal value must be gone, got %q", *got.Env[0].Value)
	}
	stored, _ := store.Get(appTestProject, created.ID)
	if ref := stored.Env[0].Secret; ref == nil || *ref != own {
		t.Errorf("the secret reference must be applied, got %+v", ref)
	}
}

// An edit may keep a secret the platform stored, never point one elsewhere.
func TestAppUpdateRefusesASecretPathTheCallerChose(t *testing.T) {
	r, _ := setupAppRouter(t)
	created := createAppForTest(t, r)

	w := doAppRequest(t, r, http.MethodPatch, "/api/projects/"+appTestProject+"/apps/"+created.ID+"/",
		map[string]any{"env": []map[string]any{{
			"name":   "MODE",
			"kind":   "secret",
			"secret": map[string]any{"path": "projects/" + appTestProject + "/credentials/admin", "key": "password"},
		}}})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("update: got %d, want 400: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "secrets endpoint") {
		t.Errorf("the refusal must say how to set a secret: %s", w.Body.String())
	}
}

// An edit changes what the next deploy runs, not what is running: the status
// a deploy observed survives it, and nothing is claimed stopped or running.
func TestAppUpdateReplicasLeavesTheObservedStatus(t *testing.T) {
	r, store := setupAppRouter(t)
	created := createAppForTest(t, r)
	path := "/api/projects/" + appTestProject + "/apps/" + created.ID + "/"

	w := doAppRequest(t, r, http.MethodPatch, path, map[string]any{"replicas": 0})
	if w.Code != http.StatusOK {
		t.Fatalf("update: got %d, body=%s", w.Code, w.Body.String())
	}
	if got := decodeApp(t, w); got.Status != apphost.StatusCreated {
		t.Errorf("an undeployed edit must not claim the app stopped, got %q", got.Status)
	}

	store.mu.Lock()
	running := store.apps[appKey(appTestProject, created.ID)]
	running.Status = apphost.StatusRunning
	store.apps[appKey(appTestProject, created.ID)] = running
	store.mu.Unlock()

	w = doAppRequestWithVersion(t, r, http.MethodPatch, path, map[string]any{"replicas": 2}, created.Version+1)
	if w.Code != http.StatusOK {
		t.Fatalf("update: got %d, body=%s", w.Code, w.Body.String())
	}
	if got := decodeApp(t, w); got.Status != apphost.StatusRunning {
		t.Errorf("an edit must keep the status the last deploy observed, got %q", got.Status)
	}
}

func TestAppUpdateRejectsBadValues(t *testing.T) {
	cases := []map[string]any{
		{"image": "nginx"},
		{"port": 0},
		{"replicas": 4},
		{"name": "Bad Name"},
		{"healthCheckPath": "healthz"},
		{"env": []map[string]any{{"name": "TOKEN", "kind": "literal"}}},
	}
	for _, body := range cases {
		r, _ := setupAppRouter(t)
		created := createAppForTest(t, r)
		w := doAppRequest(t, r, http.MethodPatch,
			"/api/projects/"+appTestProject+"/apps/"+created.ID+"/", body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%v: got %d, want 400, body=%s", body, w.Code, w.Body.String())
		}
	}
}

func TestAppUpdateMissingIs404(t *testing.T) {
	r, _ := setupAppRouter(t)
	w := doAppRequest(t, r, http.MethodPatch, "/api/projects/"+appTestProject+"/apps/app_absent/",
		map[string]any{"replicas": 2})
	if w.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404, body=%s", w.Code, w.Body.String())
	}
}

func TestAppRoutesRejectInvalidPathIDs(t *testing.T) {
	r, _ := setupAppRouter(t)
	w := doAppRequest(t, r, http.MethodGet, "/api/projects/"+appTestProject+"/apps/not%20an%20id/", nil)
	if w.Code != http.StatusBadRequest {
		t.Errorf("an invalid app id must be 400, got %d", w.Code)
	}
}

// A store failure is a 500 that says nothing about the platform's internals.
func TestAppStoreFailureIs500(t *testing.T) {
	r, store := setupAppRouter(t)
	store.failWith = errPersisted
	w := doAppRequest(t, r, http.MethodGet, "/api/projects/"+appTestProject+"/apps/", nil)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500", w.Code)
	}
}

// The only source a project exposes is its own provisioned database, named by
// the database name the platform recorded. A project whose database does not
// exist yet, or is on its way out, exposes nothing — which is what makes a
// reference to it fatal instead of empty.
func TestProjectSourceLookup(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Items["proj_live"] = &domain.DatabaseInstance{
		ProjectID: "proj_live", DatabaseName: "storefront_db", Status: "ACTIVE",
	}
	instances.Items["proj_unnamed"] = &domain.DatabaseInstance{
		ProjectID: "proj_unnamed", Status: domain.StatusProvisioning,
	}
	instances.Items["proj_going"] = &domain.DatabaseInstance{
		ProjectID: "proj_going", DatabaseName: "storefront_db", Status: string(domain.StatusDeleting),
	}
	lookup := NewProjectSourceLookup(instances, nil)

	cases := []struct {
		name      string
		projectID string
		kind      apphost.SourceKind
		source    string
		want      bool
	}{
		{"the project's database", "proj_live", apphost.SourceDatabase, "storefront_db", true},
		{"another name", "proj_live", apphost.SourceDatabase, "nowhere_db", false},
		{"another kind", "proj_live", "cache", "storefront_db", false},
		{"no database yet", "proj_unnamed", apphost.SourceDatabase, "storefront_db", false},
		{"a database being torn down", "proj_going", apphost.SourceDatabase, "storefront_db", false},
		{"a project with no row at all", "proj_appsonly", apphost.SourceDatabase, "storefront_db", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := lookup.HasSource(tc.projectID, tc.kind, tc.source)
			if err != nil {
				t.Fatalf("HasSource: %v", err)
			}
			if got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// A lookup that cannot read the project reports the failure rather than
// answering "no source", which would turn an outage into a refusal.
func TestProjectSourceLookupPropagatesFailure(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Err = errPersisted
	if _, err := NewProjectSourceLookup(instances, nil).
		HasSource("proj_live", apphost.SourceDatabase, "storefront_db"); err == nil {
		t.Fatal("a failed read must be reported, not read as an absent source")
	}
}

// The tier is the project's, never the caller's: a developer on a free
// project cannot ask for an enterprise envelope by naming one in the body.
func TestAppCreateTakesTheTierFromTheProject(t *testing.T) {
	sources := newFakeSources("storefront_db")
	sources.tier = domain.Free
	r, _, _ := setupAppRouterWithSources(t, sources)

	body := validAppBody()
	body["tier"] = string(domain.Enterprise)
	body["replicas"] = 1
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: got %d, body=%s", w.Code, w.Body.String())
	}
	if got := decodeApp(t, w); got.Tier != domain.Free {
		t.Errorf("the tier must come from the project, got %q", got.Tier)
	}
}

// Nor may an update move the app onto another tier.
func TestAppUpdateKeepsTheProjectTier(t *testing.T) {
	sources := newFakeSources("storefront_db")
	sources.tier = domain.Free
	r, _, _ := setupAppRouterWithSources(t, sources)
	created := createAppForTest(t, r)

	w := doAppRequestWithVersion(t, r, http.MethodPatch,
		"/api/projects/"+appTestProject+"/apps/"+created.ID+"/",
		map[string]any{"tier": string(domain.Enterprise)}, created.Version)
	if w.Code != http.StatusOK {
		t.Fatalf("update: got %d, body=%s", w.Code, w.Body.String())
	}
	if got := decodeApp(t, w); got.Tier != domain.Free {
		t.Errorf("the tier must stay the project's, got %q", got.Tier)
	}
}

// A project whose tier cannot be read is an internal error, not a guess at the
// smallest envelope.
func TestAppCreateRefusesWhenTheTierCannotBeRead(t *testing.T) {
	sources := newFakeSources("storefront_db")
	sources.tierErr = errPersisted
	r, _, _ := setupAppRouterWithSources(t, sources)
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", validAppBody())
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500, body=%s", w.Code, w.Body.String())
	}
}

// The body is bounded before it is decoded: an oversized request is refused
// rather than allocated.
func TestAppCreateRefusesAnOversizedBody(t *testing.T) {
	r, store := setupAppRouter(t)
	body := validAppBody()
	body["healthCheckPath"] = "/" + strings.Repeat("p", maxAppBodyBytes+1)
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", w.Code)
	}
	if len(store.apps) != 0 {
		t.Error("nothing may be stored from an oversized body")
	}
}

// An update states the version it read. Without one the server cannot tell an
// informed write from one about to overwrite a change it never saw.
func TestAppUpdateRequiresTheVersionItRead(t *testing.T) {
	r, _ := setupAppRouter(t)
	created := createAppForTest(t, r)
	path := "/api/projects/" + appTestProject + "/apps/" + created.ID + "/"

	w := doAppRequestWithVersion(t, r, http.MethodPatch, path, map[string]any{"replicas": 2}, 0)
	if w.Code != http.StatusPreconditionRequired {
		t.Fatalf("a patch with no version must be refused, got %d %s", w.Code, w.Body.String())
	}

	w = doAppRequestWithVersion(t, r, http.MethodPatch, path, map[string]any{"replicas": 2}, created.Version+7)
	if w.Code != http.StatusPreconditionFailed {
		t.Fatalf("a stale version must be refused, got %d %s", w.Code, w.Body.String())
	}

	w = doAppRequestWithVersion(t, r, http.MethodPatch, path, map[string]any{"replicas": 2}, created.Version)
	if w.Code != http.StatusOK {
		t.Fatalf("the version that was read must be accepted, got %d %s", w.Code, w.Body.String())
	}
	if got := decodeApp(t, w); got.Version != created.Version+1 {
		t.Errorf("version must advance, got %d", got.Version)
	}
	if etag := w.Header().Get("ETag"); etag != strconv.Itoa(created.Version+1) {
		t.Errorf("the response must carry the new version as its ETag, got %q", etag)
	}
}

// A read hands back the version to send with the next write.
func TestAppGetCarriesItsVersionAsAnETag(t *testing.T) {
	r, _ := setupAppRouter(t)
	created := createAppForTest(t, r)
	w := doAppRequest(t, r, http.MethodGet, "/api/projects/"+appTestProject+"/apps/"+created.ID+"/", nil)
	if got := w.Header().Get("ETag"); got != strconv.Itoa(created.Version) {
		t.Errorf("ETag: got %q want %q", got, strconv.Itoa(created.Version))
	}
}

var testAppRoute = apphost.Route{Domain: "apps.example.com", TLS: true}

const wantAppURL = "https://storefront-apps1.apps.example.com"

func decodeURL(t *testing.T, body []byte) string {
	t.Helper()
	var withURL struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &withURL); err != nil {
		t.Fatalf("decode url: %v (body=%s)", err, body)
	}
	return withURL.URL
}

func TestAppResponsesCarryTheURL(t *testing.T) {
	r, _ := setupAppRouter(t)
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", validAppBody())
	if got := decodeURL(t, w.Body.Bytes()); got != wantAppURL {
		t.Errorf("create url = %q, want %q", got, wantAppURL)
	}
	created := decodeApp(t, w)
	path := "/api/projects/" + appTestProject + "/apps/" + created.ID + "/"

	if got := decodeURL(t, doAppRequest(t, r, http.MethodGet, path, nil).Body.Bytes()); got != wantAppURL {
		t.Errorf("get url = %q, want %q", got, wantAppURL)
	}
	updated := doAppRequest(t, r, http.MethodPatch, path, map[string]any{"name": "shop"})
	if got := decodeURL(t, updated.Body.Bytes()); got != "https://shop-apps1.apps.example.com" {
		t.Errorf("a renamed app's url = %q", got)
	}
	var list []struct {
		URL string `json:"url"`
	}
	listed := doAppRequest(t, r, http.MethodGet, "/api/projects/"+appTestProject+"/apps/", nil)
	if err := json.Unmarshal(listed.Body.Bytes(), &list); err != nil || len(list) != 1 || list[0].URL != "https://shop-apps1.apps.example.com" {
		t.Errorf("list must carry the url, got %s (%v)", listed.Body.String(), err)
	}
}

// An app that cannot be given a hostname shows none; its deploy is what reports why.
func TestAppResponseOmitsAnUnroutableURL(t *testing.T) {
	store := newFakeAppStore()
	h := NewAppHandler(store, newFakeSources("storefront_db"), apphost.Route{})
	h.SetAppLimits(fakeAppLimits{limit: testAppLimit})
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/apps", func(r chi.Router) { h.Routes(r) })
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", validAppBody())
	if w.Code != http.StatusCreated {
		t.Fatalf("create: got %d, body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"url"`) {
		t.Errorf("no route configured, so no url: %s", w.Body.String())
	}
}

func TestAppUpdate_RefusedWhileDeleting(t *testing.T) {
	store := newFakeAppStore()
	seedSecretApp(t, store)
	h := NewAppHandler(busyAppStore{store}, newFakeSources("storefront_db"), testAppRoute)
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/apps", func(r chi.Router) { h.Routes(r) })
	w := doAppRequest(t, r, http.MethodPatch, "/api/projects/"+appTestProject+"/apps/"+secretTestApp+"/",
		map[string]any{"replicas": 1})
	if w.Code != http.StatusConflict {
		t.Fatalf("got %d, want 409, body=%s", w.Code, w.Body.String())
	}
}

type stubPlans struct {
	tier domain.TierType
	err  error
}

func (s stubPlans) ProjectPlanTier(context.Context, string) (domain.TierType, error) {
	return s.tier, s.err
}

// The size is the organisation's plan as it is now, never the project row's copy of an older one.
func TestProjectSourceLookupTierIsTheOrganisationsPlan(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Items["p1"] = &domain.DatabaseInstance{ProjectID: "p1", Tier: domain.Enterprise}
	tier, err := NewProjectSourceLookup(instances, stubPlans{tier: domain.Free}).Tier(context.Background(), "p1")
	if err != nil || tier != domain.Free {
		t.Fatalf("Tier = %s, %v", tier, err)
	}
	if _, err := NewProjectSourceLookup(instances, stubPlans{err: errPersisted}).Tier(context.Background(), "p1"); err == nil {
		t.Fatal("an unreadable plan must refuse")
	}
	if _, err := NewProjectSourceLookup(instances, nil).Tier(context.Background(), "p1"); err == nil {
		t.Fatal("no plan source must refuse, not fall back to the project row")
	}
}

// After a downgrade the project keeps every app it has; only new ones are refused.
func TestAppCreateAfterADowngradeKeepsTheAppsAndRefusesNewOnes(t *testing.T) {
	store := newFakeAppStore()
	limits := &downgradableLimits{limit: 5}
	h := NewAppHandler(store, newFakeSources("storefront_db"), testAppRoute)
	h.SetAppLimits(limits)
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/apps", func(r chi.Router) { h.Routes(r) })
	for _, name := range []string{"one", "two", "three"} {
		body := validAppBody()
		body["name"] = name
		if w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body); w.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	limits.limit = 2
	body := validAppBody()
	body["name"] = "four"
	if w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body); w.Code != http.StatusConflict {
		t.Fatalf("a create above the new plan: %d, want 409", w.Code)
	}
	w := doAppRequest(t, r, http.MethodGet, "/api/projects/"+appTestProject+"/apps/", nil)
	if w.Code != http.StatusOK || strings.Count(w.Body.String(), `"projectId"`) != 3 {
		t.Fatalf("the three existing apps must remain: %s", w.Body)
	}
}

type downgradableLimits struct{ limit int }

func (d *downgradableLimits) MaxApps(context.Context, string) (int, error) { return d.limit, nil }
