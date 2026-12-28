package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
)

func addDatabaseRouterFixture(t *testing.T) *clusterChangeFixture {
	t.Helper()
	f := newClusterChangeFixture(t)
	h := NewProvisioningHandler(f.svc, &adminOrgStore{})
	h.SetInstanceStore(f.store)
	f.router.Post("/api/provision/{projectId}/database", h.AddDatabase)
	if err := f.store.Create(&domain.DatabaseInstance{
		ProjectID: "apps-only", OrgID: "org1", Tier: domain.Free, Namespace: "org1-apps-only",
		DeploymentMode: domain.ModeK8s, Status: "ACTIVE", NoDatabase: true,
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestAddDatabaseAnswersEachRefusal(t *testing.T) {
	cases := map[string]struct {
		project, body string
		want          int
		says          string
	}{
		"a project that has one":               {"test-db", `{"databaseType":"POSTGRESQL","postgresVersion":"17"}`, http.StatusConflict, "already has a database"},
		"no version":                           {"apps-only", `{"databaseType":"POSTGRESQL"}`, http.StatusBadRequest, "postgresVersion is required"},
		"a project field":                      {"apps-only", `{"projectName":"x","databaseType":"POSTGRESQL","postgresVersion":"17"}`, http.StatusBadRequest, "only database settings"},
		"unknown field":                        {"apps-only", `{"postgresVersion":"17","bogus":1}`, http.StatusBadRequest, `bogus\" is not a provisioning setting`},
		"a tier that is not the org's plan":    {"apps-only", `{"databaseType":"POSTGRESQL","postgresVersion":"17","tier":"STANDARD"}`, http.StatusBadRequest, "plan comes from its organization (FREE)"},
		"documentDb where it is not installed": {"apps-only", `{"databaseType":"POSTGRESQL","postgresVersion":"17","documentDb":true}`, http.StatusConflict, "DocumentDB is not available"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := addDatabaseRouterFixture(t)
			w := httptest.NewRecorder()
			f.router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/provision/"+tc.project+"/database", strings.NewReader(tc.body)))
			if w.Code != tc.want || !strings.Contains(w.Body.String(), tc.says) {
				t.Fatalf("got %d %s, want %d containing %q", w.Code, w.Body.String(), tc.want, tc.says)
			}
		})
	}
}

func TestAddDatabaseAcceptsATierThatIsTheOrganisationsPlan(t *testing.T) {
	f := addDatabaseRouterFixture(t)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/provision/apps-only/database",
		strings.NewReader(`{"databaseType":"POSTGRESQL","postgresVersion":"17","tier":"free"}`)))
	if strings.Contains(w.Body.String(), "tier") || strings.Contains(w.Body.String(), "plan comes from") {
		t.Fatalf("a matching tier was refused: %d %s", w.Code, w.Body.String())
	}
}

func TestAddDatabaseRefusesAProjectThatIsNotRunning(t *testing.T) {
	f := addDatabaseRouterFixture(t)
	row, _ := f.store.FindByProjectID("apps-only")
	row.Status = string(domain.StatusPendingDeletion)
	_ = f.store.Update(row)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/provision/apps-only/database",
		strings.NewReader(`{"databaseType":"POSTGRESQL","postgresVersion":"17"}`)))
	if w.Code != http.StatusConflict {
		t.Fatalf("got %d %s, want 409", w.Code, w.Body.String())
	}
}

// The Studio shows "Add database" only when the server says this caller may
// add one: Admin and up, on a running project that has none.
func TestProjectStatusSaysWhetherTheCallerMayAddADatabase(t *testing.T) {
	for _, tc := range []struct {
		name    string
		project string
		access  *custommw.ProjectAccess
		want    any
	}{
		{"viewer", "apps-only", &custommw.ProjectAccess{Member: &domain.OrgMember{Role: domain.OrgRoleViewer}}, false},
		{"developer", "apps-only", &custommw.ProjectAccess{Member: &domain.OrgMember{Role: domain.OrgRoleDeveloper}}, false},
		{"admin", "apps-only", &custommw.ProjectAccess{Member: &domain.OrgMember{Role: domain.OrgRoleAdmin}}, true},
		{"platform admin", "apps-only", &custommw.ProjectAccess{PlatformAdmin: true}, true},
		{"a project that has one", "test-db", &custommw.ProjectAccess{PlatformAdmin: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := addDatabaseRouterFixture(t)
			h := NewProvisioningHandler(f.svc, &adminOrgStore{})
			h.SetInstanceStore(f.store)
			f.router.Get("/api/provision/{projectId}/", h.GetStatus)
			req := httptest.NewRequest(http.MethodGet, "/api/provision/"+tc.project+"/", nil)
			req = req.WithContext(custommw.WithProjectAccess(req.Context(), tc.access))
			w := httptest.NewRecorder()
			f.router.ServeHTTP(w, req)
			var body map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
			if got := body["canAddDatabase"]; got != tc.want {
				t.Fatalf("canAddDatabase = %v, want %v", got, tc.want)
			}
		})
	}
}

// While an earlier failed add's cluster is still being removed the add is busy,
// not broken: the same answer as any other operation holding the project.
func TestAddDatabaseAnswersBusyWhileAFailedAddIsBeingRemoved(t *testing.T) {
	f := addDatabaseRouterFixture(t)
	row, _ := f.store.FindByProjectID("apps-only")
	row.FailureReason = "exec: boom"
	row.RollbackLog = `[{"name":"remove database from namespace org1-apps-only","ok":false,"error":"x","forFailure":"exec: boom"}]`
	if err := f.store.Update(row); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/provision/apps-only/database",
		strings.NewReader(`{"databaseType":"POSTGRESQL","postgresVersion":"17"}`)))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "still being removed") {
		t.Fatalf("got %d %s, want 409", w.Code, w.Body.String())
	}
}

// fullCluster has too little CPU left for a FREE database and its sidecars.
func fullCluster() k8s.ClusterCapacity {
	return k8s.ClusterCapacity{
		AllocatableCPUMilli: 1560, RequestedCPUMilli: 1400,
		AllocatableMemBytes: 8 << 30, RequestedMemBytes: 1 << 30,
		AllocatablePods: 50, Pods: 5,
	}
}

// capacityAnswer is the refusal of a path that names no size; addCapacityAnswer is that of a new FREE database.
var (
	capacityAnswer    = fmt.Sprintf(`{"error":%q,"status":400}`, domain.MsgNoRoom)
	addCapacityAnswer = fmt.Sprintf(`{"error":%q,"status":400}`, domain.NoRoom("a new database on the free plan"))
)

// One full cluster gives one answer: adding a database says what creating a
// project says (400, the short reason), sync or async, and a refused add
// leaves the project as it was.
func TestAddDatabaseOnAFullClusterAnswersTheReasonLikeCreate(t *testing.T) {
	for name, prefer := range map[string]string{"sync": "", "async": "respond-async"} {
		t.Run(name, func(t *testing.T) {
			f := addDatabaseRouterFixture(t)
			withBackupTarget(t, f.svc)
			f.mock.Capacity = fullCluster()
			req := httptest.NewRequest(http.MethodPost, "/api/provision/apps-only/database",
				strings.NewReader(`{"databaseType":"POSTGRESQL","postgresVersion":"17"}`))
			if prefer != "" {
				req.Header.Set("Prefer", prefer)
			}
			w := httptest.NewRecorder()
			f.router.ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != addCapacityAnswer {
				t.Fatalf("add answered %d %s, want 400 %s", w.Code, w.Body.String(), addCapacityAnswer)
			}
			assertRefusedAddLeftNothing(t, f)
		})
	}
}

// Creating a project answers a full cluster the same way (the Provision
// handler's own mapping), so the two answers are one.
func TestCreateAndAddAnswerAFullClusterAlike(t *testing.T) {
	create := httptest.NewRecorder()
	if !writeProjectCreationError(create, service.ErrNotEnoughCapacity) {
		httpError(create, safeError(service.ErrNotEnoughCapacity), http.StatusBadRequest)
	}
	add := httptest.NewRecorder()
	writeAddDatabaseError(add, "apps-only", service.ErrNotEnoughCapacity)
	if create.Code != add.Code || create.Body.String() != add.Body.String() || add.Code != http.StatusBadRequest {
		t.Fatalf("create %d %s, add %d %s", create.Code, create.Body.String(), add.Code, add.Body.String())
	}
}

func assertRefusedAddLeftNothing(t *testing.T, f *clusterChangeFixture) {
	t.Helper()
	row, err := f.store.FindByProjectID("apps-only")
	if err != nil || row == nil || !row.NoDatabase || row.Status != "ACTIVE" || row.FailureReason != "" {
		t.Fatalf("a refused add changed the project: %+v err=%v", row, err)
	}
	for _, call := range f.mock.Calls {
		if strings.HasPrefix(call, "CreateProjectNamespace:") || strings.HasPrefix(call, "CreateDatabaseNamespace:") {
			t.Fatalf("a refused add created %s", call)
		}
	}
	if len(f.mock.CRDs) != 1 {
		t.Fatalf("a refused add applied cluster objects: %d, want only the fixture's", len(f.mock.CRDs))
	}
}

// The same add on a cluster with room still goes through: the refusal is the
// capacity, not the request.
func TestAddDatabaseOnAClusterWithRoomIsNotRefusedForCapacity(t *testing.T) {
	f := addDatabaseRouterFixture(t)
	withBackupTarget(t, f.svc)
	f.mock.Capacity = k8s.ClusterCapacity{AllocatableCPUMilli: 8000, AllocatableMemBytes: 32 << 30}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/provision/apps-only/database",
		strings.NewReader(`{"databaseType":"POSTGRESQL","postgresVersion":"17"}`)))
	if strings.Contains(w.Body.String(), "not enough capacity") {
		t.Fatalf("refused for capacity with room: %d %s", w.Code, w.Body.String())
	}
}

func TestEveryCapacityRefusalIsAnsweredWithTheShortReason(t *testing.T) {
	wrapped := fmt.Errorf("add database to apps-only on node-7 (4000m): %w", service.ErrNotEnoughCapacity)
	add := httptest.NewRecorder()
	writeAddDatabaseError(add, "apps-only", wrapped)
	if add.Code != http.StatusBadRequest || strings.Contains(add.Body.String(), "node-7") || strings.Contains(add.Body.String(), "4000") {
		t.Fatalf("add: %d %s", add.Code, add.Body.String())
	}
	if got := documentDBRealtimeStatus(wrapped); got != http.StatusBadRequest {
		t.Fatalf("realtime status %d, want 400", got)
	}
}
