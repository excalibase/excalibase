//go:build integration

package apphost_test

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// The notice that a release gave an app up belongs to one caller at a time, and never outlives the start of the app.
func TestPGAppStore_NotStartedIsClaimedOnce(t *testing.T) {
	ensureProjects(t, "proj_notstarted")
	store := newPGAppStore(t)
	app := sampleApp("proj_notstarted", "app_notstarted", "web")
	if err := store.Create(app, 5); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	claim := func(when string, at time.Time, want bool) {
		t.Helper()
		got, err := store.ClaimNotStarted(app.ProjectID, app.ID, at, at.Add(-23*time.Hour), at.Add(-time.Minute))
		if err != nil || got != want {
			t.Errorf("%s: claimed %v %v, want %v", when, got, err, want)
		}
	}
	end := func(told bool, want string) {
		t.Helper()
		if err := store.EndNotStarted(app.ProjectID, app.ID, told); err != nil {
			t.Fatal(err)
		}
		kind := ""
		if got, _ := store.Get(app.ProjectID, app.ID); got.Suspension != nil {
			kind = got.Suspension.Kind
		}
		if kind != want {
			t.Errorf("ended, told %v: %q, want %q", told, kind, want)
		}
	}
	claim("first", now, true)
	claim("another at once", now, false)
	claim("the first one died", now.Add(2*time.Minute), true)
	end(false, "")
	claim("the mail did not go out", now.Add(3*time.Minute), true)
	end(true, apphost.SuspensionNotStarted)
	claim("they know", now.Add(22*time.Hour), false)
	claim("the next day", now.Add(24*time.Hour), true)
	if err := store.RecordSuspension(app.ProjectID, app.ID, nil); err != nil { // started while the mail was on its way
		t.Fatal(err)
	}
	end(true, "")
	if err := store.RecordSuspension(app.ProjectID, app.ID, &apphost.Suspension{Kind: apphost.SuspensionCrashLoop, At: now}); err != nil {
		t.Fatal(err)
	}
	end(true, apphost.SuspensionCrashLoop) // another stop is not renamed
	claim("stopped for crashes before", now, true)
	if got, err := store.ClaimNotStarted(app.ProjectID, "app_gone", now, now, now); err != nil || got {
		t.Errorf("an app that is gone: %v %v", got, err)
	}
}
