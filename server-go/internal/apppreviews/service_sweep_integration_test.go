//go:build integration

package apppreviews_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

var apphostRoute = apphost.Route{Domain: "apps.test"}

// countingTeardown counts the deletes of an app that took effect, and can fail them.
type countingTeardown struct {
	inner storeTeardown
	// took counts the deletes that found the app and deleted it.
	took atomic.Int32
	// lease serialises deletes of one app, as the app's lease does.
	lease sync.Mutex
	mu    sync.Mutex
	fail  error
}

func (c *countingTeardown) PreviewRemoverWired() bool { return true }

func (c *countingTeardown) DeleteApp(ctx context.Context, projectID, appID string, confirm bool) error {
	c.mu.Lock()
	failure := c.fail
	c.mu.Unlock()
	if failure != nil {
		return failure
	}
	c.lease.Lock()
	defer c.lease.Unlock()
	if app, err := c.inner.apps.Get(projectID, appID); err != nil || app == nil {
		return apphost.ErrAppNotFound
	}
	err := c.inner.DeleteApp(ctx, projectID, appID, confirm)
	if err == nil {
		c.took.Add(1)
	}
	return err
}

func (c *countingTeardown) failWith(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fail = err
}

func (f fixture) withTeardown(teardown *countingTeardown) *apppreviews.Service {
	teardown.inner = storeTeardown{f.apps}
	return apppreviews.NewService(apppreviews.NewPostgresStore(f.db), f.apps, teardown, plans{perProject: 3},
		apppreviews.Options{Route: apphostRoute, MaxInstall: 50})
}

// alone clears the previews other tests left: the sweep looks at the whole install.
func (f fixture) alone(t *testing.T) fixture {
	t.Helper()
	if _, err := f.db.Exec(`DELETE FROM app_previews`); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) age(t *testing.T, id string, age time.Duration) {
	t.Helper()
	if _, err := f.db.Exec(`UPDATE app_previews SET updated_at = NOW() - $2::interval WHERE id = $1`, id, age.String()); err != nil {
		t.Fatal(err)
	}
}

// addBuild stages a queued build of the preview, as a push leaves one.
func (f fixture) addBuild(t *testing.T, previewID, buildID string) {
	t.Helper()
	res, err := f.db.Exec(`INSERT INTO site_builds (id, kind, app_id, project_id, status, trigger, commit_sha, settings,
		cpu_millis, memory, disk, timeout_seconds, project_concurrency, requested_by, app_preview_id, container_id)
		SELECT $1, 'app', $2, $3, 'QUEUED', 'preview', 'x', '{}', 1, '1Gi', '1Gi', 1, 1, 'u', $4, container_id
		FROM apps WHERE id = $2 AND project_id = $3`, buildID, f.parent, f.project, previewID)
	if err != nil {
		t.Fatalf("stage a build: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("stage a build: %d rows, want 1", n)
	}
}

func (f fixture) builds(t *testing.T, previewID string) int {
	t.Helper()
	var n int
	if err := f.db.QueryRow(`SELECT count(*) FROM site_builds WHERE app_preview_id = $1`, previewID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f fixture) gone(t *testing.T, preview *apppreviews.Preview) bool {
	t.Helper()
	row, err := apppreviews.NewPostgresStore(f.db).Get(context.Background(), f.project, f.parent, preview.ID)
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := f.apps.Get(f.project, preview.PreviewAppID())
	if err != nil {
		t.Fatal(err)
	}
	return row == nil && sibling == nil && f.builds(t, preview.ID) == 0
}

func TestSweep_RemovesAnIdlePreviewWholeAndLeavesAFreshOne(t *testing.T) {
	f := newFixture(t).alone(t)
	idle, fresh := f.open(t, 1), f.open(t, 2)
	f.addBuild(t, idle.ID, "build-idle")
	f.addBuild(t, fresh.ID, "build-fresh")
	f.age(t, idle.ID, longAgo)
	report := f.service.Sweep(context.Background())
	if report.Removed != 1 || report.Failed != 0 {
		t.Fatalf("report = %+v", report)
	}
	if !f.gone(t, idle) {
		t.Error("the idle preview's row, app or builds remain")
	}
	if f.gone(t, fresh) || f.builds(t, fresh.ID) != 1 {
		t.Error("a preview pushed to recently was removed")
	}
	if again := f.service.Sweep(context.Background()); again.Removed != 0 || again.Failed != 0 {
		t.Errorf("a second pass found work: %+v", again)
	}
}

// A teardown that fails leaves the row REMOVING and its app in place; the sweep finishes it once the grace has passed.
func TestSweep_RetriesARemovalThatFailedHalfWay(t *testing.T) {
	f := newFixture(t).alone(t)
	teardown := &countingTeardown{}
	service := f.withTeardown(teardown)
	preview := f.open(t, 1)
	f.addBuild(t, preview.ID, "build-1")
	teardown.failWith(errors.New("cluster unreachable"))
	if err := service.Remove(context.Background(), f.project, f.parent, preview.ID); err == nil {
		t.Fatal("a failed teardown reported success")
	}
	if f.gone(t, preview) || f.builds(t, preview.ID) != 1 {
		t.Fatal("a failed teardown dropped the row or the builds while the app may run")
	}
	if report := service.Sweep(context.Background()); report.Removed != 0 || report.Failed != 0 {
		t.Fatalf("the sweep took over a removal that is still within its grace: %+v", report)
	}
	f.age(t, preview.ID, time.Hour)
	teardown.failWith(nil)
	if report := service.Sweep(context.Background()); report.Removed != 1 {
		t.Fatalf("report = %+v", report)
	}
	if !f.gone(t, preview) || teardown.took.Load() != 1 {
		t.Errorf("gone = %v, deletes taking effect = %d", f.gone(t, preview), teardown.took.Load())
	}
}

// Every trigger at once: the app is deleted once, the row and builds go, and no caller reports anything but a lost race.
func TestRemove_ConcurrentTeardownDeletesTheAppOnce(t *testing.T) {
	f := newFixture(t).alone(t)
	teardown := &countingTeardown{}
	service := f.withTeardown(teardown)
	preview := f.open(t, 1)
	f.addBuild(t, preview.ID, "build-1")
	f.age(t, preview.ID, longAgo)
	var wg sync.WaitGroup
	start := make(chan struct{})
	run := func(do func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := do(); err != nil && !errors.Is(err, apppreviews.ErrNotFound) {
				t.Errorf("a caller reported: %v", err)
			}
		}()
	}
	for range 4 {
		run(func() error { return service.Remove(context.Background(), f.project, f.parent, preview.ID) })
		run(func() error { return service.RemoveByNumber(context.Background(), f.project, f.parent, preview.Number) })
		run(func() error { return service.RemoveAllInProject(context.Background(), f.project) })
		run(func() error {
			if report := service.Sweep(context.Background()); report.Failed != 0 {
				return errors.New("the sweep failed a removal")
			}
			return nil
		})
	}
	close(start)
	wg.Wait()
	if !f.gone(t, preview) {
		t.Fatal("the preview was not removed whole by the callers alone")
	}
	if took := teardown.took.Load(); took != 1 {
		t.Fatalf("the app was deleted %d times, want once", took)
	}
	if err := service.Remove(context.Background(), f.project, f.parent, preview.ID); !errors.Is(err, apppreviews.ErrNotFound) {
		t.Errorf("removing it again: %v", err)
	}
}

func TestRemove_OnlyWithTheRightProjectAndApp(t *testing.T) {
	f := newFixture(t)
	preview := f.open(t, 1)
	ctx := context.Background()
	if err := f.service.Remove(ctx, "proj-other", f.parent, preview.ID); !errors.Is(err, apppreviews.ErrNotFound) {
		t.Errorf("another project: %v", err)
	}
	if err := f.service.Remove(ctx, f.project, "app-other", preview.ID); !errors.Is(err, apppreviews.ErrNotFound) {
		t.Errorf("another app: %v", err)
	}
	if err := f.service.RemoveByNumber(ctx, "proj-other", f.parent, preview.Number); err != nil {
		t.Errorf("another project's pull request number: %v", err)
	}
	if f.gone(t, preview) {
		t.Fatal("a call with the wrong project or app removed the preview")
	}
}

func TestRemoveAllInProject_TakesEveryPreviewAndNoOtherProjects(t *testing.T) {
	f := newFixture(t)
	first, second := f.open(t, 1), f.open(t, 2)
	f.addBuild(t, first.ID, "build-1")
	neighbourApp := "app-neighbour"
	if _, err := f.db.Exec(`INSERT INTO projects (id, org_id, name, status) VALUES ('prj-nnnnnnnnnnnn', 'org-pv', 'neighbour', 'ACTIVE') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO apps (project_id, id, name, status, doc, container_id) VALUES ('proj-neighbour', $1, $1, 'RUNNING', '{}', 'prj-nnnnnnnnnnnn')`, neighbourApp); err != nil {
		t.Fatal(err)
	}
	store := apppreviews.NewPostgresStore(f.db)
	neighbour, err := store.Open(context.Background(), candidate("proj-neighbour", neighbourApp, 1), 3, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.RemoveAllInProject(context.Background(), f.project); err != nil {
		t.Fatal(err)
	}
	if !f.gone(t, first) || !f.gone(t, second) {
		t.Error("a preview of the project remains")
	}
	if held, err := store.Get(context.Background(), "proj-neighbour", neighbourApp, neighbour.ID); err != nil || held == nil {
		t.Errorf("another project's preview was removed: %+v, %v", held, err)
	}
	if err := f.service.RemoveAllInProject(context.Background(), f.project); err != nil {
		t.Errorf("a second pass: %v", err)
	}
}

// realTeardown is the app delete a preview's removal runs in production, over the real app store; it counts the
// deletes that took effect.
type realTeardown struct {
	deploys *service.AppDeployService
	took    atomic.Int32
}

func (r *realTeardown) PreviewRemoverWired() bool { return r.deploys.PreviewRemoverWired() }

func (r *realTeardown) DeleteApp(ctx context.Context, projectID, appID string, confirm bool) error {
	err := r.deploys.DeleteApp(ctx, projectID, appID, confirm)
	if err == nil {
		r.took.Add(1)
	}
	return err
}

// Two removals of one preview through the real AppDeployService.DeleteApp (its per-app lease, its status moves and its
// store delete) delete the app once and leave neither row nor builds.
func TestRemove_TwoRemovalsThroughTheRealAppDeleteDeleteOnce(t *testing.T) {
	f := newFixture(t).alone(t)
	deploys := service.NewAppDeployService(f.apps, apphost.NewPostgresDeployStore(f.db), k8s.NewMockClient(), fakestore.NewInstances(), nil, k8s.AppRenderOptions{})
	teardown := &realTeardown{deploys: deploys}
	svc := apppreviews.NewService(apppreviews.NewPostgresStore(f.db), f.apps, teardown, plans{perProject: 3},
		apppreviews.Options{Route: apphostRoute, MaxInstall: 50})
	deploys.SetPreviewRemover(svc)
	preview, err := svc.Open(context.Background(), apppreviews.Request{ProjectID: f.project, AppID: f.parent, Number: 1,
		CommitSHA: "1111111111111111111111111111111111111111", Actor: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	f.addBuild(t, preview.ID, "build-real")
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, remove := range []func() error{
		func() error { return svc.Remove(context.Background(), f.project, f.parent, preview.ID) },
		func() error { return svc.RemoveByNumber(context.Background(), f.project, f.parent, preview.Number) },
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := remove(); err != nil && !errors.Is(err, apppreviews.ErrNotFound) {
				t.Errorf("a removal reported: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if !f.gone(t, preview) {
		t.Fatal("the preview's row, app or builds remain")
	}
	if took := teardown.took.Load(); took != 1 {
		t.Fatalf("the real app delete took effect %d times, want once", took)
	}
}

// toggleStanding says serving until switched off, or until flipAfter looks have been made (zero: never flips).
type toggleStanding struct {
	off       atomic.Bool
	looks     atomic.Int32
	flipAfter int32
}

func (s *toggleStanding) Serving(context.Context, string) (bool, error) {
	if s.flipAfter > 0 && s.looks.Add(1) > s.flipAfter {
		s.off.Store(true)
	}
	return !s.off.Load(), nil
}

func (f fixture) withStanding(standing apppreviews.Standing) *apppreviews.Service {
	return apppreviews.NewService(apppreviews.NewPostgresStore(f.db), f.apps, storeTeardown{f.apps}, plans{perProject: 3},
		apppreviews.Options{Route: apphostRoute, MaxInstall: 50, Standing: standing})
}

func (f fixture) leftBehind(t *testing.T) (rows, apps int) {
	t.Helper()
	if err := f.db.QueryRow(`SELECT count(*) FROM app_previews WHERE project_id = $1`, f.project).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRow(`SELECT count(*) FROM apps WHERE project_id = $1 AND preview_of IS NOT NULL`, f.project).Scan(&apps); err != nil {
		t.Fatal(err)
	}
	return rows, apps
}

func (f fixture) openAt(service *apppreviews.Service, number int) error {
	_, err := service.Open(context.Background(), apppreviews.Request{ProjectID: f.project, AppID: f.parent, Number: number,
		CommitSHA: "1111111111111111111111111111111111111111", Actor: "u1"})
	return err
}

func TestOpen_AProjectNotServingOpensNothing(t *testing.T) {
	f := newFixture(t).alone(t)
	standing := &toggleStanding{}
	standing.off.Store(true)
	if err := f.openAt(f.withStanding(standing), 1); !errors.Is(err, apppreviews.ErrProjectNotServing) {
		t.Fatalf("err = %v", err)
	}
	if rows, apps := f.leftBehind(t); rows != 0 || apps != 0 {
		t.Fatalf("rows %d, preview apps %d", rows, apps)
	}
}

// A stop that began after the open's first look but before its row: the open's second look takes the row back.
func TestOpen_AProjectStoppedBetweenTheFirstLookAndTheRowLeavesNothing(t *testing.T) {
	f := newFixture(t).alone(t)
	standing := &toggleStanding{flipAfter: 1}
	if err := f.openAt(f.withStanding(standing), 1); !errors.Is(err, apppreviews.ErrProjectNotServing) {
		t.Fatalf("err = %v", err)
	}
	if rows, apps := f.leftBehind(t); rows != 0 || apps != 0 {
		t.Fatalf("rows %d, preview apps %d: a late push outlived the stop", rows, apps)
	}
}

// A push racing the project's stop (the state turns, then every preview is removed): whichever wins, nothing is left.
// It is probabilistic; the deterministic guard is the test above that flips the standing between the two looks.
func TestOpen_APushRacingAProjectStopLeavesNoPreviewBehind(t *testing.T) {
	f := newFixture(t).alone(t)
	for number := 1; number <= 25; number++ {
		standing := &toggleStanding{}
		service := f.withStanding(standing)
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			if err := f.openAt(service, number); err != nil && !errors.Is(err, apppreviews.ErrProjectNotServing) && !errors.Is(err, apppreviews.ErrRemoving) {
				t.Errorf("push %d: %v", number, err)
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			standing.off.Store(true)
			if err := service.RemoveAllInProject(context.Background(), f.project); err != nil {
				t.Errorf("stop %d: %v", number, err)
			}
		}()
		close(start)
		wg.Wait()
		if rows, apps := f.leftBehind(t); rows != 0 || apps != 0 {
			t.Fatalf("round %d: rows %d, preview apps %d left after the stop", number, rows, apps)
		}
	}
}

// A stop that listed its rows before a late open made its own, or failed, leaves a row: the sweep takes it once the project is down.
func TestSweep_RemovesAPreviewOfAProjectThatStoppedServing(t *testing.T) {
	f := newFixture(t).alone(t)
	standing := &toggleStanding{}
	service := f.withStanding(standing)
	preview := f.open(t, 1)
	if err := f.openAt(service, 2); err != nil {
		t.Fatal(err)
	}
	if report := service.Sweep(context.Background()); report.Removed != 0 {
		t.Fatalf("a serving project lost previews: %+v", report)
	}
	standing.off.Store(true)
	if report := service.Sweep(context.Background()); report.Failed != 0 || report.Removed != 2 {
		t.Fatalf("report = %+v", report)
	}
	if rows, apps := f.leftBehind(t); rows != 0 || apps != 0 || !f.gone(t, preview) {
		t.Fatalf("rows %d, preview apps %d left", rows, apps)
	}
}
