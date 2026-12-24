package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

// POST /api/projects makes what Studio's database-less create makes: the container and its row, so that
// Studio opens it instead of answering "Project not found".
func TestCreateProjectMakesTheRowStudioMakes(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	*f.mirror = true
	f.router.Post("/api/projects", f.handler.Create)

	w := f.as(&domain.User{ID: containerUser, Role: "user"}, http.MethodPost, "/api/projects", containerCreate, "")
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var view ContainerProjectView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	rows, err := f.store.FindAll()
	if err != nil || len(rows) != 1 || !rows[0].NoDatabase || rows[0].Status != "ACTIVE" || rows[0].ProjectName != "Shop" {
		t.Fatalf("rows %+v %v, want one active database-less row", rows, err)
	}
	if !domain.IsContainerID(view.ID) || view.Name != "Shop" {
		t.Fatalf("answer %+v", view)
	}
	// Its first database fills that row and keeps the project's name.
	added := f.post(view.ID, `{"databaseType":"POSTGRESQL","postgresVersion":"17"}`, "")
	if added.Code != http.StatusOK || decodeAdded(t, added).ProjectID != rows[0].ProjectID {
		t.Fatalf("add: %d %s", added.Code, added.Body)
	}
}

func bareFixture(t *testing.T) (*containerAddFixture, func(method, path, body string) *httptest.ResponseRecorder) {
	t.Helper()
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	*f.mirror = true
	f.router.Post("/api/projects", f.handler.Create)
	f.router.Delete("/api/projects/{projectId}", f.handler.Delete)
	return f, func(method, path, body string) *httptest.ResponseRecorder {
		return f.as(&domain.User{ID: containerUser, Role: "user"}, method, path, body, "")
	}
}

// A project without a database never lists a running one (EXC-1200).
func TestTheCreateAnswerShowsNoRunningDatabase(t *testing.T) {
	_, call := bareFixture(t)
	w := call(http.MethodPost, "/api/projects", containerCreate)
	if strings.Contains(w.Body.String(), `"ACTIVE","noDatabase":true`) || !strings.Contains(w.Body.String(), statusNoDatabase) {
		t.Fatalf("answer %s", w.Body)
	}
}

// What the endpoint made, the endpoint deletes: it cannot tell an empty project from one that holds
// something only another store knows of, so it waits the normal time.
func TestAProjectMadeByTheEndpointCanBeDeletedByIt(t *testing.T) {
	f, call, id, made := madeByTheEndpoint(t)
	if w := call(http.MethodDelete, "/api/projects/"+id, ""); w.Code != http.StatusAccepted {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	rows, err := f.store.FindAll()
	if err != nil || len(rows) != 1 || rows[0].Status != string(domain.StatusPendingDeletion) || rows[0].ProjectID != made.ProjectID {
		t.Fatalf("rows %+v %v", rows, err)
	}
}

func TestAProjectMadeByTheEndpointCanBeDeletedAtOnce(t *testing.T) {
	f, call, id, made := madeByTheEndpoint(t)
	if w := call(http.MethodDelete, "/api/projects/"+id, `{"deleteNow":true,"confirm":"`+id+`"}`); w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	rows, err := f.store.FindAll()
	if err != nil || len(rows) != 0 || !slices.Contains(f.mock.Calls, "DeleteNamespace:"+made.Namespace) {
		t.Fatalf("rows %+v %v, calls %v", rows, err, f.mock.Calls)
	}
}

// madeByTheEndpoint is a project POST /api/projects made: its id and the row behind it.
func madeByTheEndpoint(t *testing.T) (*containerAddFixture, func(method, path, body string) *httptest.ResponseRecorder, string, domain.DatabaseInstance) {
	t.Helper()
	f, call := bareFixture(t)
	var view ContainerProjectView
	if err := json.Unmarshal(call(http.MethodPost, "/api/projects", containerCreate).Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	rows, err := f.store.FindAll()
	if err != nil || len(rows) != 1 {
		t.Fatalf("made %+v %v", rows, err)
	}
	return f, call, view.ID, *rows[0]
}

// A database added to such a project is protected like any new one.
func TestADatabaseAddedToTheEndpointsProjectIsProtected(t *testing.T) {
	f, call := bareFixture(t)
	var view ContainerProjectView
	if err := json.Unmarshal(call(http.MethodPost, "/api/projects", containerCreate).Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if added := f.post(view.ID, `{"databaseType":"POSTGRESQL","postgresVersion":"17"}`, ""); added.Code != http.StatusOK {
		t.Fatalf("add: %d %s", added.Code, added.Body)
	}
	rows, err := f.store.FindAll()
	if err != nil || len(rows) != 1 || rows[0].DeletionProtection == nil || !*rows[0].DeletionProtection {
		t.Fatalf("rows %+v %v, want the database protected", rows, err)
	}
}

// The create limit (EXC-1131) is spent before anything is made.
func TestTheEndpointSpendsTheCreateBudgetBeforeItMakesAnything(t *testing.T) {
	f, call := bareFixture(t)
	f.handler.SetCreateBudget(NewCreateBudget(ratelimit.NewMemory(), 10, 1))
	first := call(http.MethodPost, "/api/projects", containerCreate)
	second := call(http.MethodPost, "/api/projects", containerCreate)
	rows, err := f.store.FindAll()
	if first.Code != http.StatusCreated || second.Code != http.StatusTooManyRequests || err != nil || len(rows) != 1 {
		t.Fatalf("%d then %d, rows %d %v", first.Code, second.Code, len(rows), err)
	}
}

// A create that failed leaves no row holding a slot of the plan (EXC-1096).
func TestAFailedCreateByTheEndpointHoldsNoPlanSlot(t *testing.T) {
	f, call := bareFixture(t)
	f.mock.NamespaceError = errors.New("the cluster is away")
	if w := call(http.MethodPost, "/api/projects", containerCreate); w.Code != http.StatusInternalServerError {
		t.Fatalf("failing create: %d %s", w.Code, w.Body)
	}
	f.mock.NamespaceError = nil
	if w := call(http.MethodPost, "/api/projects", containerCreate); w.Code != http.StatusCreated {
		t.Fatalf("the next create: %d %s", w.Code, w.Body)
	}
}
