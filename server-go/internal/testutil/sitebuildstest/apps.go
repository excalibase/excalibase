//go:build integration

package sitebuildstest

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// FreeAppLimits sizes app builds as the Free plan's defaults do.
var FreeAppLimits = sitebuilds.AppLimits{Limits: sitebuilds.Limits{CPUMillis: 2000, Memory: "4Gi", Disk: "10Gi", TimeoutSeconds: 900,
	ProjectConcurrency: 1}, MaxImageBytes: 2 << 30, MaxBuildsPerHour: 30}

func appFlags(on, previews bool) features.Flags {
	var enabled []features.Feature
	if on {
		enabled = append(enabled, features.AppGitBuilds)
	}
	if previews {
		enabled = append(enabled, features.AppPreviews)
	}
	return features.NewStatic(enabled...)
}

// previewLimits caps every project's app previews at one number.
type previewLimits struct{ perProject int }

func (l previewLimits) MaxAppPreviews(context.Context, string) (int, error) { return l.perProject, nil }

// storeTeardown deletes an app row as the app delete does once its workload is gone.
type storeTeardown struct{ apps *apphost.PostgresAppStore }

// PreviewRemoverWired is true: the harness has no parent delete to leave a preview behind.
func (s storeTeardown) PreviewRemoverWired() bool { return true }

func (s storeTeardown) DeleteApp(_ context.Context, projectID, appID string, _ bool) error {
	if _, err := s.apps.Transition(projectID, appID, apphost.AllStatuses(), apphost.StatusDeleting); err != nil {
		return err
	}
	return s.apps.Delete(projectID, appID)
}

func newAppPreviews(db *sql.DB, origins apppreviews.Origins, apps *apphost.PostgresAppStore, perProject int) *apppreviews.Service {
	if perProject == 0 {
		perProject = 3
	}
	return apppreviews.NewService(apppreviews.NewPostgresStore(db), apps, storeTeardown{apps}, previewLimits{perProject},
		apppreviews.Options{Route: apphost.Route{Domain: "apps.test"}, MaxInstall: 100_000, Origins: origins})
}

// AddApp makes an app in project, as the apps API would, and answers its id.
func (h *Harness) AddApp(project string) string {
	h.t.Helper()
	EnsureDatabaseRow(h.t, h.db, project)
	id := "app-" + uuid.NewString()[:8]
	doc, err := json.Marshal(map[string]any{"id": id, "projectId": project, "name": id, "image": "ghcr.io/acme/web:1", "status": "RUNNING", "port": 8080,
		"replicas": 1, "tier": "FREE", "env": []any{}})
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.db.DB().Exec(`INSERT INTO apps (project_id, id, name, status, doc, container_id) VALUES ($1, $2, $2, 'RUNNING', $3, (SELECT container_id FROM database_instances WHERE project_id = $1))`,
		project, id, doc); err != nil {
		h.t.Fatalf("add an app: %v", err)
	}
	return id
}

// ConnectApp signs the harness user in and connects acme/site to the app.
func (h *Harness) ConnectApp(appID string, settings sitebuilds.AppSettings) *sitebuilds.AppConnectResult {
	h.t.Helper()
	h.SignIn()
	result, err := h.Service.ConnectApp(context.Background(), sitebuilds.AppConnectRequest{ProjectID: h.Project, AppID: appID,
		UserID: h.User, Repository: siteRepoName, Settings: settings})
	if err != nil {
		h.t.Fatalf("connect the app: %v", err)
	}
	return result
}

// CorsOrigins is the project's CORS list now.
func (h *Harness) CorsOrigins(project string) []string {
	h.t.Helper()
	origins, err := h.db.GetCorsOrigins(context.Background(), project)
	if err != nil {
		h.t.Fatalf("read the CORS list: %v", err)
	}
	return origins
}

// SQL is the platform database the harness runs on, for staging rows a test needs.
func (h *Harness) SQL() *sql.DB { return h.db.DB() }

// FakeAppRunner stands in for the cluster's app builds: every build is ready once cloned.
type FakeAppRunner struct {
	mu   sync.Mutex
	runs []sitebuilds.AppRun
}

func (f *FakeAppRunner) StartApp(_ context.Context, run sitebuilds.AppRun) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, run)
	return nil
}

func (f *FakeAppRunner) Runs() []sitebuilds.AppRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sitebuilds.AppRun(nil), f.runs...)
}

func (f *FakeAppRunner) Status(context.Context, string) (sitebuilds.RunStatus, error) {
	return sitebuilds.RunStatus{Phase: sitebuilds.RunReady}, nil
}

func (f *FakeAppRunner) Logs(context.Context, string) (string, error) {
	return "== docker build ==\ndone\n", nil
}
func (f *FakeAppRunner) Remove(context.Context, string) error { return nil }
func (f *FakeAppRunner) ForgetCloneCredential(context.Context, string) error {
	return nil
}

func (f *FakeAppRunner) FailureMessage(status sitebuilds.RunStatus, _ *sitebuilds.Build) string {
	return string(status.Failure)
}

// FakePublisher records each finished app build it would push and deploy.
type FakePublisher struct {
	mu        sync.Mutex
	published []sitebuilds.AppPublish
	// Refuse, when set, may refuse a publish.
	Refuse func(sitebuilds.AppPublish) error
}

// SetRefuse changes which publishes are refused.
func (f *FakePublisher) SetRefuse(refuse func(sitebuilds.AppPublish) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Refuse = refuse
}

func (f *FakePublisher) CheckCapacity(context.Context, int64) error { return nil }

func (f *FakePublisher) PublishBuild(_ context.Context, publish sitebuilds.AppPublish) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.published = append(f.published, publish)
	if f.Refuse != nil {
		if err := f.Refuse(publish); err != nil {
			return "", err
		}
	}
	return "deploy-of-" + publish.BuildID, nil
}

func (f *FakePublisher) Published() []sitebuilds.AppPublish {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sitebuilds.AppPublish(nil), f.published...)
}

// EnsureDatabaseRow gives a project the database row (and so the container) that every real project has; the code under test names a
// container through it and refuses a project without one.
func EnsureDatabaseRow(t *testing.T, db *postgres.Store, project string) {
	t.Helper()
	pool, err := db.SeedDB()
	if err != nil {
		t.Fatalf("seed pool: %v", err)
	}
	if _, err := pool.Exec(`INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at)
		VALUES ($1, 'org-seed', 'u-seed', 'ACTIVE', $1, 'ns-'||$1, '1Gi', FALSE, NOW()) ON CONFLICT (project_id) DO NOTHING`, project); err != nil {
		t.Fatalf("seed database row %s: %v", project, err)
	}
}

// EnsureProject gives another project the database row (and so the container) a real project has, for tests that name a project the app is not in.
func (h *Harness) EnsureProject(project string) { EnsureDatabaseRow(h.t, h.db, project) }
