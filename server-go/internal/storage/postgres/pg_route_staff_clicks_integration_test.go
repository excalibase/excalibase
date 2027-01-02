//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Staff hold a delete that sleeps its seven days: after an hour they are told, also when the customer took it back.
func TestAHoldInTheSevenDaysIsTold(t *testing.T) {
	r := routeStore(t)
	for _, p := range []string{"sleeps", "back"} {
		r.mustSay("delete", p, "PENDING_DELETION")
		job := r.firstClaimed("a#1", 1)
		job.Asleep = true
		if ok, err := r.PutBackRoute(t.Context(), job, 7*24*time.Hour, "waits"); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if _, _, err := r.HoldRoute(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	r.state("back", "PAUSED") // taken back; the customer goes on
	held, _ := r.RefusesDelete(t.Context(), "back")
	// two days go by: every time in the row moves two days into the past
	mustExec(t, r.Store, `UPDATE due_work SET due_at = due_at - interval '2 days', moved_at = moved_at - interval '2 days', begun_at = begun_at - interval '2 days', updated_at = updated_at - interval '2 days'`)
	if found, _, err := r.HoldRoute(t.Context(), "sleeps"); !found || err != nil { // held again: it is still held since two days
		t.Fatal(found, err)
	}
	got, err := r.QueueTroubles(t.Context(), time.Hour)
	if s := fmt.Sprint(got); err != nil || s != "[{back held} {sleeps held}]" {
		t.Errorf("held for two days (a new delete of the customer busy: %v), staff are told: %s, %v", held, s, err)
	}
}

// Random clicks on one row, of this version and the one before, staff and a server: the customer's last word and the hold are kept.
func TestAnyOrderOfClicksKeepsTheCustomersWordAndTheHold(t *testing.T) {
	r := routeStore(t)
	seed := time.Now().UnixNano()
	rng := rand.New(rand.NewSource(seed))
	bad := 0
	for run := 0; run < 400 && bad < 6; run++ {
		c := &clicks{routeTest: r, p: fmt.Sprintf("r%d", run), seed: seed, bad: &bad, keep: true}
		seedDatabaseRow(t, r.Store, c.p)
		mustExec(t, r.Store, `UPDATE database_instances SET status = 'ACTIVE' WHERE project_id = $1`, c.p)
		for i := 0; i < 14; i++ {
			c.click(rng.Intn(10), i)
			if h, _ := r.RefusesDelete(t.Context(), c.p); h != c.held {
				c.fail("held %v, staff say %v", h, c.held)
				c.held = h
			}
		}
		mustExec(t, r.Store, `DELETE FROM due_work WHERE project_id = $1`, c.p)
	}
}

// clicks is one row under random clicks, and what the customer and staff said last.
type clicks struct {
	routeTest
	p                string
	seed             int64
	bad              *int
	log              []string
	keep, held, gone bool
}

var clickSteps = []string{"work", storage.NoReturnStep, "remove", "end"}

func (c *clicks) say(f string, a ...any) { c.log = append(c.log, fmt.Sprintf(f, a...)) }

func (c *clicks) fail(f string, a ...any) {
	*c.bad++
	c.t.Errorf("seed %d: %s\n   %s", c.seed, fmt.Sprintf(f, a...), strings.Join(c.log, " > "))
}

func (c *clicks) status() string { return c.routeTest.status(c.p) }

func (c *clicks) click(which, i int) {
	switch which {
	case 0, 1:
		if !c.gone {
			c.ask()
		}
	case 2:
		c.todaysTakeBack()
	case 3:
		c.todaysResume()
	case 4:
		c.oldDelete()
	case 5: // now, backups
		if c.status() == "PENDING_DELETION" {
			ok := c.changesOn(c.p, storage.NoReturnStep, map[string]string{"n": fmt.Sprint(i)})
			c.say("change %v", ok)
			if !ok {
				c.ask()
			}
		}
	case 6:
		c.staff(c.HoldRoute, true)
	case 7:
		c.staff(func(ctx context.Context, p string) (bool, bool, error) {
			ok, err := c.StartRoute(ctx, p)
			return ok, false, err
		}, false)
	case 8:
		if err := c.EndTakenBack(c.t.Context()); err != nil {
			c.t.Fatal(err)
		}
		c.say("watch")
	case 9:
		c.serverStep()
	}
}

func (c *clicks) ask() {
	err := c.inTx(c.t.Context(), func(tx *sql.Tx) error {
		started, err := StartRouteTx(c.t.Context(), tx, storage.RouteJob{ProjectID: c.p, OrgID: "o" + c.p, Route: "delete", Steps: clickSteps}, "*")
		if err != nil || !started {
			c.say("ask joined %v", err)
			return err
		}
		c.say("ask started")
		_, err = tx.Exec(`UPDATE database_instances SET status = 'PENDING_DELETION' WHERE project_id = $1`, c.p)
		return err
	})
	if err != nil {
		c.fail("ask: %v", err)
	}
	c.keep = false
}

func (c *clicks) todaysTakeBack() {
	res, err := c.db.Exec(`UPDATE database_instances SET status = 'PAUSED' WHERE project_id = $1 AND status = 'PENDING_DELETION'`, c.p)
	if err != nil {
		c.t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		c.say("back")
		c.keep = true
		if c.gone {
			c.fail("reads taken back, and the database is gone")
		}
	}
}

func (c *clicks) todaysResume() {
	if c.status() != "PAUSED" {
		return
	}
	if open, _ := c.OpenRoute(c.t.Context(), c.p); open {
		c.fail("taken back, and the resume is busy")
		return
	}
	mustExec(c.t, c.Store, `UPDATE database_instances SET status = 'ACTIVE' WHERE project_id = $1`, c.p)
	c.say("resume")
}

func (c *clicks) oldDelete() {
	if s := c.status(); s != "PAUSED" && s != "ACTIVE" {
		return
	}
	if h, _ := c.RefusesDelete(c.t.Context(), c.p); !h {
		mustExec(c.t, c.Store, `UPDATE database_instances SET status = 'PENDING_DELETION' WHERE project_id = $1`, c.p)
		c.say("old delete")
		c.keep = false
	}
}

// staff holds (hold) or lets go (!hold) the project's job.
func (c *clicks) staff(click func(ctx context.Context, p string) (bool, bool, error), hold bool) {
	found, _, err := click(c.t.Context(), c.p)
	if err != nil {
		c.t.Fatal(err)
	}
	if found {
		c.held = hold
		c.say("hold %v", hold)
	}
}

// serverStep: a server claims what is due and does one step of this row.
func (c *clicks) serverStep() {
	mustExec(c.t, c.Store, `UPDATE due_work SET due_at = now() WHERE project_id = $1`, c.p)
	for _, job := range c.claimed("a#1", 8, func(cl *storage.RouteClaim) { cl.Known["delete"] = clickSteps }) {
		if job.ProjectID != c.p {
			_, _ = c.PutBackRoute(c.t.Context(), job, time.Hour, "")
			continue
		}
		c.step(job)
		_, _ = c.PutBackRoute(c.t.Context(), job, 0, "")
	}
}

func (c *clicks) step(job storage.RouteJob) {
	if c.held {
		c.fail("held, and claimed")
	}
	back, err := c.TakenBack(c.t.Context(), job)
	if err != nil {
		c.t.Fatal(err)
	}
	if back {
		c.say("server: taken back")
		if !c.keep && c.status() != "PENDING_DELETION" {
			c.fail("wanted, and not done")
		}
		return
	}
	if c.keep {
		c.fail("server works on a delete that was taken back, done %v", job.Done)
	}
	next := clickSteps[len(job.Done)]
	if next == "end" {
		return
	}
	c.gone = c.gone || next == "remove"
	job.Done = append(job.Done, next)
	ok, err := c.SaveRoute(c.t.Context(), job, func(tx *sql.Tx) error {
		if next != storage.NoReturnStep {
			return nil
		}
		_, err := tx.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, c.p)
		return err
	})
	c.say("step %s %v %v", next, ok, err)
	if !ok || err != nil {
		c.fail("not saved")
	}
}

func (r routeTest) changesOn(p, until string, data map[string]string) (ok bool) {
	r.t.Helper()
	if err := r.inTx(r.t.Context(), func(tx *sql.Tx) (err error) {
		ok, err = ChangeRouteTx(r.t.Context(), tx, p, "delete", until, data)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return ok
}

// Staff hold a job while its server works on it with a lease that has not run out: that server's next save changes nothing.
func TestAHeldJobTakesNoSaveOfItsServer(t *testing.T) { heldJobTakesNoSave(t, false) }

// The same when the server's lease ran out and nobody took the job since (the server stood still, or our database was away).
func TestAHeldJobTakesNoSaveOfAServerWhoseLeaseRanOut(t *testing.T) { heldJobTakesNoSave(t, true) }

func heldJobTakesNoSave(t *testing.T, ranOut bool) {
	r := routeStore(t)
	r.mustStart("delete", "p", "o")
	job := r.firstClaimed("a#1", 8)
	if ranOut {
		mustExec(t, r.Store, `UPDATE due_work SET lease_expires_at = clock_timestamp() - interval '1 second' WHERE project_id = 'p'`)
	}
	if found, _, err := r.HoldRoute(t.Context(), "p"); !found || err != nil {
		t.Fatal(found, err)
	}
	job.Done = append(job.Done, job.Steps[0])
	if ok, err := r.SaveRoute(t.Context(), job, nil); ok || err != nil {
		t.Errorf("the server saved a step of a held job: %v %v", ok, err)
	}
	if done := r.one(`SELECT array_to_string(done, ',') FROM due_work WHERE project_id = 'p'`); done != "" {
		t.Errorf("held, and done is %q", done)
	}
	if owner := r.one(`SELECT COALESCE(lease_owner, '') FROM due_work WHERE project_id = 'p'`); owner != "" {
		t.Errorf("held, and the job still names its server %q", owner)
	}
}
