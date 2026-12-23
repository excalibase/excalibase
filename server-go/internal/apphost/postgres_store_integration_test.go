//go:build integration

package apphost_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// Exercises PostgresAppStore against a real Postgres. Also proves migration
// 000040 applies, since pgstore.New runs migrations on connect.

// newPGPlatformDB starts a throwaway Postgres, runs the platform migrations
// through pgstore.New and returns the migrated database. One container is
// shared by every test in the package: the migrations are the slow part and
// each test namespaces itself by project id.
var (
	sharedDBOnce sync.Once
	sharedDB     *sql.DB
	sharedStore  *pgstore.Store
	sharedDBErr  error
)

func newPGAppStore(t *testing.T) *apphost.PostgresAppStore {
	t.Helper()
	sharedDBOnce.Do(func() { sharedDB, sharedDBErr = startPlatformDB() })
	if sharedDBErr != nil {
		t.Skipf("docker unavailable, skipping integration test: %v", sharedDBErr)
	}
	return apphost.NewPostgresAppStore(sharedDB)
}

func startPlatformDB() (*sql.DB, error) {
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		return nil, err
	}
	c, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres16Alpine,
			postgres.WithDatabase("platform_test"),
			postgres.WithUsername("platform"),
			postgres.WithPassword("apphost-itest"),
			pgready.Wait(),
		)
	}, containerstart.Terminate)
	if err != nil {
		return nil, err
	}
	host, _ := c.Host(ctx)
	port, _ := c.MappedPort(ctx, "5432/tcp")
	dsn := fmt.Sprintf("postgres://platform:apphost-itest@%s:%s/platform_test?sslmode=disable",
		host, port.Port())
	store, err := pgstore.New(dsn)
	if err != nil {
		return nil, fmt.Errorf("pgstore.New (runs migrations): %w", err)
	}
	if err := store.RelaxOrgGuardForTests(); err != nil {
		return nil, err
	}
	sharedStore = store
	return store.DB(), nil
}

func sampleApp(projectID, id, name string) *apphost.App {
	value := "production"
	return &apphost.App{
		ID:              id,
		ProjectID:       projectID,
		Name:            name,
		Image:           "ghcr.io/acme/storefront:1.4.2",
		Env:             []apphost.EnvVar{{Name: "MODE", Kind: apphost.KindLiteral, Value: &value}},
		Port:            8080,
		HealthCheckPath: "/healthz",
		Replicas:        1,
		Tier:            domain.Standard,
		Status:          apphost.StatusCreated,
	}
}

func TestPGAppStore_CreateGetRoundTrip(t *testing.T) {
	ensureProjects(t, "proj_itest_rt")
	s := newPGAppStore(t)
	app := sampleApp("proj_itest_rt", "app_rt", "storefront")

	if err := s.Create(app, 1); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if app.Version != 1 {
		t.Errorf("first create must be version 1, got %d", app.Version)
	}
	if app.CreatedAt.IsZero() || app.UpdatedAt.IsZero() {
		t.Error("the store must stamp created_at and updated_at")
	}

	got, err := s.Get("proj_itest_rt", "app_rt")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got == nil {
		t.Fatal("Get returned nothing for a stored app")
	}
	if got.Image != app.Image || got.Port != app.Port || got.Tier != app.Tier {
		t.Errorf("round trip changed the record: %+v", got)
	}
	if got.Status != apphost.StatusCreated {
		t.Errorf("status: got %q want %q", got.Status, apphost.StatusCreated)
	}
	if len(got.Env) != 1 || got.Env[0].Name != "MODE" || got.Env[0].Value == nil || *got.Env[0].Value != "production" {
		t.Errorf("env did not round trip: %+v", got.Env)
	}
}

// A missing app is nil with no error, so a caller distinguishes "absent" from
// "the read failed" without parsing an error string.
func TestPGAppStore_GetMissingIsNil(t *testing.T) {
	ensureProjects(t, "proj_itest_missing")
	s := newPGAppStore(t)
	got, err := s.Get("proj_itest_missing", "nope")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != nil {
		t.Errorf("a missing app must read as nil, got %+v", got)
	}
}

// The plan's app limit (EXC-524) is enforced in SQL, not a read-then-write:
// concurrent creates must not both find the same free slot.
func TestPGAppStore_PlanAppLimit(t *testing.T) {
	ensureProjects(t, "proj_itest_limit")
	s := newPGAppStore(t)
	projectID := "proj_itest_limit"

	if err := s.Create(sampleApp(projectID, "app_first", "first"), 2); err != nil {
		t.Fatalf("first create: %v", err)
	}
	if err := s.Create(sampleApp(projectID, "app_second", "second"), 2); err != nil {
		t.Fatalf("second create: %v", err)
	}
	err := s.Create(sampleApp(projectID, "app_third", "third"), 2)
	var limitErr apphost.AppLimitError
	if !errors.Is(err, apphost.ErrAppLimitReached) || !errors.As(err, &limitErr) || limitErr.Limit != 2 {
		t.Fatalf("third create must report the limit of 2, got %v", err)
	}
	// EXC-610: the refusal names the apps holding the slots, an app never deployed included.
	if !slices.Equal(limitErr.Holders, []apphost.SlotHolder{{Name: "first", Deployed: false}, {Name: "second", Deployed: false}}) ||
		!strings.Contains(err.Error(), "first (never deployed), second (never deployed)") {
		t.Fatalf("the refusal must name the apps holding the slots: %v (%+v)", err, limitErr.Holders)
	}

	apps, err := s.List(projectID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(apps) != 2 {
		t.Fatalf("project must hold exactly two apps, got %d", len(apps))
	}
}

func TestPGAppStore_ConcurrentCreatesAdmitThePlansLimit(t *testing.T) {
	ensureProjects(t, "proj_itest_race")
	s := newPGAppStore(t)
	projectID := "proj_itest_race"

	const attempts = 6
	var wg sync.WaitGroup
	errs := make([]error, attempts)
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = s.Create(sampleApp(projectID, fmt.Sprintf("app_r%d", i), fmt.Sprintf("racer-%d", i)), 2)
		}(i)
	}
	wg.Wait()

	admitted := 0
	for i, err := range errs {
		switch {
		case err == nil:
			admitted++
		case errors.Is(err, apphost.ErrAppLimitReached):
		default:
			t.Fatalf("attempt %d failed for an unexpected reason: %v", i, err)
		}
	}
	if admitted != 2 {
		t.Fatalf("exactly the plan's two concurrent creates may be admitted, got %d", admitted)
	}
}

// A name is unique per project so two projects may both call their app "api".
func TestPGAppStore_NameIsUniquePerProjectOnly(t *testing.T) {
	ensureProjects(t, "proj_itest_n1", "proj_itest_n2")
	s := newPGAppStore(t)
	if err := s.Create(sampleApp("proj_itest_n1", "app_n1", "api"), 1); err != nil {
		t.Fatalf("first project: %v", err)
	}
	if err := s.Create(sampleApp("proj_itest_n2", "app_n2", "api"), 1); err != nil {
		t.Fatalf("a second project must be free to reuse the name: %v", err)
	}
}

// Updating replaces the env set outright: an emptied value survives, and a
// removed key actually disappears.
func TestPGAppStore_UpdateEnvRemovesAndKeepsEmptyValues(t *testing.T) {
	ensureProjects(t, "proj_itest_env")
	s := newPGAppStore(t)
	projectID := "proj_itest_env"
	keep, drop := "keep", "drop"
	app := sampleApp(projectID, "app_env", "envs")
	app.Env = []apphost.EnvVar{
		{Name: "KEEP", Kind: apphost.KindLiteral, Value: &keep},
		{Name: "DROP", Kind: apphost.KindLiteral, Value: &drop},
	}
	if err := s.Create(app, 1); err != nil {
		t.Fatalf("Create: %v", err)
	}

	empty := ""
	app.Env = []apphost.EnvVar{{Name: "KEEP", Kind: apphost.KindLiteral, Value: &empty}}
	if err := s.Update(app, app.Version); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if app.Version != 2 {
		t.Errorf("update must bump the version, got %d", app.Version)
	}

	got, err := s.Get(projectID, "app_env")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(got.Env) != 1 {
		t.Fatalf("the removed key must be gone, got %+v", got.Env)
	}
	if got.Env[0].Name != "KEEP" {
		t.Fatalf("wrong key survived: %+v", got.Env[0])
	}
	if got.Env[0].Value == nil || *got.Env[0].Value != "" {
		t.Errorf("an emptied value must survive as empty, got %v", got.Env[0].Value)
	}
	if !got.CreatedAt.Equal(app.CreatedAt) {
		t.Errorf("update must preserve created_at: %v vs %v", got.CreatedAt, app.CreatedAt)
	}
}

// Both pointer kinds round-trip as pointers: the row never holds a secret
// value, and a reference stays the structural target it was declared as.
func TestPGAppStore_SecretRefRoundTrips(t *testing.T) {
	ensureProjects(t, "proj_itest_secret")
	s := newPGAppStore(t)
	projectID := "proj_itest_secret"
	app := sampleApp(projectID, "app_secret", "secrets")
	token := apphost.AppSecretRef(projectID, "app_secret", "TOKEN")
	app.Env = []apphost.EnvVar{
		{Name: "TOKEN", Kind: apphost.KindSecret, Secret: &token},
		{Name: "DATABASE_URL", Kind: apphost.KindReference, Reference: &apphost.ReferenceTarget{
			SourceKind: apphost.SourceDatabase, SourceName: "store_db", Variable: "DATABASE_URL",
		}},
	}
	if err := s.Create(app, 1); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := s.Get(projectID, "app_secret")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Env[0].Value != nil {
		t.Errorf("a secret env var must carry no value, got %q", *got.Env[0].Value)
	}
	if got.Env[0].Kind != apphost.KindSecret || got.Env[0].Secret == nil || *got.Env[0].Secret != token {
		t.Errorf("secret reference did not round trip: %+v", got.Env[0])
	}
	if got.Env[1].Kind != apphost.KindReference || got.Env[1].Reference == nil ||
		got.Env[1].Reference.SourceName != "store_db" {
		t.Errorf("source reference did not round trip: %+v", got.Env[1])
	}
}

// Zero replicas is a legal, stopped app.
func TestPGAppStore_StoresStoppedApp(t *testing.T) {
	ensureProjects(t, "proj_itest_stop")
	s := newPGAppStore(t)
	app := sampleApp("proj_itest_stop", "app_stop", "stopped")
	app.Replicas = 0
	app.Status = apphost.StatusFor(0)
	if err := s.Create(app, 1); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := s.Get("proj_itest_stop", "app_stop")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != apphost.StatusStopped || got.Replicas != 0 {
		t.Errorf("a stopped app must persist as stopped, got status=%q replicas=%d", got.Status, got.Replicas)
	}
}

func TestPGAppStore_UpdateMissingIsNotFound(t *testing.T) {
	ensureProjects(t, "proj_itest_upd")
	s := newPGAppStore(t)
	app := sampleApp("proj_itest_upd", "app_absent", "absent")
	if err := s.Update(app, 1); !errors.Is(err, apphost.ErrAppNotFound) {
		t.Fatalf("updating an absent app must report not found, got %v", err)
	}
}

func TestPGAppStore_Delete(t *testing.T) {
	ensureProjects(t, "proj_itest_del")
	s := newPGAppStore(t)
	projectID := "proj_itest_del"
	if err := s.Create(sampleApp(projectID, "app_del", "deleteme"), 1); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := s.Transition(projectID, "app_del", []string{apphost.StatusCreated}, apphost.StatusDeleting); err != nil {
		t.Fatalf("Transition: %v", err)
	}
	if err := s.Delete(projectID, "app_del"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	got, err := s.Get(projectID, "app_del")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != nil {
		t.Error("the app must be gone after Delete")
	}
	if err := s.Delete(projectID, "app_del"); !errors.Is(err, apphost.ErrAppNotFound) {
		t.Fatalf("deleting an absent app must report not found, got %v", err)
	}
	// The slot is freed, so the project may hold an app again.
	if err := s.Create(sampleApp(projectID, "app_del2", "replacement"), 1); err != nil {
		t.Fatalf("deleting must free the project's slot: %v", err)
	}
}

// Another project's app is never readable, writable or deletable through this
// project's id, whatever app id is named.
func TestPGAppStore_ScopedToTheProject(t *testing.T) {
	ensureProjects(t, "proj_itest_intruder", "proj_itest_owner")
	s := newPGAppStore(t)
	if err := s.Create(sampleApp("proj_itest_owner", "app_owned", "owned"), 1); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := s.Get("proj_itest_intruder", "app_owned")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != nil {
		t.Error("an app must not be readable through another project's id")
	}
	if err := s.Delete("proj_itest_intruder", "app_owned"); !errors.Is(err, apphost.ErrAppNotFound) {
		t.Fatalf("cross-project delete must report not found, got %v", err)
	}
	apps, err := s.List("proj_itest_intruder")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(apps) != 0 {
		t.Errorf("another project's apps must not be listed, got %d", len(apps))
	}
}

// The store validates too: a handler is not the only way in.
func TestPGAppStore_RefusesInvalidApp(t *testing.T) {
	ensureProjects(t, "proj_itest_bad")
	s := newPGAppStore(t)
	app := sampleApp("proj_itest_bad", "app_bad", "bad")
	app.Image = "nginx"
	if err := s.Create(app, 1); err == nil {
		t.Fatal("an unparseable image reference must be refused by the store")
	}
}

// Two developers patching the same app must not silently lose one of the
// changes: an update states the version it read, and a write against a version
// that has moved is refused.
func TestPGAppStore_UpdateRefusesAStaleVersion(t *testing.T) {
	ensureProjects(t, "proj_itest_stale")
	s := newPGAppStore(t)
	projectID := "proj_itest_stale"
	app := sampleApp(projectID, "app_stale", "stale")
	if err := s.Create(app, 1); err != nil {
		t.Fatalf("Create: %v", err)
	}

	first, err := s.Get(projectID, "app_stale")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	second, err := s.Get(projectID, "app_stale")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	first.Image = "ghcr.io/acme/storefront:2.0.0"
	if err := s.Update(first, first.Version); err != nil {
		t.Fatalf("first update: %v", err)
	}

	second.Image = "ghcr.io/acme/storefront:3.0.0"
	if err := s.Update(second, second.Version); !errors.Is(err, apphost.ErrAppVersionConflict) {
		t.Fatalf("the second update must be refused as stale, got %v", err)
	}

	got, err := s.Get(projectID, "app_stale")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Image != "ghcr.io/acme/storefront:2.0.0" {
		t.Errorf("the refused write must not have landed, got %q", got.Image)
	}
	if got.Version != 2 {
		t.Errorf("version: got %d want 2", got.Version)
	}
}

// A record edit never overwrites the status a deploy observed, even when the
// editor's copy was read before the deploy finished.
func TestPGAppStore_UpdateKeepsTheObservedStatus(t *testing.T) {
	ensureProjects(t, "proj_itest_observed")
	s := newPGAppStore(t)
	projectID := "proj_itest_observed"
	app := sampleApp(projectID, "app_observed", "observed")
	if err := s.Create(app, 1); err != nil {
		t.Fatalf("Create: %v", err)
	}
	stale, err := s.Get(projectID, "app_observed")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if _, err := sharedDB.Exec(`UPDATE apps SET status = $3, doc = jsonb_set(doc, '{status}', to_jsonb($3::text))
		WHERE project_id = $1 AND id = $2`, projectID, "app_observed", apphost.StatusRunning); err != nil {
		t.Fatalf("observe: %v", err)
	}

	stale.Image = "ghcr.io/acme/storefront:2.0.0"
	if err := s.Update(stale, stale.Version); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if stale.Status != apphost.StatusRunning {
		t.Errorf("the written record must carry the observed status, got %q", stale.Status)
	}
	got, _ := s.Get(projectID, "app_observed")
	if got.Status != apphost.StatusRunning || got.Image != "ghcr.io/acme/storefront:2.0.0" {
		t.Errorf("got status=%q image=%q", got.Status, got.Image)
	}
}

// A project id that is neither a database-backed project nor a container names no container, so the app is refused: nothing is guessed.
func TestPGAppStore_CreateRefusesAProjectThatNamesNoContainer(t *testing.T) {
	s := newPGAppStore(t)
	err := s.Create(sampleApp("proj-nobody-here", "app-nobody", "nobody"), 5)
	if err == nil || !strings.Contains(err.Error(), "container_id") {
		t.Fatalf("an app of an unknown project must be refused for its missing container, got %v", err)
	}
}

// A container with no database is an exact match: the app takes that container.
func TestPGAppStore_CreateInAContainerTakesThatContainer(t *testing.T) {
	s := newPGAppStore(t)
	pool, err := sharedStore.SeedDB()
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO users (id, username, email, password_hash) VALUES ('usr-ct', 'usr-ct', 'usr-ct@x.test', 'x') ON CONFLICT DO NOTHING`,
		`INSERT INTO orgs (id, name, slug, owner_id) VALUES ('org-ct', 'org-ct', 'org-ct', 'usr-ct') ON CONFLICT DO NOTHING`,
		`INSERT INTO projects (id, org_id, name, status) VALUES ('prj-ctaaaaaaaaaa', 'org-ct', 'ct', 'ACTIVE') ON CONFLICT DO NOTHING`,
	} {
		if _, err := pool.Exec(statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if err := s.Create(sampleApp("prj-ctaaaaaaaaaa", "app-ct", "ct"), 5); err != nil {
		t.Fatalf("create in a container: %v", err)
	}
	var got string
	if err := sharedDB.QueryRow(`SELECT container_id FROM apps WHERE project_id = 'prj-ctaaaaaaaaaa' AND id = 'app-ct'`).Scan(&got); err != nil || got != "prj-ctaaaaaaaaaa" {
		t.Fatalf("container_id = %q, %v", got, err)
	}
}

// A name that stops a container from starting is refused inside the create and the update; an app that
// already holds one keeps running: it can be saved as it is or without it.
func TestPGAppStore_ReservedEnvNames(t *testing.T) {
	const projectID = "proj_itest_reserved"
	ensureProjects(t, projectID)
	s := newPGAppStore(t)
	value := "x"
	loader := apphost.EnvVar{Name: "LD_PRELOAD", Kind: apphost.KindLiteral, Value: &value}

	refused := sampleApp(projectID, "app_new", "fresh")
	refused.Env = []apphost.EnvVar{loader}
	if err := s.Create(refused, 5); !errors.Is(err, apphost.ErrReservedEnvName) {
		t.Fatalf("create: err = %v, want ErrReservedEnvName", err)
	}

	app := sampleApp(projectID, "app_old", "older")
	if err := s.Create(app, 5); err != nil {
		t.Fatalf("Create: %v", err)
	}
	plain := app.Env
	app.Env = append(slices.Clone(plain), loader)
	if err := s.Update(app, 1); !errors.Is(err, apphost.ErrReservedEnvName) {
		t.Fatalf("update: err = %v, want ErrReservedEnvName", err)
	}

	// An app stored before the rule.
	if _, err := sharedDB.Exec(`UPDATE apps SET doc = jsonb_set(doc, '{env}', '[{"name":"LD_PRELOAD","kind":"literal","value":"x"}]') WHERE project_id = $1 AND id = 'app_old'`, projectID); err != nil {
		t.Fatalf("seed the old app: %v", err)
	}
	app.Env = []apphost.EnvVar{loader}
	if err := s.Update(app, 1); err != nil {
		t.Fatalf("keeping it: %v", err)
	}
	app.Env = plain
	if err := s.Update(app, app.Version); err != nil {
		t.Fatalf("removing it: %v", err)
	}
}
