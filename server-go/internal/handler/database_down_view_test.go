package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1202: the project reads say which running database is down.

func stateReads(t *testing.T, lookup DatabaseStatesLookup, inst *domain.DatabaseInstance) (one, listed string) {
	t.Helper()
	h := &ProvisioningHandler{}
	h.SetDatabaseStates(lookup)
	views, ok := h.projectListResponse(context.Background(), []*domain.DatabaseInstance{inst}).([]projectView)
	if !ok || len(views) != 1 {
		t.Fatalf("list: %v", views)
	}
	return h.projectResponse(context.Background(), inst).DatabaseState, views[0].DatabaseState
}

func statesOf(state string) DatabaseStatesLookup {
	return func(context.Context) (map[string]string, error) { return map[string]string{"p1": state}, nil }
}

func TestProjectReadsSayADatabaseIsDownOrUnknown(t *testing.T) {
	running := domain.DatabaseInstance{ProjectID: "p1", Status: "ACTIVE"}
	paused := domain.DatabaseInstance{ProjectID: "p1", Status: "PAUSED"}
	other := domain.DatabaseInstance{ProjectID: "p2", Status: "ACTIVE"}

	for _, state := range []string{domain.DatabaseDown, domain.DatabaseUnknown} {
		if one, listed := stateReads(t, statesOf(state), &running); one != state || listed != state {
			t.Fatalf("a %s database: %q %q", state, one, listed)
		}
	}
	down := statesOf(domain.DatabaseDown)
	for name, c := range map[string]struct {
		lookup DatabaseStatesLookup
		inst   *domain.DatabaseInstance
	}{"paused": {down, &paused}, "another project": {down, &other}, "not wired": {nil, &running}} {
		if one, listed := stateReads(t, c.lookup, c.inst); one != "" || listed != "" {
			t.Errorf("%s: %q %q", name, one, listed)
		}
	}
}

// With the alerts unreadable nothing is known to be running: a database meant to run reads unknown.
func TestProjectReadsSayUnknownWhenTheAlertsCannotBeRead(t *testing.T) {
	unreadable := func(context.Context) (map[string]string, error) { return nil, errors.New("database down") }
	running := domain.DatabaseInstance{ProjectID: "p1", Status: "ACTIVE"}
	if one, listed := stateReads(t, unreadable, &running); one != domain.DatabaseUnknown || listed != domain.DatabaseUnknown {
		t.Fatalf("%q %q", one, listed)
	}
	paused := domain.DatabaseInstance{ProjectID: "p1", Status: "PAUSED"}
	if one, listed := stateReads(t, unreadable, &paused); one != "" || listed != "" {
		t.Fatalf("a paused database keeps its own word: %q %q", one, listed)
	}
}

func TestTheStaffProjectPageSaysADatabaseIsDown(t *testing.T) {
	states := map[string]string{"p1": domain.DatabaseDown}
	for status, want := range map[string]string{"ACTIVE": "DOWN", "PAUSED": "PAUSED"} {
		detail := &adminconsole.ProjectDetail{}
		detail.ProjectID, detail.DBStatus = "p1", status
		markDatabaseState(detail, stateOf(states))
		if detail.DBStatus != want {
			t.Errorf("%s reads %s, want %s", status, detail.DBStatus, want)
		}
	}
	markDatabaseState(nil, stateOf(states))
}

func TestTheContainerServicesSayADatabaseIsDown(t *testing.T) {
	services := []domain.ProjectService{
		{Kind: domain.ServiceDatabase, ID: "p1", Status: "ACTIVE"},
		{Kind: domain.ServiceDatabase, ID: "p2", Status: "ACTIVE"},
		{Kind: "app", ID: "p1", Status: "ACTIVE"},
		{Kind: domain.ServiceDatabase, ID: "p3", Status: "PAUSED"},
	}
	marked := withDatabaseStates(services, stateOf(map[string]string{"p1": domain.DatabaseDown, "p3": domain.DatabaseDown}))
	got := []string{marked[0].DatabaseState, marked[1].DatabaseState, marked[2].DatabaseState, marked[3].DatabaseState}
	if want := []string{domain.DatabaseDown, "", "", ""}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if services[0].DatabaseState != "" {
		t.Fatal("the caller's slice was changed")
	}
}

func TestAReadReplicaSaysItIsDown(t *testing.T) {
	inst := &domain.DatabaseInstance{ProjectID: "p1", Status: "ACTIVE"}
	if got := replicaViewIn(inst, stateOf(map[string]string{"p1": domain.DatabaseDown})).DatabaseState; got != domain.DatabaseDown {
		t.Fatalf("state %q", got)
	}
}

func stateOf(states map[string]string) databaseStateOf {
	return func(projectID string) string { return states[projectID] }
}

// The three routes below are asked as a client asks them: each must carry the state.
func TestTheStaffProjectListCarriesTheState(t *testing.T) {
	h := pagedAdmin(3)
	h.SetDatabaseStates(func(context.Context) (map[string]string, error) {
		return map[string]string{"p-001": domain.DatabaseDown}, nil
	})
	_, page := getProjects(t, h, "?limit=10")
	for _, item := range page.Items {
		want := any(nil)
		if item["projectId"] == "p-001" {
			want = domain.DatabaseDown
		}
		if item["databaseState"] != want {
			t.Errorf("%v reads %v", item["projectId"], item["databaseState"])
		}
	}
}

func TestTheStaffProjectRouteCarriesTheState(t *testing.T) {
	console := &fakeConsole{project: &adminconsole.ProjectDetail{}}
	console.project.ProjectID, console.project.DBStatus = "p1", "ACTIVE"
	h := NewAdminConsoleHandler(console, &fakeSuspender{})
	h.SetDatabaseStates(statesOf(domain.DatabaseDown))
	r := chi.NewRouter()
	r.Get("/projects/{projectId}", h.Project)
	req := httptest.NewRequest(http.MethodGet, "/projects/p1?reason=checking+an+abuse+report", nil)
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "boss"}))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"databaseStatus":"DOWN"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestTheReplicaListCarriesTheState(t *testing.T) {
	api := &fakeReplicaAPI{listed: []*domain.DatabaseInstance{{ProjectID: "p1", Status: "ACTIVE"}}}
	h := NewReplicaHandler(api, nil)
	h.SetDatabaseStates(statesOf(domain.DatabaseDown))
	w := callReplicas(replicaRouter(h), http.MethodGet, "/api/provision/proj-src00001/replicas/", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"databaseState":"DOWN"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
