package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-943: POST /api/projects/{prj}/databases adds a database to a project made empty.

type containerAddFixture struct {
	router   chi.Router
	projects *fakestore.Projects
	store    *storage.FileSystemStore
	mock     *k8s.MockClient
	builds   []func()
	role     string
	flags    *switchedFlags
}

// switchedFlags is a feature set a test turns on part-way.
type switchedFlags struct{ on map[features.Feature]bool }

func (s *switchedFlags) Enabled(_ context.Context, feature features.Feature) bool {
	return s.on[feature]
}

func newContainerAddFixture(t *testing.T, role string) *containerAddFixture {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mock := k8s.NewMockClient()
	mock.WildcardPodReady = true
	mock.AutoReconcileClusters = true
	orgs := fakestore.NewOrgs()
	orgs.AddOrg(containerOrg, domain.Free)
	orgs.AddMember(containerOrg, containerUser, role)
	projects := fakestore.NewProjects()
	linked := fakestore.LinkedContainers{Projects: projects, Instances: store}
	svc := service.NewProvisioningService(fakestore.LinkedInstances{FileSystemStore: store, Containers: projects}, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, "")), mock)
	withBackupTarget(t, svc)
	svc.SetVault(newFakeVault())
	svc.SetOrgStore(orgs)
	svc.SetContainerStore(linked)
	creds := &domain.S3Credentials{AccessKeyID: "k", SecretAccessKey: "s", Bucket: "b"}
	svc.SetBackupPurger(service.NewBackupPurger(service.StaticBackupStorage(creds), "backups/",
		func(context.Context, *domain.S3Credentials) (service.ObjectDeleter, error) { return emptyStore{}, nil }))
	flags := &switchedFlags{}
	svc.SetFeatures(flags)
	f := &containerAddFixture{projects: projects, store: store, mock: mock, role: role, flags: flags}
	svc.SetBackgroundRunner(func(build func()) { f.builds = append(f.builds, build) })
	databases := NewProvisioningHandler(svc, &adminOrgStore{})
	h := NewContainerProjectHandler(linked, orgs, func(context.Context, string) (int, error) { return 0, nil })
	h.SetDatabaseAdder(databases)
	f.router = chi.NewRouter()
	f.router.Post("/api/projects/{projectId}/databases", h.AddDatabase)
	f.router.Get("/api/projects", h.List)
	return f
}

func (f *containerAddFixture) emptyProject(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	project := &domain.Project{OrgID: containerOrg, OwnerID: containerUser, Name: "Shop", Status: domain.ProjectActive}
	err := f.projects.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, project); err != nil {
			return err
		}
		project.Namespace = containerOrg + "-" + project.ID
		return w.UpdateProject(ctx, project)
	})
	if err != nil {
		t.Fatal(err)
	}
	return project.ID
}

func (f *containerAddFixture) post(project, body, prefer string) *httptest.ResponseRecorder {
	return f.as(&domain.User{ID: containerUser, Role: "user"}, http.MethodPost, "/api/projects/"+project+"/databases", body, prefer)
}

func (f *containerAddFixture) as(user *domain.User, method, path, body, prefer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if prefer != "" {
		req.Header.Set("Prefer", prefer)
	}
	req = req.WithContext(auth.SetUser(req.Context(), user))
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

func decodeAdded(t *testing.T, w *httptest.ResponseRecorder) domain.ProvisioningResponse {
	t.Helper()
	var got domain.ProvisioningResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %s: %v", w.Body, err)
	}
	return got
}

func TestAddDatabaseToAnEmptyProject(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	project := f.emptyProject(t)

	w := f.post(project, addPostgresBody, "")
	if w.Code != http.StatusOK {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	added := decodeAdded(t, w)
	if added.Status != "ACTIVE" || added.ProjectID == project || domain.IsContainerID(added.ProjectID) {
		t.Fatalf("answer %+v, want the new database under its own id", added)
	}
	row, _ := f.store.FindByProjectID(added.ProjectID)
	if row == nil || row.OwnerID != containerUser {
		t.Fatalf("row %+v, want it recorded under the caller", row)
	}
	if held, err := f.projects.ProjectForDatabase(context.Background(), added.ProjectID); err != nil || held.ID != project {
		t.Fatalf("the database is not in the project: %v %v", held, err)
	}
}

func TestAddDatabaseWithProjIdIs409(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	for _, id := range []string{"proj-abc123defg", "db-abc123defg", "anything"} {
		w := f.post(id, addPostgresBody, "")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "this is a database id; add a database with its project's id") {
			t.Errorf("%s: %d %s, want 409 naming the project id", id, w.Code, w.Body)
		}
	}
}

func TestDeveloperCannotCreateDatabase(t *testing.T) {
	for _, role := range []string{domain.OrgRoleDeveloper, domain.OrgRoleViewer} {
		f := newContainerAddFixture(t, role)
		project := f.emptyProject(t)
		if w := f.post(project, addPostgresBody, ""); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s, want 403", role, w.Code, w.Body)
		}
		if all, _ := f.store.FindAll(); len(all) != 0 {
			t.Errorf("%s: a refused add wrote a row", role)
		}
	}
}

func TestAddDatabaseToAnotherOrgsOrAnUnknownProjectIsTheSame404(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleOwner)
	project := f.emptyProject(t)
	stranger := f.as(&domain.User{ID: "u-stranger", Role: "user"}, http.MethodPost, "/api/projects/"+project+"/databases", addPostgresBody, "")
	unknown := f.post("prj-zzzzzzzzzzzz", addPostgresBody, "")
	if stranger.Code != http.StatusNotFound || unknown.Code != http.StatusNotFound || stranger.Body.String() != unknown.Body.String() {
		t.Fatalf("stranger %d %s, unknown %d %s: want the same 404", stranger.Code, stranger.Body, unknown.Code, unknown.Body)
	}
}

func TestAddDatabaseRefusals(t *testing.T) {
	cases := map[string]struct {
		body string
		want int
		says string
	}{
		"no version":    {`{"databaseType":"POSTGRESQL"}`, http.StatusBadRequest, "postgresVersion is required"},
		"an org field":  {`{"orgId":"x","databaseType":"POSTGRESQL","postgresVersion":"17"}`, http.StatusBadRequest, "only database settings"},
		"unknown field": {`{"postgresVersion":"17","bogus":1}`, http.StatusBadRequest, "is not a provisioning setting"},
		"another plan":  {`{"databaseType":"POSTGRESQL","postgresVersion":"17","tier":"STANDARD"}`, http.StatusBadRequest, "plan comes from its organization"},
	}
	for name, tc := range cases {
		f := newContainerAddFixture(t, domain.OrgRoleAdmin)
		w := f.post(f.emptyProject(t), tc.body, "")
		if w.Code != tc.want || !strings.Contains(w.Body.String(), tc.says) {
			t.Errorf("%s: %d %s, want %d containing %q", name, w.Code, w.Body, tc.want, tc.says)
		}
	}
}

func TestSecondDatabaseIs409UnlessMoreAreAllowed(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	project := f.emptyProject(t)
	if w := f.post(project, addPostgresBody, ""); w.Code != http.StatusOK {
		t.Fatalf("first: %d %s", w.Code, w.Body)
	}
	if w := f.post(project, addPostgresBody, ""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already has a database") {
		t.Fatalf("second: %d %s, want 409", w.Code, w.Body)
	}
	f.flags.on = map[features.Feature]bool{features.MultiDatabase: true}
	if w := f.post(project, addPostgresBody, ""); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "needs a name of its own") {
		t.Fatalf("second without a name: %d %s, want 400", w.Code, w.Body)
	}
	named := `{"projectName":"ledger","databaseType":"POSTGRESQL","postgresVersion":"17"}`
	if w := f.post(project, named, ""); w.Code != http.StatusOK {
		t.Fatalf("second with more allowed: %d %s", w.Code, w.Body)
	}
	if w := f.post(project, named, ""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already has that name") {
		t.Fatalf("a name already taken: %d %s, want 409", w.Code, w.Body)
	}
}

func TestAddDatabasePreferRespondAsyncAnswers202(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	project := f.emptyProject(t)
	w := f.post(project, addPostgresBody, "respond-async")
	if w.Code != http.StatusAccepted {
		t.Fatalf("status %d %s, want 202", w.Code, w.Body)
	}
	accepted := decodeAdded(t, w)
	if accepted.Status != domain.StatusProvisioning || len(f.builds) != 1 {
		t.Fatalf("answer %+v with %d builds, want PROVISIONING and one build started", accepted, len(f.builds))
	}
	f.builds[0]()
	if row, _ := f.store.FindByProjectID(accepted.ProjectID); row == nil || row.Status != "ACTIVE" {
		t.Fatalf("after the build: %+v", row)
	}
}

type listedProject struct {
	ID         string `json:"id"`
	AddFailure *struct {
		Kind    string `json:"kind"`
		Message string `json:"message"`
		Reason  string `json:"reason"`
		At      string `json:"at"`
	} `json:"addFailure"`
}

func (f *containerAddFixture) listed(t *testing.T, user *domain.User) listedProject {
	t.Helper()
	w := f.as(user, http.MethodGet, "/api/projects", "", "")
	var views []listedProject
	if err := json.Unmarshal(w.Body.Bytes(), &views); err != nil || len(views) != 1 {
		t.Fatalf("list: %d %s %v", w.Code, w.Body, err)
	}
	return views[0]
}

// A failed add leaves the project empty; its view says why, in words a customer may read.
func TestAProjectShowsWhyItsLastAddFailed(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	project := f.emptyProject(t)
	customer := &domain.User{ID: containerUser, Role: "user"}
	if view := f.listed(t, customer); view.AddFailure != nil {
		t.Fatalf("a project with no failed add shows one: %+v", view.AddFailure)
	}
	f.mock.CRDError = errors.New("pod shop-postgres-1 in org-1-secret rejected")

	w := f.post(project, addPostgresBody, "")
	if w.Code != http.StatusOK || decodeAdded(t, w).Status != string(domain.StageFailed) {
		t.Fatalf("a failed add: %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "shop-postgres-1") {
		t.Fatalf("the answer names cluster objects to a customer: %s", w.Body)
	}
	view := f.listed(t, customer)
	if view.ID != project || view.AddFailure == nil || view.AddFailure.Kind == "" || view.AddFailure.At == "" || view.AddFailure.Reason != "" {
		t.Fatalf("view %+v, want the failure's kind and time without the raw text", view.AddFailure)
	}
}
