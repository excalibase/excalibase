//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Every function that touches a project's job, beside the project's removal: whoever comes second waits, and neither fails.
// What the caller writes in the same transaction may need the organization, as a claim of a deletion does.
func TestEveryJobFunctionAgainstTheRemoval(t *testing.T) {
	click := func(do func(r routeTest, tx *sql.Tx) (bool, error)) func(r routeTest, job storage.RouteJob, more func(*sql.Tx) error) error {
		return func(r routeTest, _ storage.RouteJob, more func(*sql.Tx) error) error {
			return r.inTx(r.t.Context(), func(tx *sql.Tx) error {
				if ok, err := do(r, tx); !ok || err != nil {
					return errors.Join(errors.New("it did nothing"), err)
				}
				return more(tx)
			})
		}
	}
	held := func(ok bool, err error) error {
		if !ok && err == nil {
			return errors.New("the row was no longer its own")
		}
		return err
	}
	for name, do := range map[string]func(r routeTest, job storage.RouteJob, more func(*sql.Tx) error) error{
		"start": click(func(r routeTest, tx *sql.Tx) (bool, error) {
			return StartRouteTx(r.t.Context(), tx, storage.RouteJob{ProjectID: "p", OrgID: "org-seed", Route: "delete", Steps: []string{"work"}}, "*")
		}),
		"change": click(func(r routeTest, tx *sql.Tx) (bool, error) {
			return ChangeRouteTx(r.t.Context(), tx, "p", "pause", "end", map[string]string{"now": "yes"})
		}),
		"take back": click(func(r routeTest, tx *sql.Tx) (bool, error) {
			return TakeBackRouteTx(r.t.Context(), tx, "p", "pause", "end")
		}),
		"save": func(r routeTest, job storage.RouteJob, more func(*sql.Tx) error) error {
			job.Done = []string{"work"}
			return held(r.SaveRoute(r.t.Context(), job, more))
		},
		"end": func(r routeTest, job storage.RouteJob, more func(*sql.Tx) error) error {
			return held(r.EndRoute(r.t.Context(), job, more))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := routeStore(t)
			r.mustSay("pause", "p", "PAUSING")
			removed := make(chan error, 1)
			err := do(r, r.firstClaimed("a#1", 1), func(tx *sql.Tx) error {
				go func() { removed <- r.Delete("p") }()
				r.waitForAWaiter()
				return lockOrgOfDatabase(t.Context(), tx, "p")
			})
			if gone := <-removed; err != nil || gone != nil || r.status("p") != "" {
				t.Errorf("%v; the removal: %v, the project is %q", err, gone, r.status("p"))
			}
		})
	}
}

// The end of a pause writes that the project waits for its deletion, and that write needs the organization. A claim of a
// deletion has the organization first and then asks for the job. Both finish, one after the other.
func TestTheEndOfAPauseBesideAClaimOfTheDeletion(t *testing.T) {
	r := routeStore(t)
	r.mustSay("pause", "p", "PAUSING")
	claimed := make(chan error, 1)
	ended, err := r.EndRoute(t.Context(), r.firstClaimed("a#1", 1), func(tx *sql.Tx) error {
		go func() {
			claimed <- r.inTx(context.Background(), func(claim *sql.Tx) error {
				if err := lockOrgOfDatabase(context.Background(), claim, "p"); err != nil {
					return err
				}
				_, err := StartRouteTx(context.Background(), claim, storage.RouteJob{ProjectID: "p", OrgID: "org-seed", Route: "delete", Steps: []string{"work"}}, "*")
				return err
			})
		}()
		r.waitForAWaiter()
		if err := guardDeletionWrite(t.Context(), tx, &domain.DatabaseInstance{ProjectID: "p", Status: string(domain.StatusPendingDeletion)}); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE database_instances SET status = 'PENDING_DELETION' WHERE project_id = 'p'`)
		return err
	})
	if err := errors.Join(err, <-claimed); err != nil || !ended {
		t.Fatalf("ended %v: %v", ended, err)
	}
	if state, route := r.status("p"), r.one(`SELECT route FROM due_work WHERE project_id = 'p'`); state != "PENDING_DELETION" || route != "delete" {
		t.Errorf("the project is %q with the job %q", state, route)
	}
}

// Staff hold a job in the same moment in which the customer takes it back: the hold stands.
func TestAHoldBesideATakeBackStands(t *testing.T) {
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	hold, err := r.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	mustTx(t, hold, `UPDATE due_work SET on_hold = TRUE WHERE project_id = 'p'`)
	done := make(chan error, 1)
	go func() {
		done <- r.inTx(context.Background(), func(tx *sql.Tx) error {
			back, err := TakeBackRouteTx(context.Background(), tx, "p", "delete", storage.NoReturnStep)
			if err == nil && !back {
				err = errors.New("not taken back")
			}
			return err
		})
	}()
	r.waitForAWaiter()
	if err := errors.Join(hold.Commit(), <-done); err != nil {
		t.Fatal(err)
	}
	if keeps, err := r.RefusesDelete(t.Context(), "p"); !keeps || err != nil {
		t.Errorf("staff hold the project's job, and nothing says so any more: %v, %v", keeps, err)
	}
}

// A click, a save or a removal that cannot take its locks says so and leaves the job as it was.
func TestWhoGetsNoLockChangesNothing(t *testing.T) {
	r := routeStore(t)
	r.mustSay("pause", "p", "PAUSING")
	job := r.firstClaimed("a#1", 1)
	for name, do := range map[string]func(tx *sql.Tx) error{
		"start": func(tx *sql.Tx) error {
			_, err := StartRouteTx(t.Context(), tx, storage.RouteJob{ProjectID: "p", OrgID: "org-seed", Route: "delete", Steps: []string{"work"}}, "*")
			return err
		},
		"change": func(tx *sql.Tx) error {
			_, err := ChangeRouteTx(t.Context(), tx, "p", "pause", "end", map[string]string{"now": "yes"})
			return err
		},
		"take back":   func(tx *sql.Tx) error { _, err := TakeBackRouteTx(t.Context(), tx, "p", "pause", "end"); return err },
		"save or end": func(tx *sql.Tx) error { return lockWanted(t.Context(), tx, job) },
		"removal":     func(tx *sql.Tx) error { _, err := lockForDelete(tx, "p"); return err },
	} {
		tx, err := r.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		// Any error inside the transaction will do: the database answers nothing more in it.
		if _, err := tx.Exec(`SELECT 1 / 0`); err == nil {
			t.Fatal("no error")
		}
		if err := do(tx); err == nil {
			t.Errorf("%s: went on without its locks", name)
		}
		_ = tx.Rollback()
	}
	if job.Done = []string{"work"}; r.status("p") != "PAUSING" {
		t.Errorf("the project is %s", r.status("p"))
	}
	if ok, err := r.SaveRoute(t.Context(), job, nil); !ok || err != nil {
		t.Errorf("the job's own save afterwards: %v, %v", ok, err)
	}
}

// An open restore keeps a delete away, at the click and in its transaction, until it is taken back. Any other open job does not.
func TestAnOpenRestoreKeepsADeleteAway(t *testing.T) {
	r := routeStore(t)
	r.mustSay(storage.RestoreRoute, "res", "RESTORING")
	r.mustSay("pause", "pau", "PAUSING")
	click := &service.OpenJobClaimer{Inner: service.NewAdvisoryOperationClaimer(r.LifecycleLock), Open: r.OpenRoute, RefusesDelete: r.RefusesDelete,
		Older: func(context.Context) (bool, error) { return false, nil }}
	gets := func(when, project string, want bool) {
		t.Helper()
		if err := click.RefuseDeletion(t.Context(), project); (err == nil) != want || err != nil && !errors.Is(err, service.ErrProjectOperationRunning) {
			t.Errorf("%s: the click is told %v", when, err)
		}
		release, claimed, err := click.Claim(t.Context(), project, service.OperationDeletion)
		if claimed != want || err != nil {
			t.Errorf("%s: the delete gets the project %v, %v", when, claimed, err)
		}
		if claimed {
			release()
		}
	}
	gets("a pause is open", "pau", true)
	gets("a restore is open", "res", false)
	if err := r.says("delete", "res", "PENDING_DELETION", "*"); !errors.Is(err, ErrRouteBusy) || r.status("res") != "RESTORING" {
		t.Errorf("the transaction of a delete: %v, the project is %s", err, r.status("res"))
	}
	r.state("res", "ACTIVE")
	gets("the restore was taken back", "res", true)
	r.mustSay("delete", "res", "PENDING_DELETION", "*")
}
