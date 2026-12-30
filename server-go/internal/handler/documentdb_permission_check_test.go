package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/docperm"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// EXC-930: the permission and collection writes judge each other with the
// engine's rules, so a document the engine would refuse is never stored.

const (
	docPermBase   = "/api/provision/doc-proj"
	docOrdersPath = docPermBase + "/permissions/tables/appdb.orders/roles/user/select"
	docGhostPath  = docPermBase + "/permissions/tables/appdb.ghost/roles/user/select"
	docSelectAll  = `{"filter":{},"columns":"*"}`
)

// scriptedGuard answers every check the same way, and runs the save when it accepts.
type scriptedGuard struct {
	applies bool
	err     error
	asked   int
	// leased makes an unserved project run the database fallback, as a DocumentDB project does.
	leased bool
}

func (g *scriptedGuard) SaveDocumentPermission(_ context.Context, _ domain.TablePermission, save, fallback func() error) (bool, error) {
	g.asked++
	if g.applies && g.err == nil {
		return true, save()
	}
	if !g.applies && g.err == nil && g.leased {
		return false, fallback()
	}
	return g.applies, g.err
}

func guardedFixture(guard DocumentPermissionGuard) *permissionFixture {
	f := newPermissionFixture()
	h := NewPermissionHandler(f.store, permissionProjects{"doc-proj": true}, f.inspector)
	h.SetPublisher(f.published)
	h.SetDocumentGuard(guard)
	r := chi.NewRouter()
	r.Route("/api/provision/{projectId}/permissions", h.PermissionRoutes)
	f.router = r
	return f
}

func TestARefusedDocumentPermissionAnswers422AndSavesNothing(t *testing.T) {
	refusal := &docperm.RuleError{Table: "appdb.ghost", Collection: "ghost", Role: "user", Operation: "select", Reason: "ghost is not a declared collection"}
	f := guardedFixture(&scriptedGuard{applies: true, err: refusal})
	w := f.do(http.MethodPut, docGhostPath, docSelectAll)
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "ghost") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if len(f.store.perms) != 0 || len(f.published.events) != 0 {
		t.Errorf("a refused permission was saved or announced: %v %v", f.store.perms, f.published.events)
	}
}

func TestAnAcceptedDocumentPermissionIsSavedWithoutAskingTheDatabase(t *testing.T) {
	f := guardedFixture(&scriptedGuard{applies: true})
	f.inspector.schemaErr = errors.New("the project database must not be read for a document permission")
	if w := f.do(http.MethodPut, docOrdersPath, docSelectAll); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if len(f.store.perms) != 1 {
		t.Errorf("stored %d", len(f.store.perms))
	}
}

func TestAProjectTheDocumentEngineDoesNotServeKeepsTheLiveSchemaCheck(t *testing.T) {
	guard := &scriptedGuard{applies: false}
	f := guardedFixture(guard)
	if w := f.do(http.MethodPut, docPermBase+"/permissions/tables/public.nope/roles/user/select", docSelectAll); w.Code != http.StatusBadRequest {
		t.Fatalf("an unknown table: %d %s", w.Code, w.Body.String())
	}
	if guard.asked != 1 {
		t.Errorf("the guard was asked %d times", guard.asked)
	}
}

func TestAFailedSaveOfADocumentPermissionIsAServerErrorWithoutDetails(t *testing.T) {
	f := guardedFixture(&scriptedGuard{applies: true})
	f.store.failWith = errors.New(`pq: relation "api_permissions" does not exist`)
	w := f.do(http.MethodPut, docOrdersPath, docSelectAll)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "api_permissions") ||
		!strings.Contains(w.Body.String(), errPermissionsNotSaved) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestAPermissionWriteThatMeetsARunningDeclarationIsAConflict(t *testing.T) {
	f := guardedFixture(&scriptedGuard{err: service.ErrProjectOperationRunning, applies: true})
	w := f.do(http.MethodPut, docOrdersPath, docSelectAll)
	if w.Code != http.StatusConflict || len(f.store.perms) != 0 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestAnUnservedDocumentProjectRunsTheDatabaseCheckAndSaveInsideTheGuard(t *testing.T) {
	f := guardedFixture(&scriptedGuard{leased: true})
	if w := f.do(http.MethodPut, docPermBase+"/permissions/tables/public.nope/roles/user/select", docSelectAll); w.Code != http.StatusBadRequest || len(f.store.perms) != 0 {
		t.Fatalf("refused by the database check: %d %s", w.Code, w.Body.String())
	}
	if w := f.do(http.MethodPut, permBaseFor("doc-proj")+"/permissions/tables/public.orders/roles/user/select", docSelectAll); w.Code != http.StatusOK || len(f.store.perms) != 1 {
		t.Fatalf("saved through the fallback: %d %s", w.Code, w.Body.String())
	}
}

func permBaseFor(project string) string { return "/api/provision/" + project }

func TestADocumentCheckThatCannotRunFailsClosedWithoutDetails(t *testing.T) {
	cases := map[string]struct {
		err    error
		status int
	}{
		"vault sealed": {service.ErrMongoUsersUnavailable, http.StatusServiceUnavailable},
		"other":        {errors.New(`pq: relation "secret_table" does not exist`), http.StatusInternalServerError},
	}
	for name, tc := range cases {
		f := guardedFixture(&scriptedGuard{err: tc.err})
		w := f.do(http.MethodPut, docOrdersPath, docSelectAll)
		if w.Code != tc.status || strings.Contains(w.Body.String(), "secret_table") || len(f.store.perms) != 0 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
}

// documentWire is both write paths over one service and one permission store.
type documentWire struct {
	router chi.Router
	perms  *fakePermissionStore
}

func newDocumentWire(t *testing.T) *documentWire {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inst := &domain.DatabaseInstance{ProjectID: "doc-proj", OrgID: "org1", Status: "ACTIVE", Namespace: "org1-doc-proj",
		PostgresVersion: "17", DocumentDB: true, DatabaseName: "appdb", DeploymentMode: domain.ModeK8s}
	domain.BackfillInfra(inst)
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	perms := newFakePermissionStore()
	svc := service.NewProvisioningService(store, provisioner.NewFactory(), sqlDatabaseFor(t, inst))
	svc.SetVault(newFakeVault())
	svc.SetFeatures(features.NewStatic())
	svc.SetDocumentPermissions(perms)
	permissionHandler := NewPermissionHandler(perms, store, &fakeInspector{})
	permissionHandler.SetDocumentGuard(svc)
	r := chi.NewRouter()
	r.Route("/api/provision/{projectId}/permissions", permissionHandler.PermissionRoutes)
	r.Route("/api/provision/{projectId}/documentdb/collections", NewProvisioningHandler(svc, &adminOrgStore{}).DocumentCollectionRoutes)
	r.Route("/api/provision/{projectId}/documentdb/collections/{collection}/readers", NewProvisioningHandler(svc, &adminOrgStore{}).DocumentReaderRoutes)
	return &documentWire{router: r, perms: perms}
}

func (w *documentWire) put(path, body string) (int, string) {
	rec := serveMongo(w.router, http.MethodPut, path, body)
	return rec.Code, rec.Body.String()
}

func TestAPermissionAndTheCollectionsItNamesAreJudgedTogether(t *testing.T) {
	wire := newDocumentWire(t)
	collections := docPermBase + "/documentdb/collections"
	if code, body := wire.put(collections, `[{"name":"orders","fields":{"owner":"string"}},{"name":"items"}]`); code != http.StatusOK {
		t.Fatalf("declare: %d %s", code, body)
	}
	if code, body := wire.put(docGhostPath, docSelectAll); code != http.StatusUnprocessableEntity || !strings.Contains(body, "ghost") {
		t.Fatalf("a permission on an undeclared collection: %d %s", code, body)
	}
	if code, body := wire.put(docPermBase+"/permissions/tables/appdb.orders/roles/user/select",
		`{"filter":{"nope":{"_eq":"a"}},"columns":"*"}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "nope") {
		t.Fatalf("a permission on an undeclared column: %d %s", code, body)
	}
	if len(wire.perms.perms) != 0 {
		t.Fatal("a refused permission was stored")
	}
	for _, table := range []string{"orders", "items"} {
		if code, body := wire.put(docPermBase+"/permissions/tables/appdb."+table+"/roles/user/select", docSelectAll); code != http.StatusOK {
			t.Fatalf("%s: %d %s", table, code, body)
		}
	}
	code, body := wire.put(collections, `[{"name":"orders","fields":{"owner":"string"}}]`)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "items") || !strings.Contains(body, "select") {
		t.Fatalf("a declaration that orphans a rule: %d %s", code, body)
	}
	if got := serveMongo(wire.router, http.MethodGet, collections, "").Body.String(); !strings.Contains(got, `"items"`) {
		t.Errorf("a refused declaration changed what is declared: %s", got)
	}
	if rec := serveMongo(wire.router, http.MethodDelete, docPermBase+"/permissions/tables/appdb.items/roles/user/select", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", rec.Code)
	}
	if code, body := wire.put(collections, `[{"name":"orders","fields":{"owner":"string"}}]`); code != http.StatusOK {
		t.Fatalf("after removing the rule: %d %s", code, body)
	}
}

// EXC-1372: a collection with capitals can be declared, so it can be ruled too.
// An SQL table still needs lower case, whatever the project's database says.
func TestARuleOnACollectionWithCapitals(t *testing.T) {
	served := guardedFixture(&scriptedGuard{applies: true})
	path := docPermBase + "/permissions/tables/appdb.orderItems/roles/user/select"
	if w := served.do(http.MethodPut, path, docSelectAll); w.Code != http.StatusOK {
		t.Fatalf("a declared collection: %d %s", w.Code, w.Body.String())
	}
	if w := served.do(http.MethodDelete, path, ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	for name, guard := range map[string]*scriptedGuard{"sql project": {}, "unserved documentdb": {leased: true}} {
		f := guardedFixture(guard)
		w := f.do(http.MethodPut, path, docSelectAll)
		if w.Code != http.StatusBadRequest || len(f.store.perms) != 0 {
			t.Errorf("%s: %d %s saved %d", name, w.Code, w.Body.String(), len(f.store.perms))
		}
	}
	if w := served.do(http.MethodPut, docPermBase+"/permissions/tables/appdb.bad-name/roles/user/select", docSelectAll); w.Code != http.StatusBadRequest {
		t.Errorf("a name no collection can have: %d", w.Code)
	}
}
