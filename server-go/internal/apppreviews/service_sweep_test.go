package apppreviews

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func sweepService(store *fakeStore, apps *fakeApps, teardown *fakeTeardown, lifetime time.Duration) *Service {
	return NewService(store, apps, teardown, fakeLimits{perProject: 3}, Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50,
		Lifetime: lifetime, Now: func() time.Time { return time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC) }})
}

func siblingOf(id string) map[string]*apphost.App { return siblingOfApp(id, testApp) }

func siblingOfApp(id, parent string) map[string]*apphost.App {
	return map[string]*apphost.App{"pv-" + id: {ID: "pv-" + id, ProjectID: testProject, PreviewOf: parent}}
}

func TestSweep_RemovesAnIdlePreviewsAppThenItsRow(t *testing.T) {
	store := &fakeStore{due: []*Preview{{ID: "pv1", AppID: testApp, ProjectID: testProject}}}
	teardown := &fakeTeardown{}
	report := sweepService(store, &fakeApps{siblings: siblingOf("pv1")}, teardown, 48*time.Hour).Sweep(context.Background())
	if report.Removed != 1 || report.Failed != 0 {
		t.Fatalf("report = %+v", report)
	}
	if len(teardown.deleted) != 1 || teardown.deleted[0] != "pv-pv1" || len(store.deleted) != 1 || len(store.claimed) != 1 {
		t.Fatalf("teardown %v deleted %v claimed %v", teardown.deleted, store.deleted, store.claimed)
	}
}

func TestSweep_IdleMeansNoPushForTheLifetime_StuckRemovalsWaitOutTheGrace(t *testing.T) {
	store := &fakeStore{}
	sweepService(store, &fakeApps{}, &fakeTeardown{}, 48*time.Hour).Sweep(context.Background())
	if store.idleFor != 48*time.Hour || store.stuckFor != RemovalGrace {
		t.Errorf("idleFor = %v, stuckFor = %v", store.idleFor, store.stuckFor)
	}
}

func TestSweep_DefaultLifetimeIsTwoWeeks(t *testing.T) {
	store := &fakeStore{}
	sweepService(store, &fakeApps{}, &fakeTeardown{}, 0).Sweep(context.Background())
	if store.idleFor != 14*24*time.Hour {
		t.Errorf("idleFor = %v", store.idleFor)
	}
}

func TestSweep_StopsWhenLeadershipIsGone(t *testing.T) {
	store := &fakeStore{due: []*Preview{{ID: "pv1", AppID: testApp, ProjectID: testProject}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	teardown := &fakeTeardown{}
	sweepService(store, &fakeApps{siblings: siblingOf("pv1")}, teardown, time.Hour).Sweep(ctx)
	if len(store.claimed) != 0 || len(teardown.deleted) != 0 {
		t.Fatalf("claimed %v deleted %v after the context ended", store.claimed, teardown.deleted)
	}
}

// A push, or another sweeper, got to the preview after the list: the claim refuses and nothing is torn down.
func TestSweep_APreviewNoLongerDueIsLeftAlone(t *testing.T) {
	store := &fakeStore{due: []*Preview{{ID: "pv1", AppID: testApp, ProjectID: testProject}}, claimErr: map[string]error{"pv1": ErrNotFound}}
	teardown := &fakeTeardown{}
	report := sweepService(store, &fakeApps{siblings: siblingOf("pv1")}, teardown, time.Hour).Sweep(context.Background())
	if report.Removed != 0 || report.Failed != 0 || len(teardown.deleted) != 0 || len(store.deleted) != 0 {
		t.Fatalf("report %+v teardown %v deleted %v", report, teardown.deleted, store.deleted)
	}
}

func TestSweep_AFailedTeardownKeepsTheRowAndTheRestStillGo(t *testing.T) {
	store := &fakeStore{due: []*Preview{{ID: "pv1", AppID: testApp, ProjectID: testProject}, {ID: "pv2", AppID: testApp, ProjectID: testProject}}}
	apps := &fakeApps{siblings: siblingOf("pv1")}
	for id, app := range siblingOf("pv2") {
		apps.siblings[id] = app
	}
	teardown := &fakeTeardown{errFor: map[string]error{"pv-pv1": errors.New("cluster unreachable")}}
	report := sweepService(store, apps, teardown, time.Hour).Sweep(context.Background())
	if report.Removed != 1 || report.Failed != 1 {
		t.Fatalf("report = %+v", report)
	}
	if len(store.deleted) != 1 || store.deleted[0] != "pv2" {
		t.Fatalf("deleted %v: the row of a preview whose app may still run must stay", store.deleted)
	}
}

// An app that is not this preview's is never deleted, and it does not keep the preview's row for ever.
func TestRemove_ASiblingThatIsNotThisPreviewsIsLeftAloneAndTheRowGoes(t *testing.T) {
	for name, sibling := range map[string]*apphost.App{
		"another app's preview": {ID: "pv-pv1", ProjectID: testProject, PreviewOf: "app-other"},
		"an app a person made":  {ID: "pv-pv1", ProjectID: testProject},
	} {
		store := &fakeStore{held: &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject}}
		teardown := &fakeTeardown{}
		apps := &fakeApps{siblings: map[string]*apphost.App{"pv-pv1": sibling}}
		err := newServiceWith(store, apps, teardown, 3, nil).Remove(context.Background(), testProject, testApp, "pv1")
		if err != nil || len(teardown.deleted) != 0 || len(store.deleted) != 1 {
			t.Errorf("%s: err %v teardown %v deleted %v", name, err, teardown.deleted, store.deleted)
		}
	}
}

// Two removals of one preview: the one that loses the row delete has nothing left to do.
func TestRemove_ARowRemovedByAnotherCallerIsDone(t *testing.T) {
	store := &fakeStore{held: &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject}, deleteErr: ErrNotFound}
	apps := &fakeApps{siblings: siblingOf("pv1")}
	if err := newServiceWith(store, apps, &fakeTeardown{}, 3, nil).Remove(context.Background(), testProject, testApp, "pv1"); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestRemoveByNumber_APreviewRemovedMeanwhileIsDone(t *testing.T) {
	store := &fakeStore{held: &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject, Number: 9}, deleteErr: ErrNotFound}
	service := newServiceWith(store, &fakeApps{siblings: siblingOf("pv1")}, &fakeTeardown{}, 3, nil)
	if err := service.RemoveByNumber(context.Background(), testProject, testApp, 9); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestRemoveAllInProject_RemovesEveryPreviewOfEveryApp(t *testing.T) {
	store := &fakeStore{inProject: []*Preview{{ID: "pv1", AppID: testApp, ProjectID: testProject}, {ID: "pv2", AppID: "app-2", ProjectID: testProject}}}
	store.getByID = map[string]*Preview{"pv1": store.inProject[0], "pv2": store.inProject[1]}
	apps := &fakeApps{siblings: siblingOfApp("pv1", testApp)}
	for id, app := range siblingOfApp("pv2", "app-2") {
		apps.siblings[id] = app
	}
	teardown := &fakeTeardown{}
	if err := newServiceWith(store, apps, teardown, 3, nil).RemoveAllInProject(context.Background(), testProject); err != nil {
		t.Fatal(err)
	}
	if len(teardown.deleted) != 2 || len(store.deleted) != 2 {
		t.Fatalf("teardown %v deleted %v", teardown.deleted, store.deleted)
	}
}

// One preview that stays does not keep the rest of the project's previews running.
func TestRemoveAllInProject_TriesEveryPreviewAndReportsTheFailure(t *testing.T) {
	store := &fakeStore{inProject: []*Preview{{ID: "pv1", AppID: testApp, ProjectID: testProject}, {ID: "pv2", AppID: testApp, ProjectID: testProject}}}
	store.getByID = map[string]*Preview{"pv1": store.inProject[0], "pv2": store.inProject[1]}
	apps := &fakeApps{siblings: siblingOf("pv1")}
	for id, app := range siblingOf("pv2") {
		apps.siblings[id] = app
	}
	teardown := &fakeTeardown{errFor: map[string]error{"pv-pv1": errors.New("pods remain")}}
	err := newServiceWith(store, apps, teardown, 3, nil).RemoveAllInProject(context.Background(), testProject)
	if err == nil || len(store.deleted) != 1 || store.deleted[0] != "pv2" {
		t.Fatalf("err %v deleted %v", err, store.deleted)
	}
}

// A project that stopped serving while a preview was being opened, or whose stop failed, keeps no preview past the next pass.
func TestSweep_RemovesThePreviewsOfAProjectThatIsNotServing(t *testing.T) {
	preview := &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject}
	store := &fakeStore{projects: []string{testProject}, inProject: []*Preview{preview}, getByID: map[string]*Preview{"pv1": preview}}
	teardown := &fakeTeardown{}
	service := NewService(store, &fakeApps{siblings: siblingOf("pv1")}, teardown, fakeLimits{perProject: 3},
		Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50, Standing: &fakeStanding{answers: []bool{false}}})
	if report := service.Sweep(context.Background()); report.Removed != 1 || report.Failed != 0 {
		t.Fatalf("report = %+v", report)
	}
	if len(teardown.deleted) != 1 || len(store.deleted) != 1 {
		t.Fatalf("teardown %v deleted %v", teardown.deleted, store.deleted)
	}
}

func TestSweep_LeavesAServingProjectsPreviewsAndRefusesToGuessWhenTheStandingIsUnreadable(t *testing.T) {
	for name, standing := range map[string]*fakeStanding{"serving": {answers: []bool{true}}, "unreadable": {err: errors.New("db down")}} {
		preview := &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject}
		store := &fakeStore{projects: []string{testProject}, inProject: []*Preview{preview}, getByID: map[string]*Preview{"pv1": preview}}
		teardown := &fakeTeardown{}
		service := NewService(store, &fakeApps{siblings: siblingOf("pv1")}, teardown, fakeLimits{perProject: 3},
			Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50, Standing: standing})
		report := service.Sweep(context.Background())
		if len(teardown.deleted) != 0 || report.Removed != 0 {
			t.Errorf("%s: removed %v, report %+v", name, teardown.deleted, report)
		}
	}
}

// An open whose second look cannot be read leaves a row it did not make unjudged: only a project known to be down takes it back.
func TestOpen_AnUnreadableSecondLookKeepsTheRowForTheSweep(t *testing.T) {
	store := &fakeStore{}
	standing := &failingSecondLook{}
	_, err := serviceWithStanding(store, &fakeApps{name: "web"}, &fakeTeardown{}, standing).Open(context.Background(), openRequest())
	if err == nil || errors.Is(err, ErrProjectNotServing) || len(store.deleted) != 0 {
		t.Fatalf("err %v deleted %v", err, store.deleted)
	}
}

type failingSecondLook struct{ calls int }

func (f *failingSecondLook) Serving(context.Context, string) (bool, error) {
	f.calls++
	if f.calls > 1 {
		return false, errors.New("db down")
	}
	return true, nil
}
