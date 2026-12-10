package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
)

func appPreviewRouter(service *sitebuilds.Service, flagOn bool, audit auditWriter) http.Handler {
	h := NewAppGitHandler(service)
	h.SetAuditLog(audit)
	gate := func(name string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Rung") != name && r.Header.Get("X-Rung") != "admin" {
					http.Error(w, "gate "+name, http.StatusForbidden)
					return
				}
				next.ServeHTTP(w, r)
			})
		}
	}
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/apps/{appId}", func(r chi.Router) {
		h.PreviewRoutes(r, gate("developer"), gate("admin"), darkGate(flagOn))
	})
	return r
}

func appPreviewRequest(method, path, rung, body string) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("X-Rung", rung)
	return request
}

var appPreviewRoutes = []struct{ method, path string }{
	{"GET", "/api/projects/p1/apps/a1/previews"}, {"PUT", "/api/projects/p1/apps/a1/previews/mode"},
	{"PUT", "/api/projects/p1/apps/a1/previews/access"}, {"PUT", "/api/projects/p1/apps/a1/previews/variables"},
	{"PUT", "/api/projects/p1/apps/a1/previews/database"},
	{"DELETE", "/api/projects/p1/apps/a1/previews/pv1"},
}

// With the apppreviews flag off every preview route answers as if it were never mounted.
func TestAppPreviews_FlagOffIsNotFound(t *testing.T) {
	router := appPreviewRouter(sitebuilds.NewService(nil, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn}), false, nil)
	for _, route := range appPreviewRoutes {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, appPreviewRequest(route.method, route.path, "admin", "{}"))
		if recorder.Code != http.StatusNotFound || recorder.Body.String() != "404 page not found\n" {
			t.Errorf("%s %s = %d %q, want unmounted", route.method, route.path, recorder.Code, recorder.Body.String())
		}
	}
}

func TestAppPreviews_ModeNeedsDeveloperAndAccessNeedsAdmin(t *testing.T) {
	router := appPreviewRouter(sitebuilds.NewService(nil, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn}), true, nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", "/api/projects/p1/apps/a1/previews/access", "developer", "{}"))
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "gate admin") {
		t.Fatalf("developer on access = %d %s", recorder.Code, recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", "/api/projects/p1/apps/a1/previews/mode", "viewer", "{}"))
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "gate developer") {
		t.Fatalf("viewer on mode = %d %s", recorder.Code, recorder.Body.String())
	}
}

// Git builds of apps not wired here say why, as the git routes do.
func TestAppPreviews_SayWhyWithoutAppBuilds(t *testing.T) {
	router := appPreviewRouter(sitebuilds.NewService(nil, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn}), true, nil)
	for _, route := range appPreviewRoutes {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, appPreviewRequest(route.method, route.path, "admin", `{"mode":"off","enabled":true}`))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d, want 503", route.method, route.path, recorder.Code)
		}
	}
}

func TestAppPreviews_PreviewsOffAnswersNotFound(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeAppGitError(recorder, sitebuilds.ErrAppPreviewsOff)
	if recorder.Code != http.StatusNotFound {
		t.Errorf("= %d, want 404", recorder.Code)
	}
}

// The opt-ins widen what a preview reaches, so each change is recorded.
func TestAppPreviews_AccessIsAudited(t *testing.T) {
	audit := &recordedAudit{}
	h := NewAppGitHandler(nil)
	h.SetAuditLog(audit)
	request := httptest.NewRequest("PUT", "/api/projects/p1/apps/a1/previews/access", nil)
	routeContext := chi.NewRouteContext()
	routeContext.URLParams.Add("projectId", "p1")
	request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
	h.auditPreviewAccess(request, "a1", sitebuilds.PreviewAccess{PublicLinks: true})
	if len(audit.entries) != 1 || audit.entries[0].Action != "app_preview.access.update" || audit.entries[0].ResourceID != "a1" ||
		audit.entries[0].ProjectID != "p1" || !strings.Contains(audit.entries[0].Details, "publicLinks") {
		t.Errorf("audit = %+v", audit.entries)
	}
}

// previewStore is the one connection the settings routes read and write.
type previewStore struct {
	sitebuilds.Store
	connection *sitebuilds.AppConnection
}

func (s *previewStore) GetAppConnection(context.Context, string, string) (*sitebuilds.AppConnection, error) {
	return s.connection, nil
}

func (s *previewStore) SaveAppPreviewVariables(_ context.Context, _, _ string, variables []apphost.PreviewVariable) error {
	s.connection.Previews.Variables = variables
	return nil
}

func (s *previewStore) SaveAppPreviewAccess(_ context.Context, _, _ string, access sitebuilds.PreviewAccess) error {
	s.connection.Previews.PreviewAccess = access
	return nil
}

func (s *previewStore) SaveAppPreviewDatabase(_ context.Context, _, _ string, read bool) error {
	s.connection.Previews.DatabaseRead = read
	return nil
}

type previewApps struct{}

func (previewApps) Get(projectID, id string) (*apphost.App, error) {
	return &apphost.App{ID: id, ProjectID: projectID, Name: id}, nil
}

// Changing the opt-ins through the route leaves an audit entry, and a refused change leaves none.
func TestAppPreviews_AccessRouteWritesTheAuditEntry(t *testing.T) {
	store := &previewStore{connection: &sitebuilds.AppConnection{}}
	service := sitebuilds.NewService(store, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn})
	service.EnableApps(sitebuilds.AppSupport{Apps: previewApps{}, Flags: features.NewStatic(features.AppGitBuilds, features.AppPreviews)})
	audit := &recordedAudit{}
	router := appPreviewRouter(service, true, audit)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", "/api/projects/p1/apps/a1/previews/access", "admin", `{"publicLinks":true}`))
	if recorder.Code != http.StatusOK || len(audit.entries) != 1 || audit.entries[0].Action != "app_preview.access.update" {
		t.Fatalf("status %d, audit %+v, body %s", recorder.Code, audit.entries, recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", "/api/projects/p1/apps/a1/previews/access", "admin", `{"forks":true}`))
	if recorder.Code == http.StatusOK || len(audit.entries) != 1 {
		t.Fatalf("a refused change: status %d, audit entries %d", recorder.Code, len(audit.entries))
	}
}

type previewVault struct{ values map[string]string }

func (v *previewVault) PutPreviewSecret(ref apphost.SecretRef, value string) error {
	v.values[ref.Path] = value
	return nil
}

func (v *previewVault) DeletePreviewSecret(ref apphost.SecretRef) error {
	delete(v.values, ref.Path)
	return nil
}

func variablesRouter(audit auditWriter) (http.Handler, *previewStore) {
	store := &previewStore{connection: &sitebuilds.AppConnection{}}
	service := sitebuilds.NewService(store, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn})
	service.EnableApps(sitebuilds.AppSupport{Apps: previewApps{}, PreviewSecrets: &previewVault{values: map[string]string{}},
		Flags: features.NewStatic(features.AppGitBuilds, features.AppPreviews)})
	return appPreviewRouter(service, true, audit), store
}

func TestAppPreviews_VariablesNeedAnAdmin(t *testing.T) {
	router, _ := variablesRouter(nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", "/api/projects/p1/apps/a1/previews/variables", "developer", `{"variables":[]}`))
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "gate admin") {
		t.Fatalf("developer on variables = %d %s", recorder.Code, recorder.Body.String())
	}
}

// The audit names the variables and where each comes from, never a value, and a refused change writes none.
func TestAppPreviews_VariablesRouteStoresTheSetAndAuditsNamesOnly(t *testing.T) {
	audit := &recordedAudit{}
	router, store := variablesRouter(audit)
	body := `{"variables":[{"name":"TEST_KEY","from":"own","kind":"secret","value":"s3cret-value"},{"name":"MODE","from":"own","kind":"literal","value":"plain-literal"}]}`
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", "/api/projects/p1/apps/a1/previews/variables", "admin", body))
	if recorder.Code != http.StatusOK || len(store.connection.Previews.Variables) != 2 {
		t.Fatalf("status %d, body %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "s3cret-value") {
		t.Fatalf("the answer carries the secret: %s", recorder.Body.String())
	}
	if len(audit.entries) != 1 || audit.entries[0].Action != "app_preview.variables.update" || audit.entries[0].ResourceID != "a1" || audit.entries[0].ProjectID != "p1" {
		t.Fatalf("audit %+v", audit.entries)
	}
	details := audit.entries[0].Details
	for _, leaked := range []string{"s3cret-value", "plain-literal"} {
		if strings.Contains(details, leaked) {
			t.Fatalf("the audit holds a value: %s", details)
		}
	}
	if !strings.Contains(details, "TEST_KEY") || !strings.Contains(details, "MODE") {
		t.Fatalf("the audit does not name the variables: %s", details)
	}
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", "/api/projects/p1/apps/a1/previews/variables", "admin", `{"variables":[{"name":"1bad","from":"app"}]}`))
	if recorder.Code != http.StatusBadRequest || len(audit.entries) != 1 {
		t.Fatalf("a refused change: status %d, audit entries %d", recorder.Code, len(audit.entries))
	}
}

func TestAppPreviews_VariablesRouteRefusesBadJSONAndHugeBodies(t *testing.T) {
	router, _ := variablesRouter(nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", "/api/projects/p1/apps/a1/previews/variables", "admin", `{`))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("bad json = %d", recorder.Code)
	}
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", "/api/projects/p1/apps/a1/previews/variables", "admin", `{"variables":[],"pad":"`+strings.Repeat("x", 2<<20)+`"}`))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("huge body = %d", recorder.Code)
	}
}

// previewKeeper stands in for the previews of apps: what the card lists and removes.
type previewKeeper struct {
	sitebuilds.AppPreviews
	listed    []*apppreviews.Preview
	removed   []string
	removeErr error
}

func (k *previewKeeper) List(context.Context, string, string) ([]*apppreviews.Preview, error) {
	return k.listed, nil
}
func (k *previewKeeper) Usage(context.Context, string) (int, int, error) {
	return len(k.listed), 3, nil
}
func (k *previewKeeper) RemoveOnRequest(_ context.Context, _, _, id string) error {
	k.removed = append(k.removed, id)
	return k.removeErr
}

func keeperRouter(keeper *previewKeeper) http.Handler {
	store := &previewStore{connection: &sitebuilds.AppConnection{}}
	service := sitebuilds.NewService(store, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn})
	service.EnableApps(sitebuilds.AppSupport{Apps: previewApps{}, Previews: keeper,
		Flags: features.NewStatic(features.AppGitBuilds, features.AppPreviews)})
	return appPreviewRouter(service, true, nil)
}

func TestAppPreviews_TheReadListsThePreviewsAndThePlansUse(t *testing.T) {
	keeper := &previewKeeper{listed: []*apppreviews.Preview{{ID: "pv1", AppID: "a1", Number: 9, Hostname: "pv--x.apps.test", Status: apppreviews.StatusReady}}}
	recorder := httptest.NewRecorder()
	keeperRouter(keeper).ServeHTTP(recorder, appPreviewRequest("GET", "/api/projects/p1/apps/a1/previews", "viewer", ""))
	var overview struct {
		Mode     string `json:"mode"`
		Used     int    `json:"used"`
		Max      int    `json:"max"`
		Previews []struct {
			ID     string `json:"id"`
			Number int    `json:"number"`
		} `json:"previews"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &overview); err != nil || recorder.Code != http.StatusOK {
		t.Fatalf("%d %s %v", recorder.Code, recorder.Body.String(), err)
	}
	if overview.Mode != "off" || overview.Used != 1 || overview.Max != 3 || len(overview.Previews) != 1 || overview.Previews[0].Number != 9 {
		t.Fatalf("%+v", overview)
	}
}

func TestAppPreviews_RemoveNeedsADeveloperAndTakesThePreviewDown(t *testing.T) {
	keeper := &previewKeeper{}
	router := keeperRouter(keeper)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("DELETE", "/api/projects/p1/apps/a1/previews/pv1", "viewer", ""))
	if recorder.Code != http.StatusForbidden || len(keeper.removed) != 0 {
		t.Fatalf("a viewer removed a preview: %d %v", recorder.Code, keeper.removed)
	}
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("DELETE", "/api/projects/p1/apps/a1/previews/pv1", "developer", ""))
	if recorder.Code != http.StatusNoContent || len(keeper.removed) != 1 || keeper.removed[0] != "pv1" {
		t.Fatalf("%d %v", recorder.Code, keeper.removed)
	}
}

func TestAppPreviews_RemoveSaysNotFoundForAPreviewThatIsNotThere(t *testing.T) {
	keeper := &previewKeeper{removeErr: apppreviews.ErrNotFound}
	recorder := httptest.NewRecorder()
	keeperRouter(keeper).ServeHTTP(recorder, appPreviewRequest("DELETE", "/api/projects/p1/apps/a1/previews/pv1", "developer", ""))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("= %d", recorder.Code)
	}
}

func TestAppPreviews_RemoveOfAPreviewAlreadyGoingIsAConflict(t *testing.T) {
	keeper := &previewKeeper{removeErr: apppreviews.ErrRemoving}
	recorder := httptest.NewRecorder()
	keeperRouter(keeper).ServeHTTP(recorder, appPreviewRequest("DELETE", "/api/projects/p1/apps/a1/previews/pv1", "developer", ""))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("= %d", recorder.Code)
	}
}

// asCaller puts the caller's role, and a token when it has scopes, on the request as the access middleware would.
func asCaller(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := custommw.WithProjectAccess(r.Context(), &custommw.ProjectAccess{Member: &domain.OrgMember{Role: r.Header.Get("X-Role")}})
		if scopes := r.Header.Get("X-Scopes"); scopes != "" {
			ctx = auth.SetToken(ctx, &domain.AccessToken{Scopes: scopes})
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

const ownLiteralValue = "plain-literal-value"

func valuesRouter() http.Handler {
	literal := ownLiteralValue
	store := &previewStore{connection: &sitebuilds.AppConnection{Previews: sitebuilds.PreviewSettings{Mode: sitebuilds.PreviewModePullRequests,
		Variables: []apphost.PreviewVariable{{Name: "MODE", From: apphost.PreviewFromOwn, Kind: apphost.KindLiteral, Value: &literal}}}}}
	service := sitebuilds.NewService(store, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn})
	service.EnableApps(sitebuilds.AppSupport{Apps: previewApps{}, Flags: features.NewStatic(features.AppGitBuilds, features.AppPreviews)})
	return asCaller(appPreviewRouter(service, true, nil))
}

func readPreviews(t *testing.T, role, scopes string) string {
	t.Helper()
	request := appPreviewRequest("GET", "/api/projects/p1/apps/a1/previews", "viewer", "")
	request.Header.Set("X-Role", role)
	request.Header.Set("X-Scopes", scopes)
	recorder := httptest.NewRecorder()
	valuesRouter().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"MODE"`) {
		t.Fatalf("%d %s", recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

// A Viewer sees the names and kinds of the preview variables, never what a plain one holds.
func TestAppPreviews_TheReadHidesValuesFromAViewer(t *testing.T) {
	if body := readPreviews(t, domain.OrgRoleViewer, ""); strings.Contains(body, ownLiteralValue) {
		t.Fatalf("a Viewer read a value: %s", body)
	}
}

func TestAppPreviews_TheReadShowsValuesToADeveloper(t *testing.T) {
	if body := readPreviews(t, domain.OrgRoleDeveloper, ""); !strings.Contains(body, ownLiteralValue) {
		t.Fatalf("a Developer's session lost the value: %s", body)
	}
}

// A token that cannot write may not be handed a value either, whatever role its owner holds.
func TestAppPreviews_TheReadHidesValuesFromAReadScopedToken(t *testing.T) {
	if body := readPreviews(t, domain.OrgRoleOwner, "read"); strings.Contains(body, ownLiteralValue) {
		t.Fatalf("a read-scoped token read a value: %s", body)
	}
}

func auditedRemoval(keeper *previewKeeper, previewID string) *recordedAudit {
	audit := &recordedAudit{}
	store := &previewStore{connection: &sitebuilds.AppConnection{}}
	service := sitebuilds.NewService(store, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn})
	service.EnableApps(sitebuilds.AppSupport{Apps: previewApps{}, Previews: keeper, Flags: features.NewStatic(features.AppGitBuilds, features.AppPreviews)})
	appPreviewRouter(service, true, audit).ServeHTTP(httptest.NewRecorder(),
		appPreviewRequest("DELETE", "/api/projects/p1/apps/a1/previews/"+previewID, "developer", ""))
	return audit
}

func outcomes(audit *recordedAudit) []string {
	var got []string
	for _, entry := range audit.entries {
		got = append(got, entry.Action+" "+entry.Details)
	}
	return got
}

// The attempt is on record before the teardown, so a removal the sweep finishes later still has an actor.
func TestAppPreviews_RemovalIsAuditedAsAttemptAndOutcome(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"removed", nil, "removed"},
		{"failed", errors.New("cluster down"), "failed"},
		{"refused", apppreviews.ErrRemoving, "refused"},
	}
	for _, tc := range cases {
		audit := auditedRemoval(&previewKeeper{removeErr: tc.err}, "pv1")
		if len(audit.entries) != 2 {
			t.Fatalf("%s: %v", tc.name, outcomes(audit))
		}
		attempt, outcome := audit.entries[0], audit.entries[1]
		if attempt.Action != "app_preview.remove" || attempt.ResourceID != "a1" || attempt.ProjectID != "p1" ||
			!strings.Contains(attempt.Details, `"previewId":"pv1"`) || !strings.Contains(attempt.Details, `"outcome":"requested"`) {
			t.Errorf("%s attempt: %+v", tc.name, attempt)
		}
		if outcome.Action != "app_preview.remove" || !strings.Contains(outcome.Details, `"outcome":"`+tc.want+`"`) {
			t.Errorf("%s outcome: %+v", tc.name, outcome)
		}
	}
}

func TestAppPreviews_ABusyAppIsAConflictNotAServerError(t *testing.T) {
	keeper := &previewKeeper{removeErr: fmt.Errorf("remove the preview's app: %w", apphost.ErrAppBusy)}
	recorder := httptest.NewRecorder()
	keeperRouter(keeper).ServeHTTP(recorder, appPreviewRequest("DELETE", "/api/projects/p1/apps/a1/previews/pv1", "developer", ""))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("= %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestAppPreviews_TheBusyMessageNamesWhatTheAppIsDoing(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeAppGitError(recorder, apphost.ErrAppBusy)
	body := recorder.Body.String()
	if recorder.Code != http.StatusConflict || strings.Contains(body, "deploy") || !strings.Contains(body, "paused, resumed or deleted") {
		t.Fatalf("%d %s", recorder.Code, body)
	}
}
