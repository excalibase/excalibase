//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Who waits for the organization does not hold the job meanwhile: a claim of a deletion has the organization and asks for the job next.
func TestWhoWaitsForTheOrganizationHoldsNoJob(t *testing.T) {
	r := routeStore(t)
	r.mustSay("pause", "p", "PAUSING")
	job := r.firstClaimed("a#1", 1)
	for name, do := range map[string]func(ctx context.Context, tx *sql.Tx) error{
		"start": func(ctx context.Context, tx *sql.Tx) error {
			_, err := StartRouteTx(ctx, tx, storage.RouteJob{ProjectID: "p", OrgID: "org-seed", Route: "delete", Steps: []string{"work"}}, "*")
			return err
		},
		"change": func(ctx context.Context, tx *sql.Tx) error {
			_, err := ChangeRouteTx(ctx, tx, "p", "pause", "end", map[string]string{"now": "yes"})
			return err
		},
		"take back": func(ctx context.Context, tx *sql.Tx) error {
			_, err := TakeBackRouteTx(ctx, tx, "p", "pause", "end")
			return err
		},
		"save or end": func(ctx context.Context, tx *sql.Tx) error { return lockWanted(ctx, tx, job) },
		"removal":     func(_ context.Context, tx *sql.Tx) error { _, err := lockForDelete(tx, "p"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			claim, err := r.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = claim.Rollback() }()
			if err := lockOrgOfDatabase(t.Context(), claim, "p"); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				tx, err := r.db.Begin()
				if err == nil {
					err = do(context.Background(), tx)
					_ = tx.Rollback()
				}
				done <- err
			}()
			r.waitForAWaiter()
			_, held := claim.Exec(`SELECT 1 FROM due_work WHERE kind = 'project' AND project_id = 'p' FOR UPDATE NOWAIT`)
			_ = claim.Rollback()
			if err := <-done; held != nil || err != nil {
				t.Errorf("the job's row is held by one that waits for the organization: %v; the one that waited: %v", held, err)
			}
		})
	}
}
