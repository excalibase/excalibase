//go:build integration

package postgres

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
)

// The staff page counts the apps a release gave up: not one that runs, not one its owner paused, not one still owed.
func TestTheAccountPageCountsOnlyTheAppsThatWereGivenUp(t *testing.T) {
	console, _, ctx := unsettledFixture(t)
	if err := console.Suspend(ctx, unsettledSuspension, []adminconsole.SuspendedApp{{ProjectID: "p-cust", AppID: "a-run", AppName: "a-run"}}); err != nil {
		t.Fatal(err)
	}
	if err := console.Unsuspend(ctx, "u-cust"); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name, statement string
		want            int
	}{
		{"owed", `UPDATE apps SET status = 'FAILED' WHERE id = 'a-run'`, 0},
		{"waits for its next try", `UPDATE abuse_suspension_apps SET start_after = clock_timestamp() + interval '10 minutes' WHERE user_id = 'u-cust'`, 0},
		{"given up", `UPDATE abuse_suspension_apps SET start_after = 'infinity' WHERE user_id = 'u-cust'`, 1},
		{"running", `UPDATE apps SET status = 'ACTIVE' WHERE id = 'a-run'`, 0},
		{"paused by its owner", `UPDATE apps SET status = 'PAUSED', doc = doc || '{"stoppedBy":"owner"}' WHERE id = 'a-run'`, 0},
		{"paused by the platform", `UPDATE apps SET doc = doc || '{"stoppedBy":"crash-guard"}' WHERE id = 'a-run'`, 1},
		{"paused by an older server, which writes no name", `UPDATE apps SET doc = doc - 'stoppedBy' WHERE id = 'a-run'`, 1},
	} {
		if _, err := console.db.ExecContext(ctx, step.statement); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		detail, err := console.ReadUserDetail(ctx, "u-cust")
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got := detail.Suspension.AppsGivenUp; got != step.want {
			t.Errorf("%s: %d given up, want %d", step.name, got, step.want)
		}
	}
	other, err := console.ReadUserDetail(ctx, "u-other")
	if err != nil || other.Suspension.AppsGivenUp != 0 {
		t.Errorf("another account: %v, %+v, want no app of this one", err, other)
	}
}
