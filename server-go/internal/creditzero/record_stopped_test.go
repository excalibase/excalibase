package creditzero

import (
	"context"
	"errors"
	"testing"
	"time"
)

// stoppedRows is the store's answer when a pass asks for the rows of stopped apps that have none.
type stoppedRows struct{ recordErr error }

func (r stoppedRows) RecordStopped(context.Context) error { return r.recordErr }

// Rows that cannot be written again hold up nobody: the pass says so and goes on.
func TestAPassGoesOnWhenTheRowsOfStoppedAppsCannotBeWritten(t *testing.T) {
	away := errors.New("the database is away")
	r := newRig(OrgState{OrgID: "org-1", Tier: "FREE"})
	r.store.recordErr = away
	r.store.paused["org-1"] = []Paused{{Kind: KindApp, ProjectID: "proj-a1", ServiceID: "a1", PausedAt: epoch.Add(-time.Hour)}}
	if err := r.enforcer.Pass(context.Background()); !errors.Is(err, away) {
		t.Errorf("err = %v, want %v", err, away)
	}
	if len(r.store.paused["org-1"]) != 0 {
		t.Errorf("the paused app was not resumed: %v", *r.events)
	}
}
