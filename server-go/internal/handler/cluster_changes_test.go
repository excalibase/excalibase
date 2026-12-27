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

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const clusterChangeProject = "/api/provision/test-db"

type clusterChangeFixture struct {
	router chi.Router
	store  *storage.FileSystemStore
	mock   *k8s.MockClient
	orgs   *fakestore.Orgs
	svc    *service.ProvisioningService
}

// newClusterChangeFixture is an ACTIVE FREE project whose cluster asks for
// 2Gi of the plan's 5Gi, in a FREE org.
func newClusterChangeFixture(t *testing.T) *clusterChangeFixture {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: "test-db", OrgID: "org1", DBType: domain.PostgreSQL, Tier: domain.Free,
		Namespace: "org1-test-db", Status: "ACTIVE", PostgresVersion: "17",
	}); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	mock := k8s.NewMockClient()
	cluster := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{
		ProjectID: "test-db", Infra: domain.NewInfraNames("test-db"), Namespace: "org1-test-db",
		Tier: config.TierConfig{Instances: 1, StorageSize: "2Gi", Memory: "512Mi", CPU: "0.5", StatementTimeout: "15s"},
	})
	// A database made before volumes had room: its volume is its plan's disk.
	cluster.SetAnnotations(nil)
	cluster = k8s.WithStorageSize(cluster, "2Gi")
	if err := mock.ApplyCRD(context.Background(), k8s.CNPGClusterGVR, "org1-test-db", cluster); err != nil {
		t.Fatalf("seed cluster: %v", err)
	}
	orgs := fakestore.NewOrgs()
	orgs.AddOrg("org1", domain.Free)
	mock.Capacity = k8s.ClusterCapacity{Nodes: []k8s.NodeCapacity{{Name: "roomy", AllocatableCPUMilli: 8000, AllocatableMemBytes: 32 << 30}}}
	svc := service.NewProvisioningService(store, provisioner.NewFactory(), mock)
	svc.SetOrgStore(orgs)
	h := NewProvisioningHandler(svc, &adminOrgStore{})
	h.SetInstanceStore(store)

	r := chi.NewRouter()
	r.Route("/api/provision/{projectId}", func(r chi.Router) {
		r.Get("/cluster", h.GetClusterSettings)
		r.Post("/storage", h.ResizeStorage)
		r.Post("/tier", h.ChangeTier)
		r.Put("/parameters", h.TuneParameters)
		r.Put("/copies", h.SetCopies)
	})
	return &clusterChangeFixture{router: r, store: store, mock: mock, orgs: orgs, svc: svc}
}

func (f *clusterChangeFixture) storageSize(t *testing.T) string {
	t.Helper()
	cluster, err := f.mock.GetCRD(context.Background(), k8s.CNPGClusterGVR, "org1-test-db", "test-db-postgres")
	if err != nil {
		t.Fatalf("read cluster: %v", err)
	}
	size, _, _ := unstructured.NestedString(cluster.Object, "spec", "storage", "size")
	return size
}

func TestGetClusterSettingsReportsTheClusterAndThePlan(t *testing.T) {
	f := newClusterChangeFixture(t)
	w := doRequest(f.router, "GET", clusterChangeProject+"/cluster", "")
	if w.Code != http.StatusOK {
		t.Fatalf("got %d: %s", w.Code, w.Body.String())
	}
	var got service.ClusterSettings
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.StorageSize != "2Gi" || got.StorageLimit != "5Gi" || got.Tier != domain.Free || got.OrgTier != domain.Free || len(got.TunableParameters) == 0 {
		t.Errorf("settings = %+v", got)
	}
}

func TestResizeStorageGrowsTheDiskAndAnswersTheNewSettings(t *testing.T) {
	f := newClusterChangeFixture(t)
	w := doRequest(f.router, "POST", clusterChangeProject+"/storage", `{"size":"4Gi"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d: %s", w.Code, w.Body.String())
	}
	if f.storageSize(t) != "4Gi" || !strings.Contains(w.Body.String(), `"storageSize":"4Gi"`) {
		t.Errorf("cluster %s, body %s", f.storageSize(t), w.Body.String())
	}
}

func TestClusterChangeRefusalsAnswerWithTheirStatus(t *testing.T) {
	cases := []struct {
		name, method, path, body string
		setup                    func(*clusterChangeFixture)
		want                     int
		says                     string
	}{
		{name: "shrink", method: "POST", path: "/storage", body: `{"size":"1Gi"}`, want: 400, says: "cannot be shrunk"},
		{name: "same size", method: "POST", path: "/storage", body: `{"size":"2Gi"}`, want: 400, says: "only grow"},
		{name: "bad size", method: "POST", path: "/storage", body: `{"size":"lots"}`, want: 400, says: "gibibytes"},
		{name: "above the plan", method: "POST", path: "/storage", body: `{"size":"6Gi"}`, want: 409, says: "plan allows"},
		{name: "unknown field", method: "POST", path: "/storage", body: `{"size":"4Gi","storageClass":"x"}`, want: 400},
		{name: "not json", method: "POST", path: "/storage", body: `{`, want: 400},
		{name: "volumes cannot grow", method: "POST", path: "/storage", body: `{"size":"4Gi"}`, want: 409, says: "cannot be expanded",
			setup: func(f *clusterChangeFixture) {
				f.mock.VolumeExpansionError = fmt.Errorf("%w: storage class \"secret-class\" does not allow volume expansion", k8s.ErrVolumeExpansionUnsupported)
			}},
		{name: "not the org's plan", method: "POST", path: "/tier", body: `{"tier":"ENTERPRISE"}`, want: 409, says: "FREE"},
		{name: "no such tier", method: "POST", path: "/tier", body: `{"tier":"GOLD"}`, want: 400},
		{name: "no room for the plan", method: "POST", path: "/tier", body: `{"tier":"FREE"}`, want: 409, says: "no room to make this change",
			setup: func(f *clusterChangeFixture) {
				f.mock.Capacity = k8s.ClusterCapacity{Nodes: []k8s.NodeCapacity{{Name: "full", AllocatableCPUMilli: 1000, RequestedCPUMilli: 1000}}}
			}},
		{name: "platform parameter", method: "PUT", path: "/parameters", body: `{"parameters":{"archive_command":"sh"}}`, want: 400, says: "set by the platform"},
		{name: "out of bounds", method: "PUT", path: "/parameters", body: `{"parameters":{"work_mem":"1GB"}}`, want: 400},
		{name: "no parameters object", method: "PUT", path: "/parameters", body: `{}`, want: 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newClusterChangeFixture(t)
			if tc.setup != nil {
				tc.setup(f)
			}
			w := doRequest(f.router, tc.method, clusterChangeProject+tc.path, tc.body)
			if w.Code != tc.want || !strings.Contains(w.Body.String(), tc.says) {
				t.Fatalf("got %d %s, want %d saying %q", w.Code, w.Body.String(), tc.want, tc.says)
			}
			if strings.Contains(w.Body.String(), "secret-class") {
				t.Error("the refusal named the platform's storage class")
			}
			if f.storageSize(t) != "2Gi" {
				t.Error("a refused change resized the disk")
			}
		})
	}
}

func TestClusterChangesOnAnInactiveProjectAnswerConflict(t *testing.T) {
	for _, status := range []string{"PAUSED", "PENDING_DELETION"} {
		for _, tc := range []struct{ method, path, body string }{
			{"POST", "/storage", `{"size":"4Gi"}`},
			{"POST", "/tier", `{"tier":"FREE"}`},
			{"PUT", "/parameters", `{"parameters":{"jit":"off"}}`},
		} {
			f := newClusterChangeFixture(t)
			inst, _ := f.store.FindByProjectID("test-db")
			inst.Status = status
			if err := f.store.Update(inst); err != nil {
				t.Fatalf("mark %s: %v", status, err)
			}
			if w := doRequest(f.router, tc.method, clusterChangeProject+tc.path, tc.body); w.Code != http.StatusConflict {
				t.Errorf("%s %s on %s: got %d %s, want 409", tc.method, tc.path, status, w.Code, w.Body.String())
			}
		}
	}
}

func TestClusterChangesOnADockerProjectAreBadRequests(t *testing.T) {
	f := newClusterChangeFixture(t)
	inst, _ := f.store.FindByProjectID("test-db")
	inst.DeploymentMode = domain.ModeDocker
	if err := f.store.Update(inst); err != nil {
		t.Fatalf("mark docker: %v", err)
	}
	if w := doRequest(f.router, "POST", clusterChangeProject+"/storage", `{"size":"4Gi"}`); w.Code != http.StatusBadRequest {
		t.Errorf("got %d, want 400", w.Code)
	}
}

func TestClusterChangesWhileBusyAnswerConflict(t *testing.T) {
	f := newClusterChangeFixture(t)
	f.svc.SetOperationClaimer(busyClaimer{})
	if w := doRequest(f.router, "POST", clusterChangeProject+"/storage", `{"size":"4Gi"}`); w.Code != http.StatusConflict {
		t.Errorf("got %d, want 409", w.Code)
	}
}

// A failure on the platform's side is a 500 that tells the caller nothing
// about the cluster API behind it.
func TestClusterChangeFailuresDoNotLeakTheCause(t *testing.T) {
	f := newClusterChangeFixture(t)
	f.mock.UpdateCRDError = errors.New("etcdserver: leader changed at 10.0.0.7")
	w := doRequest(f.router, "PUT", clusterChangeProject+"/parameters", `{"parameters":{"jit":"off"}}`)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "10.0.0.7") {
		t.Errorf("got %d %s, want a 500 without the cause", w.Code, w.Body.String())
	}
}

func TestTuneParametersAppliesAndAnswersTheSettings(t *testing.T) {
	f := newClusterChangeFixture(t)
	w := doRequest(f.router, "PUT", clusterChangeProject+"/parameters", `{"parameters":{"work_mem":"8MB"}}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"work_mem":"8MB"`) {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	if inst, _ := f.store.FindByProjectID("test-db"); inst.Parameters["work_mem"] != "8MB" {
		t.Errorf("recorded parameters = %v", inst.Parameters)
	}
}

func TestChangeTierAppliesTheOrgsPlan(t *testing.T) {
	f := newClusterChangeFixture(t)
	w := doRequest(f.router, "POST", clusterChangeProject+"/tier", `{"tier":"FREE"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	if f.storageSize(t) != "5Gi" {
		t.Errorf("disk = %s, want the FREE plan's 5Gi", f.storageSize(t))
	}
}

// Studio hides the changes from a caller who may not make them; the server
// still refuses them (route policy), this only says so up front.
func TestGetClusterSettingsSaysWhetherTheCallerMayChangeThem(t *testing.T) {
	f := newClusterChangeFixture(t)
	for _, tc := range []struct {
		name   string
		access *custommw.ProjectAccess
		want   bool
	}{
		{"viewer", &custommw.ProjectAccess{Member: &domain.OrgMember{Role: domain.OrgRoleViewer}}, false},
		{"developer", &custommw.ProjectAccess{Member: &domain.OrgMember{Role: domain.OrgRoleDeveloper}}, false},
		{"admin", &custommw.ProjectAccess{Member: &domain.OrgMember{Role: domain.OrgRoleAdmin}}, true},
		{"platform admin", &custommw.ProjectAccess{PlatformAdmin: true}, true},
		{"no resolved access", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", clusterChangeProject+"/cluster", nil)
			if tc.access != nil {
				req = req.WithContext(custommw.WithProjectAccess(req.Context(), tc.access))
			}
			w := httptest.NewRecorder()
			f.router.ServeHTTP(w, req)
			var got struct {
				CanChange   bool   `json:"canChange"`
				StorageSize string `json:"storageSize"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.StorageSize == "" {
				t.Fatalf("decode %s: %v", w.Body.String(), err)
			}
			if got.CanChange != tc.want {
				t.Errorf("canChange = %v, want %v", got.CanChange, tc.want)
			}
		})
	}
}

// ADR 0041: a MySQL project moves onto its org's plan through the same route;
// the answer is the plan it now runs, and a Standard → Free move is refused
// with the way out (restore into a new project), not a platform error.
func TestChangeTier_MySQL(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: "my-db", OrgID: "org1", DBType: domain.MySQL, Tier: domain.Free,
		Namespace: "org1-my-db", Status: "ACTIVE", MySQLVersion: "8.4.10",
	}); err != nil {
		t.Fatal(err)
	}
	mock := k8s.NewMockClient()
	image, _ := config.MySQLImage("8.4.10")
	cluster, _ := k8s.BuildMySQLCluster(k8s.MySQLClusterOpts{ProjectID: "my-db", Namespace: "org1-my-db", Image: image,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"}})
	if err := mock.ApplyCRD(context.Background(), k8s.MOCOClusterGVR, "org1-my-db", cluster); err != nil {
		t.Fatal(err)
	}
	// The primary takes the statement that stops its wait for absent copies.
	mock.ExecAnswer = func([]string) (string, error) { return "0\n", nil }
	for i := range 3 {
		mock.Capacity.Nodes = append(mock.Capacity.Nodes, k8s.NodeCapacity{
			Name: fmt.Sprintf("node-%d", i), AllocatableCPUMilli: 8000, AllocatableMemBytes: 32 << 30})
	}
	orgs := fakestore.NewOrgs()
	orgs.AddOrg("org1", domain.Standard)
	svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewMySQLProvisioner(mock)), mock)
	svc.SetOrgStore(orgs)
	svc.SetBackgroundRunner(func(func()) {})
	h := NewProvisioningHandler(svc, &adminOrgStore{})
	h.SetInstanceStore(store)
	r := chi.NewRouter()
	r.Post("/api/provision/{projectId}/tier", h.ChangeTier)

	post := func(tier string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/provision/my-db/tier", strings.NewReader(`{"tier":"`+tier+`"}`)))
		return w
	}
	w := post("STANDARD")
	if w.Code != http.StatusOK {
		t.Fatalf("STANDARD: %d %s", w.Code, w.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body["tier"] != "STANDARD" || body["instances"] != float64(1) {
		t.Errorf("answered %v", body)
	}
}

// A read that fails is not "a change that could not be applied" (EXC-684).
func TestClusterSettingsReadFailureDoesNotTalkOfAChange(t *testing.T) {
	f := newClusterChangeFixture(t)
	if err := f.store.Create(&domain.DatabaseInstance{
		ProjectID: "bare-db", OrgID: "org1", DBType: domain.PostgreSQL, Tier: domain.Free,
		Namespace: "org1-bare-db", Status: "ACTIVE", PostgresVersion: "17",
	}); err != nil {
		t.Fatal(err)
	}
	w := doRequest(f.router, "GET", "/api/provision/bare-db/cluster", "")
	if w.Code < 500 {
		t.Fatalf("got %d %s, want a failure", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "change") || !strings.Contains(w.Body.String(), "read") {
		t.Errorf("body = %s", w.Body.String())
	}
}

// EXC-952: PUT /copies changes the count, and answers the settings with it.
func TestSetCopiesGrowsTheClusterAndAnswersTheSettings(t *testing.T) {
	f := newClusterChangeFixture(t)
	f.orgs.AddOrg("org1", domain.Standard)
	f.svc.SetFeatures(features.NewStatic())
	f.mock.Capacity = k8s.ClusterCapacity{Nodes: []k8s.NodeCapacity{
		{Name: "a", AllocatableCPUMilli: 8000, AllocatableMemBytes: 32 << 30},
		{Name: "b", AllocatableCPUMilli: 8000, AllocatableMemBytes: 32 << 30},
		{Name: "c", AllocatableCPUMilli: 8000, AllocatableMemBytes: 32 << 30},
	}}
	w := doRequest(f.router, "PUT", clusterChangeProject+"/copies", `{"copies":3}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"instances":3`) {
		t.Fatalf("got %d: %s", w.Code, w.Body.String())
	}
}

func TestSetCopiesRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		flag       bool
		want       int
	}{
		{"no count", `{}`, true, 400},
		{"unknown field", `{"copies":2,"x":1}`, true, 400},
		{"not an allowed count", `{"copies":4}`, true, 400},
		{"above the plan", `{"copies":3}`, true, 409},
	} {
		f := newClusterChangeFixture(t)
		if tc.flag {
			f.svc.SetFeatures(features.NewStatic())
		}
		if w := doRequest(f.router, "PUT", clusterChangeProject+"/copies", tc.body); w.Code != tc.want {
			t.Errorf("%s: got %d %s, want %d", tc.name, w.Code, w.Body.String(), tc.want)
		}
		if f.storageSize(t) != "2Gi" {
			t.Errorf("%s: a refusal changed the cluster", tc.name)
		}
	}
}

// The write pause is a refusal the caller can fix by repeating the request.
func TestWritePauseRefusalIsAConflictThatNamesTheFlag(t *testing.T) {
	w := httptest.NewRecorder()
	writeClusterChangeError(w, "p1", "copies change", fmt.Errorf("wrapped: %w", service.ErrWritePauseNotAccepted))
	// The whole sentence: it ends with what to do.
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), service.ErrWritePauseNotAccepted.Error()) {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

func TestAnUnpreparedPrimaryRefusesTheGrowthAndSaysNothingChanged(t *testing.T) {
	w := httptest.NewRecorder()
	writeClusterChangeError(w, "p1", "copies change", service.ErrCopiesNotPrepared)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "nothing was changed") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

// Postgres grows without a pause, so the field is accepted and changes nothing there.
func TestSetCopiesTakesAcceptWritePause(t *testing.T) {
	f := newClusterChangeFixture(t)
	f.orgs.AddOrg("org1", domain.Standard)
	f.svc.SetFeatures(features.NewStatic())
	f.mock.Capacity = k8s.ClusterCapacity{Nodes: []k8s.NodeCapacity{
		{Name: "a", AllocatableCPUMilli: 8000, AllocatableMemBytes: 32 << 30},
		{Name: "b", AllocatableCPUMilli: 8000, AllocatableMemBytes: 32 << 30},
		{Name: "c", AllocatableCPUMilli: 8000, AllocatableMemBytes: 32 << 30},
	}}
	w := doRequest(f.router, "PUT", clusterChangeProject+"/copies", `{"copies":3,"acceptWritePause":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d: %s", w.Code, w.Body.String())
	}
}

// The flag must travel from the body to the service: without it a MySQL database cannot grow.
func TestSetCopies_MySQLGrowsOnlyWhenTheBodyAcceptsTheWritePause(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: "my-db", OrgID: "org1", DBType: domain.MySQL, Tier: domain.Standard,
		Namespace: "org1-my-db", Status: "ACTIVE", MySQLVersion: "8.4.10",
	}); err != nil {
		t.Fatal(err)
	}
	mock := k8s.NewMockClient()
	image, _ := config.MySQLImage("8.4.10")
	cluster, _ := k8s.BuildMySQLCluster(k8s.MySQLClusterOpts{ProjectID: "my-db", Namespace: "org1-my-db", Image: image,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"}})
	if err := mock.ApplyCRD(context.Background(), k8s.MOCOClusterGVR, "org1-my-db", cluster); err != nil {
		t.Fatal(err)
	}
	// The primary takes the statement that stops its wait for absent copies.
	mock.ExecAnswer = func([]string) (string, error) { return "0\n", nil }
	for i := range 3 {
		mock.Capacity.Nodes = append(mock.Capacity.Nodes, k8s.NodeCapacity{
			Name: fmt.Sprintf("node-%d", i), AllocatableCPUMilli: 8000, AllocatableMemBytes: 32 << 30})
	}
	orgs := fakestore.NewOrgs()
	orgs.AddOrg("org1", domain.Standard)
	svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewMySQLProvisioner(mock)), mock)
	svc.SetOrgStore(orgs)
	svc.SetFeatures(features.NewStatic())
	svc.SetBackgroundRunner(func(func()) {})
	h := NewProvisioningHandler(svc, &adminOrgStore{})
	h.SetInstanceStore(store)
	r := chi.NewRouter()
	r.Put("/api/provision/{projectId}/copies", h.SetCopies)

	refused := doRequest(r, "PUT", "/api/provision/my-db/copies", `{"copies":3}`)
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "acceptWritePause") {
		t.Fatalf("without the flag: got %d %s", refused.Code, refused.Body.String())
	}
	if replicas := mysqlReplicas(mock, "my-db"); replicas != 1 {
		t.Fatalf("a refused growth left %d replicas, want 1", replicas)
	}
	accepted := doRequest(r, "PUT", "/api/provision/my-db/copies", `{"copies":3,"acceptWritePause":true}`)
	if accepted.Code != http.StatusOK {
		t.Fatalf("with the flag: got %d %s", accepted.Code, accepted.Body.String())
	}
	if replicas := mysqlReplicas(mock, "my-db"); replicas != 3 {
		t.Errorf("replicas = %d, want 3", replicas)
	}
}

// mysqlReplicas reads spec.replicas of the project's MOCO cluster in org1.
func mysqlReplicas(mock *k8s.MockClient, projectID string) int64 {
	cluster := mock.CRDs["org1-"+projectID+"/"+k8s.MySQLClusterName(domain.NewInfraNames(projectID))]
	replicas, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "replicas")
	return replicas
}

// A server without the disk room is the caller's conflict, with the reason said (EXC-1056); an unreadable report is ours.
func TestClusterChangeStatus_DiskRoom(t *testing.T) {
	if got := clusterChangeStatus(fmt.Errorf("%w: growing to 80Gi", service.ErrDiskRoomShort)); got != http.StatusConflict {
		t.Errorf("a server short of disk room: %d, want 409", got)
	}
	if got := clusterChangeStatus(fmt.Errorf("%w: 1 of the 3 instances would find a node", service.ErrPlanDoesNotFit)); got != http.StatusConflict {
		t.Errorf("copies with a server short of disk: %d, want 409", got)
	}
	if got := clusterChangeStatus(fmt.Errorf("%w: read failed", service.ErrNodePlacementUnknown)); got != http.StatusServiceUnavailable {
		t.Errorf("an unreadable report: %d, want 503", got)
	}
}
