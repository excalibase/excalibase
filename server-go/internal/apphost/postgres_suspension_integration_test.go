//go:build integration

package apphost_test

import (
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// EXC-1241: the mark of a deletion's stop survives a developer's edit and never moves the version.
func TestPGAppStore_StoppedByDeletion(t *testing.T) {
	ensureProjects(t, "proj_delstop_a")
	store := newPGAppStore(t)
	app := sampleApp("proj_delstop_a", "app_delstop_a", "web")
	if err := store.Create(app, 5); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordStoppedByDeletion(app.ProjectID, app.ID, true); err != nil {
		t.Fatalf("RecordStoppedByDeletion: %v", err)
	}
	got, _ := store.Get(app.ProjectID, app.ID)
	if !got.StoppedByDeletion || got.Version != 1 {
		t.Fatalf("stopped = %v version = %d", got.StoppedByDeletion, got.Version)
	}
	got.StoppedByDeletion = false
	if err := store.Update(got, got.Version); err != nil {
		t.Fatal(err)
	}
	if edited, _ := store.Get(app.ProjectID, app.ID); !edited.StoppedByDeletion {
		t.Fatal("an edit dropped the mark")
	}
	// EXC-1373: a scheduled deletion leaves the mark to the owner; an edit keeps that too.
	if err := store.LeaveStoppedForOwner(app.ProjectID, app.ID); err != nil {
		t.Fatalf("LeaveStoppedForOwner: %v", err)
	}
	left, _ := store.Get(app.ProjectID, app.ID)
	if !left.StoppedByDeletion || !left.LeftForOwner {
		t.Fatalf("stopped = %v left = %v", left.StoppedByDeletion, left.LeftForOwner)
	}
	left.LeftForOwner = false
	if err := store.Update(left, left.Version); err != nil {
		t.Fatal(err)
	}
	if edited, _ := store.Get(app.ProjectID, app.ID); !edited.LeftForOwner {
		t.Fatal("an edit dropped what the deletion left to the owner")
	}
	if err := store.RecordStoppedByDeletion(app.ProjectID, app.ID, false); err != nil {
		t.Fatal(err)
	}
	if ended, _ := store.Get(app.ProjectID, app.ID); ended.LeftForOwner {
		t.Fatal("what the deletion left to the owner stays")
	}
	if err := store.LeaveStoppedForOwner(app.ProjectID, app.ID); err != nil {
		t.Fatal(err)
	}
	if unmarked, _ := store.Get(app.ProjectID, app.ID); unmarked.StoppedByDeletion || unmarked.LeftForOwner {
		t.Fatal("an app without the mark was given one")
	}
	if cleared, _ := store.Get(app.ProjectID, app.ID); cleared.StoppedByDeletion {
		t.Fatal("the mark stays")
	}
	// Kept paused: only an app that is paused loses the mark.
	for status, want := range map[string]bool{apphost.StatusRunning: true, apphost.StatusResuming: true, apphost.StatusStopped: false} {
		if err := store.RecordStoppedByDeletion(app.ProjectID, app.ID, true); err != nil {
			t.Fatal(err)
		}
		anyStatus := []string{apphost.StatusCreated, apphost.StatusRunning, apphost.StatusResuming, apphost.StatusStopped}
		if _, err := store.Transition(app.ProjectID, app.ID, anyStatus, status); err != nil {
			t.Fatal(err)
		}
		if err := store.KeepStopped(app.ProjectID, app.ID); err != nil {
			t.Fatal(err)
		}
		if got, _ := store.Get(app.ProjectID, app.ID); got.StoppedByDeletion != want || got.Status != status {
			t.Errorf("%s: marked = %v, status = %s", status, got.StoppedByDeletion, got.Status)
		} else if kept := status == apphost.StatusStopped; kept != (got.StoppedBy == apphost.StopByOwner) || kept != got.LeftAlone() {
			t.Errorf("%s: named %q, left alone %v", status, got.StoppedBy, got.LeftAlone())
		}
	}
	if err := store.RecordStoppedByDeletion(app.ProjectID, "app_missing", true); !errors.Is(err, apphost.ErrAppNotFound) {
		t.Fatalf("missing app: %v", err)
	}
}

// EXC-839: the stop is observed state. It is listed for the guard, survives a
// developer's edit, and clearing it never moves the version.
func TestPGAppStore_Suspension(t *testing.T) {
	ensureProjects(t, "proj_susp_a")
	store := newPGAppStore(t)
	app := sampleApp("proj_susp_a", "app_susp_a", "web")
	if err := store.Create(app, 5); err != nil {
		t.Fatal(err)
	}
	suspension := &apphost.Suspension{Kind: apphost.SuspensionCrashLoop, Reason: "kept crashing (10 restarts in the last hour)",
		Restarts: 10, WindowMinutes: 60, At: time.Now().UTC().Truncate(time.Millisecond)}
	if err := store.RecordSuspension(app.ProjectID, app.ID, suspension); err != nil {
		t.Fatalf("RecordSuspension: %v", err)
	}
	got, _ := store.Get(app.ProjectID, app.ID)
	if got.Suspension == nil || got.Suspension.Restarts != 10 || got.Suspension.Reason != suspension.Reason || !got.Suspension.At.Equal(suspension.At) {
		t.Fatalf("suspension = %+v", got.Suspension)
	}
	if got.Version != app.Version {
		t.Fatalf("version moved %d -> %d", app.Version, got.Version)
	}

	edit := *got
	edit.Suspension = nil
	edit.Port = 9090
	if err := store.Update(&edit, got.Version); err != nil {
		t.Fatal(err)
	}
	if after, _ := store.Get(app.ProjectID, app.ID); after.Suspension == nil || after.Port != 9090 {
		t.Fatalf("an edit lost the suspension or was not applied: %+v", after)
	}

	if err := store.RecordSuspension(app.ProjectID, app.ID, nil); err != nil {
		t.Fatal(err)
	}
	if after, _ := store.Get(app.ProjectID, app.ID); after.Suspension != nil {
		t.Fatalf("cleared suspension remains: %+v", after.Suspension)
	}
	if err := store.RecordSuspension(app.ProjectID, "app_missing", nil); !errors.Is(err, apphost.ErrAppNotFound) {
		t.Fatalf("unknown app: %v", err)
	}
}

func TestPGAppStore_ListSuspendableListsRunningAndFailedAppsOnly(t *testing.T) {
	ensureProjects(t, "proj_susp_b")
	store := newPGAppStore(t)
	running := sampleApp("proj_susp_b", "app_susp_run", "web")
	created := sampleApp("proj_susp_b", "app_susp_new", "api")
	for _, app := range []*apphost.App{running, created} {
		if err := store.Create(app, 5); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Transition(running.ProjectID, running.ID, []string{running.Status}, apphost.StatusRunning); err != nil {
		t.Fatal(err)
	}
	listed, err := store.ListSuspendable()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, app := range listed {
		seen[app.ID] = true
	}
	if !seen[running.ID] || seen[created.ID] {
		t.Fatalf("listed %v, want the running app and not the one never deployed", seen)
	}
}
