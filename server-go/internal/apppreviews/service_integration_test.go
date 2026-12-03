//go:build integration

package apppreviews_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitebuildstest"
)

type plans struct{ perProject int }

func (p plans) MaxAppPreviews(context.Context, string) (int, error) { return p.perProject, nil }

// storeTeardown deletes the app row as the app delete does once its workload is gone.
type storeTeardown struct{ apps *apphost.PostgresAppStore }

func (s storeTeardown) PreviewRemoverWired() bool { return true }

func (s storeTeardown) DeleteApp(_ context.Context, projectID, appID string, _ bool) error {
	if _, err := s.apps.Transition(projectID, appID, apphost.AllStatuses(), apphost.StatusDeleting); err != nil {
		return err
	}
	return s.apps.Delete(projectID, appID)
}

type fixture struct {
	harness *sitebuildstest.Harness
	service *apppreviews.Service
	apps    *apphost.PostgresAppStore
	db      *sql.DB
	project string
	parent  string
}

// newFixture seeds a STANDARD org whose plan budget holds the parent app and one preview, no more.
func newFixture(t *testing.T) fixture {
	t.Helper()
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	db, project := h.SQL(), h.Project
	org, user := "org-"+project, "usr-"+project
	for _, statement := range []string{
		fmt.Sprintf(`INSERT INTO users (id, username, email, password_hash) VALUES ('%[1]s', '%[1]s', '%[1]s@x.test', 'x')`, user),
		fmt.Sprintf(`INSERT INTO orgs (id, name, slug, tier, owner_id) VALUES ('%[1]s', '%[1]s', '%[1]s', 'STANDARD', '%[2]s')`, org, user),
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	// The harness already gave the project its database row and container; both now belong to the plan's org.
	if _, err := db.Exec(`UPDATE projects SET org_id = $2 WHERE id = (SELECT container_id FROM database_instances WHERE project_id = $1)`, project, org); err != nil {
		t.Fatalf("seed the container: %v", err)
	}
	if _, err := db.Exec(`UPDATE database_instances SET org_id = $2, no_database = TRUE, storage_size = '5Gi' WHERE project_id = $1`, project, org); err != nil {
		t.Fatalf("seed the database row: %v", err)
	}
	numbers := config.PlanNumbers{CPUMilli: 1300, MemoryMiB: 1 << 20, DiskGiB: 1000, MaxProjects: 50, MaxServices: 100}
	gate := planbudget.NewGate(func(context.Context) bool { return true }, config.PlanBudgetConfig{Free: numbers, Standard: numbers})
	apps := apphost.NewPostgresAppStore(db)
	apps.SetPlanBudget(gate)

	secret, literal := "sk-live", "debug"
	parent := &apphost.App{ID: "app-parent", ProjectID: project, Name: "web", Image: "ghcr.io/acme/web:1", Port: 8080, Replicas: 1, Tier: domain.Standard,
		Status: apphost.StatusRunning, Env: []apphost.EnvVar{
			{Name: "LOG_LEVEL", Kind: apphost.KindLiteral, Value: &literal},
			{Name: "API_KEY", Kind: apphost.KindLiteral, Value: &secret},
			{Name: "DATABASE_URL", Kind: apphost.KindReference, Reference: &apphost.ReferenceTarget{SourceKind: apphost.SourceDatabase, SourceName: "main", Variable: "DATABASE_URL"}},
		}}
	if err := apps.Create(parent, 5); err != nil {
		t.Fatalf("seed the parent app: %v", err)
	}
	service := apppreviews.NewService(apppreviews.NewPostgresStore(db), apps, storeTeardown{apps}, plans{perProject: 3},
		apppreviews.Options{Route: apphost.Route{Domain: "apps.test"}, MaxInstall: 50})
	return fixture{harness: h, service: service, apps: apps, db: db, project: project, parent: parent.ID}
}

func (f fixture) open(t *testing.T, number int) *apppreviews.Preview {
	t.Helper()
	preview, err := f.service.Open(context.Background(), apppreviews.Request{ProjectID: f.project, AppID: f.parent, Number: number, CommitSHA: "1111111111111111111111111111111111111111", Actor: "u1"})
	if err != nil {
		t.Fatalf("open %d: %v", number, err)
	}
	return preview
}

func TestService_OpenMakesAHiddenSiblingWithNoEnv(t *testing.T) {
	f := newFixture(t)
	preview := f.open(t, 7)
	if preview.Status != apppreviews.StatusBuilding {
		t.Fatalf("status = %s (%s)", preview.Status, preview.FailureReason)
	}
	sibling, err := f.apps.Get(f.project, preview.PreviewAppID())
	if err != nil || sibling == nil {
		t.Fatalf("sibling = %+v, %v", sibling, err)
	}
	if len(sibling.Env) != 0 {
		t.Errorf("sibling env = %+v, want none", sibling.Env)
	}
	if listed, _ := f.apps.ListOwn(f.project); len(listed) != 1 || listed[0].ID != f.parent {
		t.Errorf("the project's app list shows the sibling: %v", listed)
	}
	var doc string
	if err := f.db.QueryRow(`SELECT doc::text FROM apps WHERE project_id = $1 AND id = $2`, f.project, sibling.ID).Scan(&doc); err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"sk-live", "API_KEY", "DATABASE_URL"} {
		if contains(doc, leaked) {
			t.Errorf("the stored sibling holds %q: %s", leaked, doc)
		}
	}
}

func TestService_NoRoomInThePlanIsAFailedRowThatStaysCounted(t *testing.T) {
	f := newFixture(t)
	f.open(t, 1)
	second := f.open(t, 2)
	if second.Status != apppreviews.StatusFailed || second.FailureReason != apppreviews.FailureNoRoom {
		t.Fatalf("second preview = %+v, want FAILED for no room", second)
	}
	stored, err := apppreviews.NewPostgresStore(f.db).Get(context.Background(), f.project, f.parent, second.ID)
	if err != nil || stored == nil || stored.Status != apppreviews.StatusFailed || stored.FailureReason != apppreviews.FailureNoRoom {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	if sibling, err := f.apps.Get(f.project, second.PreviewAppID()); err != nil || sibling != nil {
		t.Errorf("a refused preview left an app (%v): %+v", err, sibling)
	}
	if used, err := apppreviews.NewPostgresStore(f.db).Count(context.Background(), f.project); err != nil || used != 2 {
		t.Errorf("count = %d, %v; a FAILED preview still holds its slot", used, err)
	}
}

func TestService_APreviewHasItsOwnAddressNotTheParents(t *testing.T) {
	f := newFixture(t)
	preview := f.open(t, 6)
	sibling, err := f.apps.Get(f.project, preview.PreviewAppID())
	if err != nil || sibling == nil {
		t.Fatalf("sibling %+v, %v", sibling, err)
	}
	want, err := apphost.Route{Domain: "apps.test"}.Hostname(sibling.Name, f.project)
	if err != nil || preview.Hostname != want {
		t.Fatalf("hostname %q, want the app's own route %q (%v)", preview.Hostname, want, err)
	}
}

func TestService_PushToTheSamePullRequestKeepsOnePreviewAndOneApp(t *testing.T) {
	f := newFixture(t)
	first := f.open(t, 3)
	again := f.open(t, 3)
	if again.ID != first.ID || again.Hostname != first.Hostname {
		t.Fatalf("a push made a new preview: %s then %s", first.ID, again.ID)
	}
	var siblings int
	if err := f.db.QueryRow(`SELECT count(*) FROM apps WHERE project_id = $1 AND preview_of IS NOT NULL`, f.project).Scan(&siblings); err != nil || siblings != 1 {
		t.Fatalf("siblings = %d, %v", siblings, err)
	}
}

func TestService_RemoveTakesTheRowAndTheApp(t *testing.T) {
	f := newFixture(t)
	preview := f.open(t, 4)
	if err := f.service.Remove(context.Background(), f.project, f.parent, preview.ID); err != nil {
		t.Fatal(err)
	}
	if sibling, err := f.apps.Get(f.project, preview.PreviewAppID()); err != nil || sibling != nil {
		t.Errorf("the app stays (%v): %+v", err, sibling)
	}
	if stored, err := apppreviews.NewPostgresStore(f.db).Get(context.Background(), f.project, f.parent, preview.ID); err != nil || stored != nil {
		t.Errorf("the row stays (%v): %+v", err, stored)
	}
	f.open(t, 5)
}

func contains(text, part string) bool { return strings.Contains(text, part) }
