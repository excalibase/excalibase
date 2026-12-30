package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/objectcreds"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1420: an agent adds a project's databases through the real MCP server, add route and add service.

const addOrg = "org-1"

var errAddVaultEmpty = errors.New("secret not found")

type addVault struct{ data map[string]map[string]string }

func (v *addVault) Get(path string) (map[string]string, error) {
	if record, ok := v.data[path]; ok {
		return record, nil
	}
	return nil, errAddVaultEmpty
}
func (v *addVault) Put(path string, record map[string]string) error {
	v.data[path] = record
	return nil
}
func (v *addVault) Delete(path string) error         { delete(v.data, path); return nil }
func (v *addVault) DeletePrefix(string) (int, error) { return 0, nil }
func (v *addVault) List(string) ([]string, error)    { return nil, nil }
func (v *addVault) Sealed() bool                     { return false }
func (v *addVault) GetPublicKey() (string, error)    { return "", nil }
func (v *addVault) PutIfAbsent(path string, record map[string]string) (bool, error) {
	if _, ok := v.data[path]; ok {
		return false, nil
	}
	v.data[path] = record
	return true, nil
}

type addMinter struct{}

func (addMinter) Mint(_ context.Context, _ objectcreds.Parent, scope objectcreds.Scope) (objectcreds.Credentials, error) {
	return objectcreds.Credentials{AccessKeyID: "t", SecretAccessKey: "t", SessionToken: "t", ExpiresAt: time.Now().Add(scope.TTL)}, nil
}

type addObjects struct{}

func (addObjects) ListKeys(context.Context, string, string, string, int32) ([]string, string, error) {
	return nil, "", nil
}
func (addObjects) DeleteKeys(context.Context, string, []string) error { return nil }

type addWorld struct {
	svc      *service.ProvisioningService
	store    *storage.FileSystemStore
	projects *fakestore.Projects
	mock     *k8s.MockClient
	router   chi.Router
}

func newAddWorld(t *testing.T, role string, tier domain.TierType) *addWorld {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mock := k8s.NewMockClient()
	mock.WildcardPodReady = true
	mock.AutoReconcileClusters = true
	mock.WildcardSecret = map[string][]byte{"username": []byte("app"), "password": []byte("testpassword123"), "dbname": []byte("app")}
	orgs := fakestore.NewOrgs()
	orgs.AddOrg(addOrg, tier)
	orgs.AddMember(addOrg, testUserID, role)
	orgs.AddOrg("org-other", tier)
	projects := fakestore.NewProjects()
	linked := fakestore.LinkedContainers{Projects: projects, Instances: store}
	svc := service.NewProvisioningService(
		fakestore.LinkedInstances{FileSystemStore: store, Containers: projects, Mirror: new(bool)},
		provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, ""), provisioner.NewMySQLProvisioner(mock)), mock)
	if err := svc.SetBackupDefaults(&service.BackupDefaults{AccessKeyID: "k", SecretAccessKey: "s", Endpoint: "https://backups.example.test", Bucket: "backups"}); err != nil {
		t.Fatal(err)
	}
	issuer, err := service.NewBackupCredentialIssuer(service.BackupCredentialIssuerConfig{
		Minter:    addMinter{},
		OpenStore: func(context.Context, *domain.S3Credentials) (service.ObjectDeleter, error) { return addObjects{}, nil },
		TTL:       12 * time.Hour,
		SourceTTL: 2 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetBackupCredentials(issuer)
	svc.SetVault(&addVault{data: map[string]map[string]string{}})
	svc.SetOrgStore(orgs)
	svc.SetContainerStore(linked)
	svc.SetBackgroundRunner(func(build func()) { build() })
	containers := handler.NewContainerProjectHandler(linked, orgs, func(context.Context, string) (int, error) { return 0, nil })
	containers.SetDatabaseAdder(handler.NewProvisioningHandler(svc, orgs))
	router := chi.NewRouter()
	router.Post("/api/projects/{projectId}/databases", containers.AddDatabase)
	router.Get("/api/projects/{projectId}/services", containers.Services)
	return &addWorld{svc: svc, store: store, projects: projects, mock: mock, router: router}
}

// project makes an empty project of an org, as POST /api/projects does.
func (w *addWorld) project(t *testing.T, orgID string) string {
	t.Helper()
	ctx := context.Background()
	project := &domain.Project{OrgID: orgID, OwnerID: testUserID, Name: "shop", Status: domain.ProjectActive}
	err := w.projects.WithV2Writer(ctx, func(writer storage.ProjectWriter) error {
		if err := writer.CreateProject(ctx, project); err != nil {
			return err
		}
		project.Namespace = orgID + "-" + project.ID
		return writer.UpdateProject(ctx, project)
	})
	if err != nil {
		t.Fatal(err)
	}
	return project.ID
}

// placeholderProject is a project made without a database: it holds the placeholder the first database fills.
func (w *addWorld) placeholderProject(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	made, err := w.svc.Provision(ctx, domain.ProvisioningRequest{ProjectName: "shop", OrgID: addOrg, OwnerID: testUserID, NoDatabase: true})
	if err != nil {
		t.Fatal(err)
	}
	container := w.project(t, addOrg)
	row, err := w.store.FindByProjectID(made.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	err = w.projects.WithV2Writer(ctx, func(writer storage.ProjectWriter) error {
		return writer.InsertDatabase(ctx, row, container)
	})
	if err != nil {
		t.Fatal(err)
	}
	return container
}

func (w *addWorld) agent(t *testing.T) func(map[string]any) (string, bool) {
	t.Helper()
	settings := testSettings
	settings.Offered = func(string) bool { return true }
	cs := sessionWith(t, w.router, &recordingAudit{}, writeCaller(), settings)
	return func(args map[string]any) (string, bool) {
		t.Helper()
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "add_project_database", Arguments: args})
		if err != nil {
			return err.Error(), false
		}
		w.settle(t, args["project_id"].(string))
		raw, _ := json.Marshal(res.Content)
		return string(raw), !res.IsError
	}
}

// settle drops the in-memory store's placeholder mark from a row that holds a database now. The platform store
// reads the mark from the row itself, so it has no such second copy.
func (w *addWorld) settle(t *testing.T, container string) {
	t.Helper()
	services, err := w.projects.ServicesOfProject(context.Background(), container)
	if err != nil {
		t.Fatal(err)
	}
	for _, held := range services {
		if row, err := w.store.FindByProjectID(held.ID); err == nil && row != nil && !row.NoDatabase {
			w.projects.Hold(held.ID, container, false)
		}
	}
}

// databases is the names of the project's databases that are really there.
func (w *addWorld) databases(t *testing.T, container string) []string {
	t.Helper()
	services, err := w.projects.ServicesOfProject(context.Background(), container)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, held := range services {
		if row, err := w.store.FindByProjectID(held.ID); err == nil && row != nil && !row.NoDatabase {
			names = append(names, row.ProjectName)
		}
	}
	slices.Sort(names)
	return names
}

func postgresAdd(container string, name ...string) map[string]any {
	args := map[string]any{"project_id": container, "database_type": "POSTGRESQL", "postgres_version": "17"}
	if len(name) > 0 {
		args["name"] = name[0]
	}
	return args
}

func projectKinds(t *testing.T, w *addWorld) map[string]string {
	t.Helper()
	return map[string]string{"an empty project": w.project(t, addOrg), "a project made without a database": w.placeholderProject(t)}
}

func TestAnAgentAddsTheFirstDatabaseWithoutANameAndTheSecondWithOne(t *testing.T) {
	w := newAddWorld(t, domain.OrgRoleAdmin, domain.Standard)
	add := w.agent(t)
	for kind, container := range projectKinds(t, w) {
		if said, ok := add(postgresAdd(container)); !ok {
			t.Fatalf("%s: the first database, no name: %s", kind, said)
		}
		if said, ok := add(postgresAdd(container, "ledger")); !ok {
			t.Fatalf("%s: the second database: %s", kind, said)
		}
		if said, ok := add(postgresAdd(container, "audit")); !ok {
			t.Fatalf("%s: the third database: %s", kind, said)
		}
		if got := w.databases(t, container); !slices.Equal(got, []string{"audit", "ledger", "shop"}) {
			t.Errorf("%s: databases %v", kind, got)
		}
	}
}

// MySQL has a default version, so the agent names none. The add is answered on admission, so the build is not
// run here: the in-memory cluster has no MySQL operator to finish it.
func TestAnAgentAddsAMySQLFirstDatabaseWithoutANameOrAVersion(t *testing.T) {
	w := newAddWorld(t, domain.OrgRoleAdmin, domain.Standard)
	add := w.agent(t)
	kinds := projectKinds(t, w)
	w.svc.SetBackgroundRunner(func(func()) {})
	for kind, container := range kinds {
		if said, ok := add(map[string]any{"project_id": container, "database_type": "MYSQL"}); !ok {
			t.Errorf("%s: %s", kind, said)
		}
	}
}

func TestAnEmptyNameForTheFirstDatabaseIsNoName(t *testing.T) {
	w := newAddWorld(t, domain.OrgRoleAdmin, domain.Standard)
	add := w.agent(t)
	for kind, container := range projectKinds(t, w) {
		if said, ok := add(postgresAdd(container, "")); !ok {
			t.Errorf("%s: %s", kind, said)
		}
	}
}

func TestANameGivenForTheFirstDatabaseSaysWhatToDo(t *testing.T) {
	w := newAddWorld(t, domain.OrgRoleAdmin, domain.Standard)
	add := w.agent(t)
	container := w.placeholderProject(t)
	for _, engine := range []string{"POSTGRESQL", "MYSQL"} {
		args := map[string]any{"project_id": container, "database_type": engine, "name": "main"}
		if engine == "POSTGRESQL" {
			args["postgres_version"] = "17"
		}
		said, ok := add(args)
		if ok || !strings.Contains(said, "add it again without a name") {
			t.Errorf("%s: ok=%v %s", engine, ok, said)
		}
	}
	if got := w.databases(t, container); len(got) != 0 {
		t.Fatalf("a refused add left %v", got)
	}
	if said, ok := add(postgresAdd(container)); !ok {
		t.Fatalf("doing what the answer says: %s", said)
	}
}

// An answer that never arrived is followed by the same call again: it must not make a second database.
func TestTheSameFirstAddAgainDoesNotMakeASecondDatabase(t *testing.T) {
	w := newAddWorld(t, domain.OrgRoleAdmin, domain.Standard)
	add := w.agent(t)
	for kind, container := range projectKinds(t, w) {
		if said, ok := add(postgresAdd(container)); !ok {
			t.Fatalf("%s: %s", kind, said)
		}
		said, ok := add(postgresAdd(container))
		if ok || !strings.Contains(said, "needs a name of its own") {
			t.Errorf("%s: ok=%v %s", kind, ok, said)
		}
		if got := w.databases(t, container); len(got) != 1 {
			t.Errorf("%s: databases %v, want one", kind, got)
		}
	}
}

func TestADeletedFirstDatabaseCanBeAddedAgainWithoutAName(t *testing.T) {
	w := newAddWorld(t, domain.OrgRoleAdmin, domain.Standard)
	add := w.agent(t)
	container := w.project(t, addOrg)
	if said, ok := add(postgresAdd(container)); !ok {
		t.Fatal(said)
	}
	services, _ := w.projects.ServicesOfProject(context.Background(), container)
	if err := w.store.Delete(services[0].ID); err != nil {
		t.Fatal(err)
	}
	w.projects.Forget(services[0].ID)
	if said, ok := add(postgresAdd(container)); !ok {
		t.Fatalf("again: %s", said)
	}
}

func TestAnOddOrTakenNameIsRefusedAndAddsNothing(t *testing.T) {
	w := newAddWorld(t, domain.OrgRoleAdmin, domain.Standard)
	add := w.agent(t)
	container := w.project(t, addOrg)
	if said, ok := add(postgresAdd(container)); !ok {
		t.Fatal(said)
	}
	for _, name := range []string{"shop", "SHOP", "a/b", "<b>x</b>", " ledger ", "a\nb", strings.Repeat("x", 64), strings.Repeat("x", 1<<20)} {
		if _, ok := add(postgresAdd(container, name)); ok {
			t.Errorf("name %.20q was taken", name)
		}
	}
	if got := w.databases(t, container); len(got) != 1 {
		t.Errorf("databases %v", got)
	}
}

func TestAViewerAndAnotherOrgsProjectAreRefused(t *testing.T) {
	viewer := newAddWorld(t, domain.OrgRoleViewer, domain.Standard)
	container := viewer.project(t, addOrg)
	if said, ok := viewer.agent(t)(postgresAdd(container)); ok {
		t.Errorf("a viewer added a database: %s", said)
	}
	admin := newAddWorld(t, domain.OrgRoleAdmin, domain.Standard)
	foreign := admin.project(t, "org-other")
	said, ok := admin.agent(t)(postgresAdd(foreign))
	if ok || !strings.Contains(said, "HTTP 404") {
		t.Errorf("another org's project: ok=%v %s", ok, said)
	}
	if len(viewer.databases(t, container))+len(admin.databases(t, foreign)) != 0 {
		t.Error("a refused add made a database")
	}
}

func TestAFullClusterAnswersTheReason(t *testing.T) {
	w := newAddWorld(t, domain.OrgRoleAdmin, domain.Free)
	w.mock.Capacity = k8s.ClusterCapacity{AllocatableCPUMilli: 1560, RequestedCPUMilli: 1400,
		AllocatableMemBytes: 8 << 30, RequestedMemBytes: 1 << 30, AllocatablePods: 50, Pods: 5}
	container := w.project(t, addOrg)
	said, ok := w.agent(t)(postgresAdd(container))
	if ok || !strings.Contains(said, domain.NoRoom("a new database on the free plan")) {
		t.Errorf("ok=%v %s", ok, said)
	}
	if got := w.databases(t, container); len(got) != 0 {
		t.Errorf("databases %v", got)
	}
}

// fullPlan refuses the write of a new database as the platform store does when the plan has no room for it.
type fullPlan struct{ storage.ProjectWriteStore }

func (fullPlan) WithV2Writer(context.Context, func(storage.ProjectWriter) error) error {
	return &planbudget.Refusal{Dimension: "CPU"}
}

func TestAFullPlanAnswersTheReason(t *testing.T) {
	w := newAddWorld(t, domain.OrgRoleAdmin, domain.Free)
	container := w.project(t, addOrg)
	w.svc.SetContainerStore(fullPlan{fakestore.LinkedContainers{Projects: w.projects, Instances: w.store}})
	said, ok := w.agent(t)(postgresAdd(container))
	if ok || !strings.Contains(said, "plan") {
		t.Errorf("ok=%v %s", ok, said)
	}
	if got := w.databases(t, container); len(got) != 0 {
		t.Errorf("databases %v", got)
	}
}

func TestAnAddWhoseServerNeverAnswersEndsWithTheClientsDeadline(t *testing.T) {
	routes := chi.NewRouter()
	release := make(chan struct{})
	defer close(release)
	routes.Post("/api/projects/{projectId}/databases", func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), testSettings)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan bool, 1)
	go func() {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "add_project_database", Arguments: postgresAdd(testContainer, "ledger")})
		done <- err == nil && !res.IsError
	}()
	select {
	case succeeded := <-done:
		if succeeded {
			t.Error("a call that was never answered reported success")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call did not end")
	}
}

func listedAddTool(t *testing.T) *mcp.Tool {
	t.Helper()
	settings := testSettings
	settings.Offered = func(string) bool { return true }
	cs := sessionWith(t, newFakeRoutes(), &recordingAudit{}, writeCaller(), settings)
	for listed, err := range cs.Tools(context.Background(), &mcp.ListToolsParams{}) {
		if err != nil {
			t.Fatal(err)
		}
		if listed.Name == "add_project_database" {
			return listed
		}
	}
	t.Fatal("add_project_database is not offered")
	return nil
}

// What the tool says is all an agent has: it must not leave out what the server demands.
func TestTheAddToolSaysWhenANameAndAVersionAreNeeded(t *testing.T) {
	tool := listedAddTool(t)
	var schema struct {
		Required   []string
		Properties map[string]struct{ Description string }
	}
	raw, _ := json.Marshal(tool.InputSchema)
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(schema.Required, []string{"database_type"}) {
		t.Errorf("required = %v", schema.Required)
	}
	for field, says := range map[string][]string{
		"name":             {"leave it out", "NO_DATABASE"},
		"postgres_version": {"required for POSTGRESQL", "leave it out for MYSQL"},
	} {
		for _, phrase := range says {
			if !strings.Contains(schema.Properties[field].Description, phrase) {
				t.Errorf("%s does not say %q: %s", field, phrase, schema.Properties[field].Description)
			}
		}
	}
	if strings.Contains(schema.Properties["postgres_version"].Description, "default") {
		t.Error("the platform has no default Postgres version, and the tool promises one")
	}
	for _, major := range config.PostgresMajors() {
		if !strings.Contains(tool.Description, major) {
			t.Errorf("the description does not name Postgres %s", major)
		}
	}
	if !strings.Contains(tool.Description, "list_project_services before calling again") {
		t.Error("the description does not say what to do when a call gets no answer")
	}
}
