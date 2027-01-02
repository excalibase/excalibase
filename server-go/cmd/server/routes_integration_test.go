//go:build integration

package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	testpg "github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// The queue as the server starts it, on a real database: a job it is told of runs to its end, the project is busy for a click
// until then and free after it, the note outside is made, and a stop waits for the runner.
func TestTheServerRunsAJobOfTheQueue(t *testing.T) {
	ctx := context.Background()
	store, url := testpg.NewWithURL(t)
	db, err := sql.Open("postgres", url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	gate := queueGate(config.AppConfig{ProvisionerMode: singleHostMode, StoragePath: t.TempDir()}, store, nil)
	claimer := openJobClaimer(service.NewAdvisoryOperationClaimer(store.LifecycleLock), store, gate)
	free := func() bool { return mayPause(t, claimer) }
	if !free() {
		t.Error("a project without a job is busy")
	}
	runs, goOn := make(chan struct{}), make(chan struct{})
	routes := map[string]duework.Route{"pause": {Name: "pause", Steps: []duework.Step{{Name: "stop", Do: func(context.Context, *storage.RouteJob) error {
		close(runs)
		<-goOn
		return nil
	}}}}}
	savePause(t, db)
	if free() {
		t.Error("a click goes past a job nobody has taken yet")
	}
	lane, stop := startRoutes(claimer, store, gate, routes, nil, nil)
	lane.Wake("p")
	patience := time.After(3 * time.Minute)
	select {
	case <-runs:
	case <-patience:
		t.Fatal("nobody took the job")
	}
	if free() {
		t.Error("a click runs beside the job")
	}
	close(goOn)
	for hasOpenJob(t, store) {
		select {
		case <-patience:
			t.Fatal("the job never ended")
		case <-time.After(20 * time.Millisecond):
		}
	}
	stop()
	if !free() {
		t.Error("the project is busy after its job")
	}
	note := gate.Witness.(*duework.FileNote)
	if n, err := note.Seen(ctx); err != nil || n < 1 || filepath.Base(note.Path) != "queue-note" {
		t.Errorf("the note outside holds %d, %v", n, err)
	}
}

func mayPause(t *testing.T, claimer *service.OpenJobClaimer) bool {
	t.Helper()
	release, claimed, err := claimer.Claim(t.Context(), "p", service.OperationPause)
	if err != nil {
		t.Fatal(err)
	}
	if claimed {
		release()
	}
	return claimed
}

func hasOpenJob(t *testing.T, store *pgstore.Store) bool {
	t.Helper()
	open, err := store.OpenRoute(t.Context(), "p")
	if err != nil {
		t.Fatal(err)
	}
	return open
}

func savePause(t *testing.T, db *sql.DB) {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pgstore.StartRouteTx(t.Context(), tx, storage.RouteJob{ProjectID: "p", OrgID: "o", Route: "pause", Steps: []string{"stop"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
