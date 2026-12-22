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

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
)

// orgLimitRefusal is the exact text a caller at their project limit is given by a store that cannot name the
// projects holding the slots. It names the limit, and nothing about the organisation or the plan's internals.
const orgLimitRefusal = "Your plan allows 1 project and it is in use; delete one to free a slot, or move to a larger plan"

// orgLimitRefusalHead is what every such refusal starts with, named holders or not.
const orgLimitRefusalHead = "Your plan allows 1 project and it is in use"

// unlimitedCapacity is the capacity checker for restore tests whose subject is
// not the organisation's project limit.
type unlimitedCapacity struct{}

func (unlimitedCapacity) EnsureOrgCanTakeProject(context.Context, string) error {
	return nil
}

// brokenInstanceStore cannot register anything, standing in for a platform
// database that is down.
type brokenInstanceStore struct {
	*inMemoryInstanceStore
}

func (brokenInstanceStore) CreateWithinOrgLimit(*domain.DatabaseInstance, int) error {
	return errors.New("pq: could not connect to server: platform-db:5432")
}

func provisionRouter(t *testing.T, store storage.InstanceStore) chi.Router {
	t.Helper()
	mock := k8s.NewMockClient()
	mock.WildcardPodReady = true
	return provisionRouterOn(t, store, mock)
}

func provisionRouterOn(t *testing.T, store storage.InstanceStore, mock *k8s.MockClient) chi.Router {
	t.Helper()
	orgs := fakestore.NewOrgs()
	for _, id := range []string{"org1", "org-secret", "org-full"} {
		orgs.AddOrg(id, domain.Free)
	}
	return provisionRouterWithOrgs(t, store, mock, orgs)
}

func provisionRouterWithOrgs(t *testing.T, store storage.InstanceStore, mock *k8s.MockClient, orgs storage.OrgStore) chi.Router {
	t.Helper()
	svc := service.NewProvisioningService(store,
		provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, "")), mock)
	withBackupTarget(t, svc)
	svc.SetOrgStore(orgs)
	h := NewProvisioningHandler(svc, nil)

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			// A platform service principal: it is the platform role on a capability
			// token that skips the org-membership check (a human admin does not).
			ctx := auth.SetUser(req.Context(), &domain.User{ID: "test-admin", Role: "platform_admin", Active: true})
			ctx = auth.SetToken(ctx, &domain.AccessToken{Permissions: []string{"projects:create"}})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Post(testProvisionPath, h.Provision)
	return r
}

// A full organisation is a conflict with the caller's current state, not a
// malformed request: 409, with the fixed refusal as the whole message.
func TestProvision_OrgAtItsLimitAnswers409(t *testing.T) {
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{
		"proj-held00001": {ProjectID: "proj-held00001", OrgID: "org-secret", Tier: domain.Free, Status: "ACTIVE"},
	}}
	r := provisionRouter(t, store)

	w := doRequest(r, "POST", testProvisionPath,
		`{"projectName":"second","orgId":"org-secret","databaseType":"POSTGRESQL","postgresVersion":"17"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status: got %d, want 409; body %s", w.Code, w.Body.String())
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Error != orgLimitRefusal {
		t.Fatalf("body: got %q, want %q", body.Error, orgLimitRefusal)
	}
	if strings.Contains(w.Body.String(), "org-secret") {
		t.Fatalf("the response must not echo the organisation id: %s", w.Body.String())
	}
}

// The organisation's limit is what the caller can act on, so it is the answer
// they get — a full cluster must not turn their 409 into a 400 about capacity
// they are not asking for. The limit is therefore resolved before anything
// about the cluster is looked at.
func TestProvision_OrgAtItsLimitAnswers409EvenOnAFullCluster(t *testing.T) {
	mock := k8s.NewMockClient()
	mock.WildcardPodReady = true
	// Every milli of the cluster is already requested: a provision that got
	// as far as the capacity check would be refused 400.
	mock.Capacity = k8s.ClusterCapacity{
		AllocatableCPUMilli: 2000, AllocatableMemBytes: 4 << 30,
		RequestedCPUMilli: 2000, RequestedMemBytes: 4 << 30,
	}
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{
		"proj-held00002": {ProjectID: "proj-held00002", OrgID: "org-full", Tier: domain.Free, Status: "ACTIVE"},
	}}
	r := provisionRouterOn(t, store, mock)

	w := doRequest(r, "POST", testProvisionPath,
		`{"projectName":"second","orgId":"org-full","databaseType":"POSTGRESQL","postgresVersion":"17"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status: got %d, want 409; body %s", w.Code, w.Body.String())
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Error != orgLimitRefusal {
		t.Fatalf("body: got %q, want %q", body.Error, orgLimitRefusal)
	}
}

// A platform database that cannot answer is a server failure, and the caller
// is told nothing about it.
func TestProvision_StoreFailureAnswers500WithoutInternals(t *testing.T) {
	store := brokenInstanceStore{inMemoryInstanceStore: &inMemoryInstanceStore{
		insts: map[string]*domain.DatabaseInstance{},
	}}
	r := provisionRouter(t, store)

	w := doRequest(r, "POST", testProvisionPath,
		`{"projectName":"unlucky","orgId":"org1","databaseType":"POSTGRESQL","postgresVersion":"17"}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status: got %d, want 500; body %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "platform-db") || strings.Contains(w.Body.String(), "pq:") {
		t.Fatalf("the response leaks the store failure: %s", w.Body.String())
	}
	if len(store.insts) != 0 {
		t.Fatalf("nothing may be created: %v", store.insts)
	}
}

// A restore creates a project, so a full organisation is refused the same way
// — before the restore is even submitted.
func TestRestore_OrgAtItsLimitAnswers409(t *testing.T) {
	r, store, _ := fullRouter(t)
	// The org is on FREE, which allows one project, and this is it. The
	// source's own ENTERPRISE tier is stale and must not be used.
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: "proj-onlyone01", OrgID: "org-free", DBType: domain.PostgreSQL,
		Tier: domain.Enterprise, Namespace: "org-free-proj-onlyone01", Status: "ACTIVE",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	w := doRequest(r, "POST", "/api/provision/proj-onlyone01/backup/restore", `{"backupId":"bk-1","newProjectName":"recovered"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status: got %d, want 409; body %s", w.Code, w.Body.String())
	}
	var body struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	// The refusal names the limit and the restore the plan still allows.
	if !strings.HasPrefix(body.Error, orgLimitRefusalHead) || !strings.Contains(body.Error, "restore into this project instead") {
		t.Fatalf("body: got %q, want %q and the in-place offer", body.Error, orgLimitRefusalHead)
	}
	if body.Code != "project_limit_reached" {
		t.Fatalf("code: got %q", body.Code)
	}
}

// An organisation whose plan cannot be read fails the restore, whatever the
// source project's own tier, and the caller is told nothing beyond that.
func TestRestore_UnresolvableTierAnswers500(t *testing.T) {
	r, store, _ := fullRouter(t)
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: "proj-notier001", OrgID: "org-notier", DBType: domain.PostgreSQL,
		Tier: domain.Free, Namespace: "org-notier-proj-notier001", Status: "ACTIVE",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	w := doRequest(r, "POST", "/api/provision/proj-notier001/backup/restore", `{"newProjectName":"recovered"}`)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "PLATINUM") {
		t.Fatalf("status: got %d, want 500 without the org record; body %s", w.Code, w.Body.String())
	}
}

// The request has no say in the tier: a body naming another plan than the
// org's is refused (EXC-555) and nothing is created; the org decides.
func TestProvision_FreeOrgAskingForEnterpriseIsRefused(t *testing.T) {
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}}
	mock := k8s.NewMockClient()
	mock.WildcardPodReady = true
	r := provisionRouterOn(t, store, mock)

	w := doRequest(r, "POST", testProvisionPath,
		`{"projectName":"first","orgId":"org1","databaseType":"POSTGRESQL","tier":"ENTERPRISE","postgresVersion":"17"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "organization (FREE)") {
		t.Fatalf("got %d; body %s, want 400 naming the org's plan", w.Code, w.Body.String())
	}
	if len(store.insts) != 0 {
		t.Fatalf("a project was created: %v", store.insts)
	}
}

// An organisation whose plan cannot be read is a server fault: 500, with no
// detail about what was wrong with the record.
func TestProvision_UnreadableOrgTierAnswers500WithoutInternals(t *testing.T) {
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}}
	orgs := fakestore.NewOrgs()
	orgs.AddOrg("org-odd", "PLATINUM")
	r := provisionRouterWithOrgs(t, store, k8s.NewMockClient(), orgs)

	w := doRequest(r, "POST", testProvisionPath,
		`{"projectName":"p","orgId":"org-odd","databaseType":"POSTGRESQL","postgresVersion":"17"}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status: got %d, want 500; body %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "PLATINUM") {
		t.Fatalf("the response leaks the org record: %s", w.Body.String())
	}
	if len(store.insts) != 0 {
		t.Fatalf("nothing may be created: %v", store.insts)
	}
}

func (unlimitedCapacity) RequireRestoreDiskFits(context.Context, *domain.DatabaseInstance) error {
	return nil
}

// tooSmallPlan refuses every restore's disk, as a target plan smaller than the
// source's recorded disk does.
type tooSmallPlan struct{ unlimitedCapacity }

func (tooSmallPlan) RequireRestoreDiskFits(context.Context, *domain.DatabaseInstance) error {
	return fmt.Errorf("%w: the FREE plan allows up to 5Gi and the source's disk is 80Gi", service.ErrRestoreDiskAbovePlan)
}

// A source whose disk the target plan cannot hold is refused at submission,
// before a project id is allocated or a job is filed (EXC-492).
func TestRestoreOfADiskLargerThanThePlanIsAConflict(t *testing.T) {
	dir := t.TempDir()
	store, _ := storage.NewFileSystemStore(dir)
	backupSvc := service.NewBackupService(store, k8s.NewMockClient(), dir, testBackupStorage())
	backupSvc.SetBackupCredentials(testBackupCredentials(t))
	backupSvc.SetOrgProjectCapacity(tooSmallPlan{})
	store.Create(&domain.DatabaseInstance{ProjectID: "p1", OrgID: "o", DeploymentMode: domain.ModeK8s, Status: "ACTIVE", StorageSize: "80Gi"})
	jobs := &fakeRestoreJobStoreForHandler{}
	h := NewBackupHandler(backupSvc)
	h.SetRestoreOrchestrator(service.NewRestoreOrchestrator(service.RestoreOrchestratorConfig{Jobs: jobs, Slots: unmeteredSlots{}}))
	r := chi.NewRouter()
	r.Route("/api/provision/{projectId}/backup", func(r chi.Router) { h.Routes(r) })

	req := httptest.NewRequest("POST", "/api/provision/p1/backup/restore", strings.NewReader(`{"newProjectName":"dst"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "80Gi") {
		t.Fatalf("got %d %s, want 409 naming the disk", w.Code, w.Body.String())
	}
	all, _ := store.FindAll()
	if len(all) != 1 {
		t.Errorf("%d projects registered, want only the source", len(all))
	}
}

// freePlanSlots is the Free plan's single project.
type freePlanSlots struct{}

func (freePlanSlots) OrgProjectLimit(context.Context, string) (int, domain.TierType, error) {
	return 1, domain.Free, nil
}

// EXC-639: the last slot can be taken between the early check and the moment
// the restore takes it. The caller is told it is the project limit, with the
// code the Studio offers the in-place restore on, and no job is filed.
func TestRestoreThatLosesTheLastSlotAtSubmissionIsTheProjectLimit(t *testing.T) {
	dir := t.TempDir()
	store, _ := storage.NewFileSystemStore(dir)
	backupSvc := service.NewBackupService(store, k8s.NewMockClient(), dir, testBackupStorage())
	backupSvc.SetBackupCredentials(testBackupCredentials(t))
	backupSvc.SetOrgProjectCapacity(unlimitedCapacity{})
	store.Create(&domain.DatabaseInstance{ProjectID: "p1", OrgID: "o", DeploymentMode: domain.ModeK8s, Status: "ACTIVE"})
	jobs := &fakeRestoreJobStoreForHandler{full: true}
	h := NewBackupHandler(backupSvc)
	h.SetRestoreOrchestrator(service.NewRestoreOrchestrator(service.RestoreOrchestratorConfig{Jobs: jobs, Slots: freePlanSlots{}}))
	r := chi.NewRouter()
	r.Route("/api/provision/{projectId}/backup", func(r chi.Router) { h.Routes(r) })

	req := httptest.NewRequest("POST", "/api/provision/p1/backup/restore", strings.NewReader(`{"newProjectName":"dst"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), orgLimitRefusalHead) {
		t.Fatalf("got %d %s, want 409 naming the limit", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"code":"project_limit_reached"`) {
		t.Errorf("the refusal must carry the limit code: %s", w.Body.String())
	}
	if len(jobs.jobs) != 0 {
		t.Errorf("a refused restore filed jobs: %v", jobs.jobs)
	}
}

// EXC-757: a human platform admin is a customer when creating a project. Only
// an org they belong to (as owner or admin) takes it.
func TestProvision_HumanPlatformAdminCannotCreateInAnotherCustomersOrg(t *testing.T) {
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}}
	orgs := fakestore.NewOrgs()
	orgs.AddOrg("org-foreign", domain.Free)
	orgs.AddMember("org-foreign", "someone-else", domain.OrgRoleOwner)
	svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(k8s.NewMockClient(), "")), k8s.NewMockClient())
	svc.SetOrgStore(orgs)
	h := NewProvisioningHandler(svc, orgs)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "boss", Role: "platform_admin", Active: true})))
		})
	})
	r.Post(testProvisionPath, h.Provision)
	w := doRequest(r, "POST", testProvisionPath, `{"projectName":"p-foreign","orgId":"org-foreign","databaseType":"POSTGRESQL","postgresVersion":"17"}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403; body %s", w.Code, w.Body.String())
	}
	if got, _ := store.FindByProjectID("p-foreign"); got != nil {
		t.Fatal("a project was created in another customer's org")
	}
}
