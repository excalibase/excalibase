package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1373: a project deletion pauses the apps. Undoing it keeps the record of which of them ran, nothing
// starts by itself, and the record ends once somebody starts, deploys or pauses the app.

const ownerPausedApp = "app-paused-by-owner"

type undoneLab struct {
	*goesOnLab
	apps    *lifecycleFixture
	project string
}

func newUndoneLab(t *testing.T) *undoneLab { return newUndoneLabOf(t, graceProject) }

// newUndoneLabOf puts the apps in the project named: the harness's own has a database.
func newUndoneLabOf(t *testing.T, project string) *undoneLab {
	t.Helper()
	l := newGoesOnLab(t)
	if project != graceProject {
		// The plan has one slot: this project is the organisation's only one.
		if err := l.store.Delete(graceProject); err != nil {
			t.Fatalf("free the slot: %v", err)
		}
		if err := l.store.Create(&domain.DatabaseInstance{
			ProjectID: project, OrgID: "org1", Status: "ACTIVE", NoDatabase: true,
			DeploymentMode: domain.ModeK8s, Namespace: "org1-" + project,
		}); err != nil {
			t.Fatalf("create: %v", err)
		}
	}
	f := newLifecycleFixture(t, apphost.StatusRunning)
	delete(f.apps.apps, f.app.ProjectID+"/"+f.app.ID)
	f.app.ProjectID = project
	f.apps.apps[project+"/"+f.app.ID] = f.app
	paused := sampleDeployAppWithID(ownerPausedApp)
	paused.ProjectID, paused.Status = project, apphost.StatusStopped
	f.apps.apps[project+"/"+paused.ID] = paused
	f.svc.instances = l.store
	claimer := newInProcessOperationClaimer()
	f.svc.SetOperationClaimer(claimer)
	l.svc.SetOperationClaimer(claimer)
	l.pauses.claimer = claimer
	f.svc.runtime = &resumedIsNotPaused{MockClient: f.kube, resumed: map[string]bool{}}
	f.svc.SetDiskLimits(fixedDiskLimit{maxBytes: 20 << 30})
	l.svc.SetProjectWorkloadStopper(f.svc)
	return &undoneLab{goesOnLab: l, apps: f, project: project}
}

// resumedIsNotPaused answers as the cluster does: a resume that finished lifts the pause.
type resumedIsNotPaused struct {
	*k8s.MockClient
	mu      sync.Mutex
	resumed map[string]bool
}

func (r *resumedIsNotPaused) set(key string, resumed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resumed[key] = resumed
}

func (r *resumedIsNotPaused) PausedAppReplicas(ctx context.Context, namespace, appID, appName string) (int, error) {
	r.mu.Lock()
	up := r.resumed[namespace+"/"+appID]
	r.mu.Unlock()
	if up {
		return 0, k8s.ErrAppNotPaused
	}
	return r.MockClient.PausedAppReplicas(ctx, namespace, appID, appName)
}

func (r *resumedIsNotPaused) ResumeAppWorkload(ctx context.Context, namespace, appID, appName string, tier domain.TierType, timeout time.Duration) error {
	err := r.MockClient.ResumeAppWorkload(ctx, namespace, appID, appName, tier, timeout)
	if err == nil {
		r.set(namespace+"/"+appID, true)
	}
	return err
}

func (r *resumedIsNotPaused) PauseAppWorkload(ctx context.Context, namespace, appID string) error {
	err := r.MockClient.PauseAppWorkload(ctx, namespace, appID)
	if err == nil {
		r.set(namespace+"/"+appID, false)
	}
	return err
}

func (l *undoneLab) deleteAndUndo(t *testing.T) {
	t.Helper()
	row, err := l.store.FindByProjectID(l.project)
	if err != nil {
		t.Fatal(err)
	}
	row.DeletionProtection = boolPtr(false)
	if err := l.store.Update(row); err != nil {
		t.Fatalf("unprotect: %v", err)
	}
	if _, err := l.svc.ScheduleDeletion(context.Background(), l.project, DeprovisionOptions{}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := l.svc.CancelDeletion(context.Background(), l.project); err != nil {
		t.Fatalf("undo: %v", err)
	}
}

func (l *undoneLab) resume(t *testing.T) {
	t.Helper()
	if err := l.pauses.Resume(context.Background(), l.project); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if got := l.row(t).Status; got != "ACTIVE" {
		t.Fatalf("project = %s, want ACTIVE", got)
	}
}

func (l *undoneLab) app() *apphost.App { return l.apps.apps.apps[l.project+"/"+l.apps.app.ID] }

func (l *undoneLab) starts() int {
	n := 0
	for _, call := range l.apps.kube.Calls {
		if strings.HasPrefix(call, "ResumeAppWorkload:") {
			n++
		}
	}
	return n
}

func (l *undoneLab) requireStatus(t *testing.T, ran string) {
	t.Helper()
	if got := l.apps.apps.statusOf(l.project, l.apps.app.ID); got != ran {
		t.Errorf("the app that ran is %s, want %s", got, ran)
	}
	if got := l.apps.apps.statusOf(l.project, ownerPausedApp); got != apphost.StatusStopped {
		t.Errorf("the app its owner paused is %s, want it left paused", got)
	}
}

// requireNamed: the app that ran is paused and still named, the one its owner had paused is not.
func (l *undoneLab) requireNamed(t *testing.T) {
	t.Helper()
	l.requireStatus(t, apphost.StatusStopped)
	if !l.app().StoppedByDeletion {
		t.Error("the app that ran is not named any more")
	}
	if l.apps.apps.apps[l.project+"/"+ownerPausedApp].StoppedByDeletion {
		t.Error("the app its owner had paused is named")
	}
}

func (l *undoneLab) requireEnded(t *testing.T) {
	t.Helper()
	if l.app().StoppedByDeletion || l.app().LeftForOwner {
		t.Error("the record stays")
	}
}

func (l *undoneLab) start(t *testing.T) error {
	t.Helper()
	_, err := l.apps.svc.ResumeApp(context.Background(), l.project, l.apps.app.ID, "dev-1")
	return err
}

func (l *undoneLab) deleteUndoResume(t *testing.T) {
	t.Helper()
	l.deleteAndUndo(t)
	l.resume(t)
}

func TestAnUndoneDeletionNamesTheAppsThatRanAndStartsNone(t *testing.T) {
	cases := map[string]func(*testing.T, *undoneLab){
		"deleted and undone once": func(t *testing.T, l *undoneLab) { l.deleteUndoResume(t) },
		"twice without a resume":  func(t *testing.T, l *undoneLab) { l.deleteAndUndo(t); l.deleteUndoResume(t) },
		"twice with a resume":     func(t *testing.T, l *undoneLab) { l.deleteUndoResume(t); l.deleteUndoResume(t) },
		"an app with a disk": func(t *testing.T, l *undoneLab) {
			l.app().Disk = &apphost.AppDisk{Size: "1Gi", MountPath: "/data"}
			l.deleteUndoResume(t)
		},
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			l := newUndoneLab(t)
			arrange(t, l)
			l.requireNamed(t)
			if l.starts() != 0 {
				t.Errorf("%d starts, want none by itself", l.starts())
			}
		})
	}
}

// A project without a database has no resume: its apps are named as soon as the deletion is undone.
func TestAProjectWithoutADatabaseNamesItsAppsAtOnce(t *testing.T) {
	l := newUndoneLabOf(t, "app-only")
	l.deleteAndUndo(t)
	l.requireNamed(t)
	if l.starts() != 0 {
		t.Errorf("%d starts, want none by itself", l.starts())
	}
}

func TestManyAppsAreAllNamed(t *testing.T) {
	l := newUndoneLab(t)
	const many = 40
	for i := range many {
		app := sampleDeployAppWithID(fmt.Sprintf("app-many-%d", i))
		app.ProjectID, app.Status = l.project, apphost.StatusRunning
		l.apps.apps.apps[l.project+"/"+app.ID] = app
	}
	l.deleteUndoResume(t)
	named := 0
	for _, app := range l.apps.apps.apps {
		if app.StoppedByDeletion && app.Status == apphost.StatusStopped {
			named++
		}
	}
	if named != many+1 {
		t.Errorf("%d apps named, want %d", named, many+1)
	}
}

// A project paused before it was deleted can still have apps that run: they are named too.
func TestAnAppThatRanInAPausedProjectIsNamed(t *testing.T) {
	l := newUndoneLab(t)
	if err := l.pauses.Pause(context.Background(), l.project, domain.PauseReasonManual); err != nil {
		t.Fatal(err)
	}
	l.deleteUndoResume(t)
	l.requireNamed(t)
}

func TestAnOrdinaryPauseAndResumeNamesNothing(t *testing.T) {
	l := newUndoneLab(t)
	if err := l.pauses.Pause(context.Background(), l.project, domain.PauseReasonManual); err != nil {
		t.Fatal(err)
	}
	l.resume(t)
	l.requireEnded(t)
}

func TestTheOwnerEndsTheRecordOfAnUndoneDeletion(t *testing.T) {
	ctx := context.Background()
	cases := map[string]func(*testing.T, *undoneLab){
		"starts the app": func(t *testing.T, l *undoneLab) {
			if err := l.start(t); err != nil {
				t.Fatal(err)
			}
		},
		"keeps it paused": func(t *testing.T, l *undoneLab) {
			if _, err := l.apps.svc.PauseApp(ctx, l.project, l.apps.app.ID); err != nil {
				t.Fatal(err)
			}
		},
		"deploys it": func(t *testing.T, l *undoneLab) {
			if _, err := l.apps.svc.DeployApp(ctx, l.project, l.apps.app.ID, "dev-1"); err != nil {
				t.Fatal(err)
			}
		},
		"the platform suspends it": func(t *testing.T, l *undoneLab) {
			if _, err := l.apps.svc.StopApp(ctx, l.project, l.apps.app.ID); err != nil {
				t.Fatal(err)
			}
		},
		"the platform stops it for loading code": func(t *testing.T, l *undoneLab) {
			l.app().Status = apphost.StatusFailed // a start of the owner failed
			succeededDeployWith(l.apps, literal("LD_PRELOAD", "/tmp/x.so"))
			if _, stopped, err := l.apps.svc.StopAppLoadingCode(ctx, l.project, l.apps.app.ID); err != nil || !stopped {
				t.Fatalf("stopped %t: %v", stopped, err)
			}
		},
	}
	for name, do := range cases {
		t.Run(name, func(t *testing.T) {
			l := newUndoneLab(t)
			l.deleteUndoResume(t)
			do(t, l)
			l.requireEnded(t)
		})
	}
}

func TestAStartThatFailsStaysNamedAndSaysWhy(t *testing.T) {
	cases := map[string]func(*undoneLab){
		"no room in the cluster": func(l *undoneLab) { l.apps.kube.Capacity = k8s.ClusterCapacity{} },
		"over the plan":          func(l *undoneLab) { l.apps.apps.transitionErr = errors.New("over the plan") },
		"the image is gone":      func(l *undoneLab) { l.apps.kube.AppResumeErr = k8s.ErrAppRollout },
		"the cluster is silent":  func(l *undoneLab) { l.apps.kube.AppResumeErr = errClusterCut },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			l := newUndoneLab(t)
			l.deleteUndoResume(t)
			breakIt(l)
			if err := l.start(t); err == nil {
				t.Fatal("the start did not fail")
			}
			if !l.app().StoppedByDeletion || l.app().LifecycleFailure == nil {
				t.Errorf("named %t, says %+v", l.app().StoppedByDeletion, l.app().LifecycleFailure)
			}
		})
	}
}

func TestTwoStartsAtOnceStartTheAppOnce(t *testing.T) {
	l := newUndoneLab(t)
	l.deleteUndoResume(t)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.start(t); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if l.starts() != 1 {
		t.Errorf("%d starts, want 1", l.starts())
	}
	l.requireEnded(t)
}

// Main's own path: a deletion given up starts what it stopped, never what an earlier, undone one left paused.
func TestAGivenUpDeletionLeavesTheAppsOfAnEarlierDeletionPaused(t *testing.T) {
	l := newUndoneLab(t)
	l.deleteUndoResume(t)
	ctx := context.Background()
	if err := l.apps.svc.MarkAppsForDeletion(ctx, l.project); err != nil {
		t.Fatal(err)
	}
	if err := l.apps.svc.ResumeAppsStoppedForDeletion(ctx, l.project); err != nil {
		t.Fatal(err)
	}
	l.requireNamed(t)
	if l.starts() != 0 {
		t.Errorf("%d starts of an app left from an earlier deletion", l.starts())
	}
}

// Deploying leaves the record of a deletion that is still under way as main does: it can yet be given up.
func TestADeployDuringADeletionKeepsItsRecord(t *testing.T) {
	l := newUndoneLab(t)
	if err := l.apps.svc.MarkAppsForDeletion(context.Background(), l.project); err != nil {
		t.Fatal(err)
	}
	if _, err := l.apps.svc.DeployApp(context.Background(), l.project, l.apps.app.ID, "dev-1"); err != nil {
		t.Fatal(err)
	}
	if !l.app().StoppedByDeletion {
		t.Error("the record of the deletion under way was dropped")
	}
}

func TestARecordThatCannotBeKeptAtSchedulingStillNamesTheApp(t *testing.T) {
	l := newUndoneLab(t)
	l.apps.apps.leaveErr = errClusterCut
	l.deleteUndoResume(t)
	l.requireNamed(t)
}

func TestARecordThatCannotBeEndedFailsNoStartPauseOrDeploy(t *testing.T) {
	ctx := context.Background()
	l := newUndoneLab(t)
	l.deleteUndoResume(t)
	l.apps.apps.recordErr = errClusterCut

	if _, err := l.apps.svc.DeployApp(ctx, l.project, l.apps.app.ID, "dev-1"); err != nil {
		t.Errorf("deploy: %v", err)
	}
	if err := l.start(t); err != nil {
		t.Errorf("start: %v", err)
	}
	if _, err := l.apps.svc.PauseApp(ctx, l.project, l.apps.app.ID); err != nil {
		t.Errorf("pause: %v", err)
	}
	calls := slices.Clone(l.apps.kube.Calls)
	if !slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "ResumeAppWorkload:") }) {
		t.Errorf("calls %v: nothing was started", calls)
	}
}

type unkeptServing struct{ *keptServing }

func (u unkeptServing) LeaveAppsToTheirOwner(context.Context, string) error { return errClusterCut }

// Keeping the record is never what stops a deletion: a failure there is logged.
func TestARecordThatCannotBeKeptDoesNotFailTheSchedule(t *testing.T) {
	l, kept := servingLab(t)
	l.svc.SetProjectWorkloadStopper(unkeptServing{kept})

	if _, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatalf("ScheduleDeletion: %v", err)
	}
	l.requireScheduled(t, false)
}

func TestLeavingTheAppsSaysWhenTheyCannotBeRead(t *testing.T) {
	l := newUndoneLab(t)
	l.apps.apps.listErr = errClusterCut

	if err := l.apps.svc.LeaveAppsToTheirOwner(context.Background(), l.project); !errors.Is(err, errClusterCut) {
		t.Errorf("err = %v", err)
	}
}

// An upgrade left open goes back to UPGRADING on an undo and ends ACTIVE with no resume.
func TestADeletedAndUndoneOpenUpgradeNamesItsApps(t *testing.T) {
	l := newUndoneLab(t)
	row := l.row(t)
	row.Status, row.CurrentStep = string(domain.StatusUpgrading), domain.MajorUpgradeStepWaiting
	if err := l.store.Update(row); err != nil {
		t.Fatal(err)
	}
	l.deleteAndUndo(t)
	l.requireNamed(t)
}

// The page that asks to keep an app paused may be old: an app somebody has started since runs on.
func TestKeepingAnAppPausedNeverStopsOneThatRuns(t *testing.T) {
	l := newUndoneLab(t)
	l.deleteUndoResume(t)
	if err := l.start(t); err != nil {
		t.Fatal(err)
	}
	_, err := l.apps.svc.KeepAppPaused(context.Background(), l.project, l.apps.app.ID)
	if !errors.Is(err, apphost.ErrAppStatusConflict) || !strings.Contains(err.Error(), "left as it is") {
		t.Errorf("err = %v, want that it was left as it is", err)
	}
	l.requireStatus(t, apphost.StatusRunning)
}

func TestKeepingAnAppPausedWhileItStartsLeavesTheStart(t *testing.T) {
	l := newUndoneLab(t)
	l.deleteUndoResume(t)
	app := l.app()
	if _, err := l.apps.apps.Transition(l.project, app.ID, []string{apphost.StatusStopped}, apphost.StatusResuming); err != nil {
		t.Fatal(err)
	}
	if _, err := l.apps.svc.KeepAppPaused(context.Background(), l.project, app.ID); !errors.Is(err, apphost.ErrAppStatusConflict) {
		t.Errorf("err = %v, want a refusal", err)
	}
	l.requireStatus(t, apphost.StatusResuming)
}

func TestKeepingAnAppPausedEndsTheRecordAndTwiceIsNoHarm(t *testing.T) {
	l := newUndoneLab(t)
	l.deleteUndoResume(t)
	for range 2 {
		if _, err := l.apps.svc.KeepAppPaused(context.Background(), l.project, l.apps.app.ID); err != nil {
			t.Fatal(err)
		}
		l.requireStatus(t, apphost.StatusStopped)
		l.requireEnded(t)
	}
	if _, err := l.apps.svc.KeepAppPaused(context.Background(), l.project, "app_missing"); !errors.Is(err, apphost.ErrAppNotFound) {
		t.Errorf("a missing app: %v", err)
	}
}

func TestARecordThatCannotBeEndedByKeepingIsSaid(t *testing.T) {
	l := newUndoneLab(t)
	l.deleteUndoResume(t)
	l.apps.apps.recordErr = errors.New("disk full")
	if _, err := l.apps.svc.KeepAppPaused(context.Background(), l.project, l.apps.app.ID); err == nil {
		t.Error("reported as kept")
	}
	l.requireNamed(t)
}
