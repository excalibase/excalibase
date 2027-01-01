//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// losing is a step whose sample after it is lost: "slow", the step keeps the lock longer than the sample tries, or
// "crowd", the samples of other customers fill every place.
func (r *hourRig) losing(how, project, to string) {
	r.t.Helper()
	if how == "crowd" {
		free := fillSamplePlaces(r.store)
		defer free()
		r.stepOnly(project, to)
		return
	}
	tries, every := postStepTries, postStepRetryEvery
	postStepTries, postStepRetryEvery = 3, 10*time.Millisecond
	defer func() { postStepTries, postStepRetryEvery = tries, every }()
	given := creditMeterEventCount(r.t, metrics.CreditMeterDroppedPostStepSample)
	mustExec(r.t, r.store, `CREATE FUNCTION slow_step() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN PERFORM pg_sleep(1); RETURN NEW; END'`)
	mustExec(r.t, r.store, `CREATE TRIGGER slow_step BEFORE UPDATE ON database_instances FOR EACH ROW EXECUTE FUNCTION slow_step()`)
	r.step(project, to)
	mustExec(r.t, r.store, `DROP FUNCTION slow_step() CASCADE`)
	if creditMeterEventCount(r.t, metrics.CreditMeterDroppedPostStepSample) != given+1 {
		r.t.Fatal("the sample after the step was not given up, so this shows nothing")
	}
}

// fillSamplePlaces takes every place for a sample after a step; the returned func gives them back.
func fillSamplePlaces(store *Store) (free func()) {
	places := store.postStepSlots()
	for range cap(places) - len(places) {
		places <- struct{}{}
	}
	return func() {
		for len(places) > 0 {
			<-places
		}
	}
}

func (r *hourRig) stepOnly(project, to string) {
	r.t.Helper()
	var from string
	if err := r.store.db.QueryRow(`SELECT status FROM database_instances WHERE project_id = $1`, project).Scan(&from); err != nil {
		r.t.Fatal(err)
	}
	row := instanceRow(project, r.org)
	row.Status = to
	if err := r.store.UpdateIfStatus(row, from); err != nil {
		r.t.Fatalf("%s to %s: %v", from, to, err)
	}
}

// The sample after a step can be lost. The bill still ends at the pause and begins at the resume, not at the next sample.
func TestALostSampleAfterAStepDoesNotMoveTheBill(t *testing.T) {
	sampleSoonAfterAStep(t)
	for i, how := range []string{"slow", "crowd"} {
		for j, c := range []hourCase{
			{"pause", true, after([]string{"S@1 " + how + "-PAUSING@60 S@240 PAUSED@250"}, times(12, "S@30")...), 1, 1},
			{"resume", true, after([]string{"PAUSING@1 PAUSED@2 S@30", "RESUMING@1 " + how + "-ACTIVE@60"}, times(11, "S@30")...), 54, 54},
		} {
			t.Run(how+" "+c.name, func(t *testing.T) {
				r := newHourRig(t, fmt.Sprintf("ls%d%d", i, j), c.slept)
				r.quiet()
				r.play(c.slots)
				r.costs(c)
			})
		}
	}
}

// stepRig is a metered customer with one database that runs and has slept before, sampled once, where no sample after a
// step finds a place: what its row says was written by the step.
type stepRig struct {
	t            *testing.T
	store        *Store
	org, project string
}

func newStepRig(t *testing.T, name string) *stepRig {
	t.Helper()
	store := testStore(t)
	r := &stepRig{t: t, store: store, org: creditPerson(t, store, name), project: "proj-" + name}
	fundOrg(t, store, r.org, "seed-"+name, credits.FromDollars(5), nil)
	newDatabase(t, store, r.project, r.org)
	mustExec(t, store, `INSERT INTO serverless_state_log (project_id, state, at) VALUES ($1, 'asleep', now() - interval '5 hours'), ($1, 'awake', now() - interval '4 hours')`, r.project)
	gate := gateOf(64000, 64*1024, 500, 50, true)
	gate.SetObserver(store.ObserveOrgUsage)
	store.SetPlanBudget(gate)
	r.awaitRoomInSlot()
	if err := store.SampleOrg(context.Background(), r.org); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fillSamplePlaces(store))
	return r
}

// awaitRoomInSlot waits out the end of a slot, so what the test does falls into one.
func (r *stepRig) awaitRoomInSlot() {
	r.t.Helper()
	for {
		now, err := r.store.MeterNow(context.Background())
		if err != nil {
			r.t.Fatal(err)
		}
		if now.Truncate(meterSlot).Add(meterSlot).Sub(now) > 20*time.Second {
			return
		}
		time.Sleep(time.Second)
	}
}

func (r *stepRig) row(status string) *domain.DatabaseInstance {
	row := instanceRow(r.project, r.org)
	row.Status = status
	return row
}

// runs are the runs the customer's one sample row keeps of the database; none means all of the slot.
func (r *stepRig) runs() (runs []planbudget.Run) {
	r.t.Helper()
	var raw []byte
	if err := r.store.db.QueryRow(`SELECT breakdown FROM usage_samples WHERE org_id = $1`, r.org).Scan(&raw); err != nil {
		r.t.Fatal(err)
	}
	var services []planbudget.ServiceUse
	if err := json.Unmarshal(raw, &services); err != nil {
		r.t.Fatal(err)
	}
	return databaseOf(services, r.project).Ran
}

// ended says whether the first run of the database has ended.
func (r *stepRig) ended() bool {
	runs := r.runs()
	return len(runs) > 0 && runs[0].To != nil
}

func (r *stepRig) status() (status string) {
	r.t.Helper()
	if err := r.store.db.QueryRow(`SELECT status FROM database_instances WHERE project_id = $1`, r.project).Scan(&status); err != nil {
		r.t.Fatal(err)
	}
	return status
}

func failedStepSamples(t *testing.T) float64 {
	t.Helper()
	return creditMeterEventCount(t, metrics.CreditMeterFailedStepSample)
}

// holdOrgLock keeps the org lock in another session until the returned func is called.
func holdOrgLock(t *testing.T, store *Store, org string) (release func()) {
	t.Helper()
	holder, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(orgSlotLockSQL, planbudget.OrgLockSpace, org); err != nil {
		t.Fatal(err)
	}
	return func() { _ = holder.Rollback() }
}

// failUpgrade ends an upgrade of the database as one that left it unusable.
func (r *stepRig) failUpgrade() error {
	r.t.Helper()
	ctx := context.Background()
	run := runningUpgrade("up-"+r.project, r.project, "16", "17")
	if err := r.store.StartMajorUpgrade(ctx, run); err != nil {
		r.t.Fatal(err)
	}
	run.Status = domain.MajorUpgradeFailed
	return r.store.UpdateMajorUpgrade(ctx, run, &storage.MajorUpgradeProject{Status: string(domain.StageFailed), Reason: "no answer"})
}

func TestEveryWriterOfAStatusEndsTheBillInItsOwnStep(t *testing.T) {
	writers := map[string]func(*stepRig) error{
		"update":             func(r *stepRig) error { return r.store.Update(r.row("PAUSING")) },
		"update if status":   func(r *stepRig) error { return r.store.UpdateIfStatus(r.row("PAUSING"), "ACTIVE") },
		"within the limit":   func(r *stepRig) error { return r.store.UpdateIfStatusWithinOrgLimit(r.row("PAUSING"), "ACTIVE", 5) },
		"container writer":   func(r *stepRig) error { return v2UpdateDatabase(r.store, r.row("PAUSING")) },
		"scheduled to go":    func(r *stepRig) error { return r.store.UpdateIfStatus(r.row("PENDING_DELETION"), "ACTIVE") },
		"deleted at once":    func(r *stepRig) error { _, err := r.store.BeginDeletion(r.project, nil); return err },
		"upgrade that fails": (*stepRig).failUpgrade,
	}
	n := 0
	for name, write := range writers {
		n++
		t.Run(name, func(t *testing.T) {
			r := newStepRig(t, fmt.Sprintf("ew%d", n))
			if r.ended() {
				t.Fatal("the database runs, its run has not ended")
			}
			if err := write(r); err != nil {
				t.Fatal(err)
			}
			if !r.ended() {
				t.Errorf("the step is saved as %s and the bill goes on: %+v", r.status(), r.runs())
			}
		})
	}
}

func TestAPauseOfEveryKindOfDatabaseEndsTheBill(t *testing.T) {
	for i, kind := range []struct {
		name, column string
		value        any
	}{{"MySQL", "database_type", string(domain.MySQL)}, {"DocumentDB", "documentdb", true}} {
		t.Run(kind.name, func(t *testing.T) {
			r := newStepRig(t, fmt.Sprintf("kd%d", i))
			mustExec(t, r.store, `UPDATE database_instances SET `+kind.column+` = $2 WHERE project_id = $1`, r.project, kind.value)
			row, err := r.store.FindByProjectID(r.project)
			if err != nil {
				t.Fatal(err)
			}
			row.Status = "PAUSING"
			if err := r.store.UpdateIfStatus(row, "ACTIVE"); err != nil {
				t.Fatal(err)
			}
			if !r.ended() {
				t.Errorf("a pause ends the bill: %+v", r.runs())
			}
		})
	}
}

// breakStepSample makes only the write of the sample inside a step do body: it runs under the step's statement limit.
func (r *stepRig) breakStepSample(body string) {
	r.t.Helper()
	mustExec(r.t, r.store, `CREATE FUNCTION break_sample() RETURNS trigger LANGUAGE plpgsql AS $f$ BEGIN
		IF current_setting('statement_timeout') <> '0' THEN `+body+` END IF; RETURN NEW; END $f$`)
	mustExec(r.t, r.store, `CREATE TRIGGER break_sample BEFORE INSERT OR UPDATE ON usage_samples FOR EACH ROW EXECUTE FUNCTION break_sample()`)
}

func TestASampleThatFailsOrHangsNeverFailsTheStep(t *testing.T) {
	for i, c := range []struct{ name, body string }{{"fails", `RAISE EXCEPTION 'no';`}, {"hangs", `PERFORM pg_sleep(30);`}} {
		t.Run(c.name, func(t *testing.T) {
			r := newStepRig(t, fmt.Sprintf("nf%d", i))
			r.breakStepSample(c.body)
			r.pauseWithoutItsSample()
			if err := r.store.SampleOrg(context.Background(), r.org); err != nil {
				t.Fatal(err)
			}
			if !r.ended() {
				t.Error("the next sample covers it")
			}
		})
	}
}

// pauseWithoutItsSample pauses the database while the sample inside the step cannot be written: the pause is saved, the
// samples before and after the change are undone and counted.
func (r *stepRig) pauseWithoutItsSample() {
	r.t.Helper()
	failed, began := failedStepSamples(r.t), time.Now()
	if err := r.store.UpdateIfStatus(r.row("PAUSING"), "ACTIVE"); err != nil {
		r.t.Fatalf("the step fails with its samples: %v", err)
	}
	if took := time.Since(began); took > 3*time.Second {
		r.t.Errorf("the step waited %s for its sample", took)
	}
	if r.status() != "PAUSING" || r.ended() {
		r.t.Errorf("status %s, runs %+v: want the step kept and the sample undone", r.status(), r.runs())
	}
	if got := failedStepSamples(r.t) - failed; got != 2 {
		r.t.Errorf("each failed sample is counted once, the one before the change and the one after it, got %v", got)
	}
}

// faultyQuerier is a transaction in which a statement that names what fails, after which it is unusable as after any error.
type faultyQuerier struct {
	planbudget.Querier
	what  string
	pause time.Duration
}

func (f faultyQuerier) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	time.Sleep(f.pause)
	if f.what != "" && strings.Contains(query, f.what) {
		return f.Querier.QueryContext(ctx, `SELECT 1 / 0`)
	}
	return f.Querier.QueryContext(ctx, query, args...)
}

// inStep runs do in a transaction that holds the org lock, as a step does, and commits it.
func (r *stepRig) inStep(do func(tx *sql.Tx)) {
	r.t.Helper()
	tx, err := r.store.db.Begin()
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if _, err := tx.Exec(orgSlotLockSQL, planbudget.OrgLockSpace, r.org); err != nil {
		r.t.Fatal(err)
	}
	do(tx)
	if err := tx.Commit(); err != nil {
		r.t.Fatalf("the step cannot be saved after its sample: %v", err)
	}
}

func TestAnUnreadableSleepStateNeverBillsInFullInAStep(t *testing.T) {
	r := newStepRig(t, "us")
	before := samplesOf(t, r.store, r.org)
	r.inStep(func(tx *sql.Tx) {
		if r.store.sampleInStep(context.Background(), faultyQuerier{Querier: tx, what: "serverless_state_log"}, r.org) {
			t.Error("a sample without the sleep state is no sample")
		}
	})
	if got := samplesOf(t, r.store, r.org); len(got) != 1 || got[0] != before[0] || got[0].cpu != 0 {
		t.Errorf("the slot says %+v, want it as it was: %+v", got, before)
	}
}

// The limits of the sample end with it, also when it runs out of time between two statements.
func TestTheLimitsOfASampleNeverReachTheStep(t *testing.T) {
	r := newStepRig(t, "lm")
	limit := stepSampleLimit
	defer func() { stepSampleLimit = limit }()
	for _, c := range []struct {
		name  string
		limit time.Duration
		taken bool
	}{{"in time", limit, true}, {"out of time on the way", 50 * time.Millisecond, false}, {"no time at all", 0, false}} {
		stepSampleLimit = c.limit
		r.inStep(func(tx *sql.Tx) {
			if got := r.store.sampleInStep(context.Background(), faultyQuerier{Querier: tx, pause: 60 * time.Millisecond}, r.org); got != c.taken {
				t.Errorf("%s: sampled %v, want %v", c.name, got, c.taken)
			}
			var timeout string
			if err := tx.QueryRow(`SHOW statement_timeout`).Scan(&timeout); err != nil || timeout != "0" {
				t.Errorf("%s: the step goes on with a limit of %q: %v", c.name, timeout, err)
			}
		})
	}
}

func TestAStepThatIsUndoneTakesItsSampleWithIt(t *testing.T) {
	r := newStepRig(t, "un")
	undone := errors.New("something later in the step")
	ctx := context.Background()
	err := r.store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		if err := w.UpdateDatabase(ctx, r.row("PAUSING")); err != nil {
			return err
		}
		return undone
	})
	if !errors.Is(err, undone) || r.status() != "ACTIVE" || r.ended() {
		t.Errorf("%v, status %s, runs %+v: want nothing changed", err, r.status(), r.runs())
	}
}

func TestTheSameStepSampledTwiceChangesNothing(t *testing.T) {
	r := newStepRig(t, "tw")
	if err := r.store.UpdateIfStatus(r.row("PAUSING"), "ACTIVE"); err != nil {
		t.Fatal(err)
	}
	if !r.ended() {
		t.Fatalf("the pause is not in the sample: %+v", r.runs())
	}
	first, slots := fmt.Sprintf("%+v", r.runs()[0].To), samplesOf(t, r.store, r.org)
	if err := r.store.UpdateIfStatus(r.row("PAUSING"), "PAUSING"); err != nil {
		t.Fatal(err)
	}
	if err := r.store.SampleOrg(context.Background(), r.org); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%+v", r.runs()[0].To); got != first || samplesOf(t, r.store, r.org)[0] != slots[0] {
		t.Errorf("the pause moved from %s to %s", first, got)
	}
}

// through takes the database from the first status to each of the others.
func (r *stepRig) through(statuses ...string) {
	r.t.Helper()
	for i, to := range statuses[1:] {
		if err := r.store.UpdateIfStatus(r.row(to), statuses[i]); err != nil {
			r.t.Fatal(err)
		}
	}
}

// A step that waited for the lock began before the sample ahead of it. No run ends before it began.
func TestAStepThatWaitedNeverTurnsTheClockBack(t *testing.T) {
	r := newStepRig(t, "cl")
	waited, err := r.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer waited.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if _, err := waited.Exec(`SELECT now()`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	r.through("ACTIVE", "PAUSED", "RESUMING", "ACTIVE")
	if _, err := waited.Exec(orgSlotLockSQL, planbudget.OrgLockSpace, r.org); err != nil {
		t.Fatal(err)
	}
	if _, err := waited.Exec(`UPDATE database_instances SET status = 'PAUSED' WHERE project_id = $1`, r.project); err != nil {
		t.Fatal(err)
	}
	if !r.store.sampleInStep(context.Background(), waited, r.org) {
		t.Fatal("not sampled")
	}
	if err := waited.Commit(); err != nil {
		t.Fatal(err)
	}
	runs := r.runs()
	if len(runs) != 2 || runs[1].To == nil {
		t.Fatalf("two runs, both ended: %+v", runs)
	}
	for _, run := range runs {
		if run.To.Before(run.From) {
			t.Errorf("a run ends at %s and began at %s", run.To, run.From)
		}
	}
	var ahead bool
	if err := r.store.db.QueryRow(`SELECT sampled_at >= $2 FROM usage_samples WHERE org_id = $1`, r.org, runs[1].From).Scan(&ahead); err != nil || !ahead {
		t.Errorf("the slot's last sample moved back: %v", err)
	}
}

// An upgrade holds the database's row when it ends, and never waits for the org lock on top of it.
func TestAFailedUpgradeNeverWaitsForAnotherStep(t *testing.T) {
	r := newStepRig(t, "uw")
	release := holdOrgLock(t, r.store, r.org)
	defer release()
	failed, began := failedStepSamples(t), time.Now()
	if err := r.failUpgrade(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the end of the upgrade waited %s", took)
	}
	if got := failedStepSamples(t) - failed; got != 1 || r.status() != string(domain.StageFailed) {
		t.Errorf("counted %v, status %s", got, r.status())
	}
}

func TestASampleLeftToLaterIsTakenOnceTheLockIsFree(t *testing.T) {
	r := newStepRig(t, "lt")
	places := r.store.postStepSlots()
	for len(places) > 0 {
		<-places
	}
	release := holdOrgLock(t, r.store, r.org)
	if err := r.failUpgrade(); err != nil {
		t.Fatal(err)
	}
	release()
	for end := time.Now().Add(15 * time.Second); !r.ended(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the later sample never came")
		}
	}
}

func TestASampleAfterAStepThatIsNotTakenIsCounted(t *testing.T) {
	r := newStepRig(t, "ct")
	dropped := func() float64 { return creditMeterEventCount(t, metrics.CreditMeterDroppedPostStepSample) }
	before := dropped()
	r.store.sampleAfterStep(r.org)
	if got := dropped() - before; got != 1 {
		t.Errorf("no place is free: counted %v, want 1", got)
	}
	places := r.store.postStepSlots()
	for len(places) > 0 {
		<-places
	}
	mustExec(t, r.store, `ALTER TABLE usage_samples RENAME TO usage_samples_away`)
	before = dropped()
	r.store.sampleAfterStep(r.org)
	for end := time.Now().Add(10 * time.Second); dropped() == before; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("a sample that fails is counted")
		}
	}
}

// Nobody who is not metered is sampled: the meter is off, or the customer holds no credit.
func TestAStepOfACustomerWhoIsNotMeteredIsNotSampled(t *testing.T) {
	r := newStepRig(t, "nm")
	mustExec(t, r.store, `DELETE FROM usage_samples`)
	r.store.SetPlanBudget(gateOf(64000, 64*1024, 500, 50, true))
	if err := r.store.UpdateIfStatus(r.row("PAUSING"), "ACTIVE"); err != nil {
		t.Fatal(err)
	}
	if got := samplesOf(t, r.store, r.org); len(got) != 0 {
		t.Errorf("the meter is off: %+v", got)
	}
	gate := gateOf(64000, 64*1024, 500, 50, true)
	gate.SetObserver(r.store.ObserveOrgUsage)
	r.store.SetPlanBudget(gate)
	other := creditPerson(t, r.store, "nmz")
	newDatabase(t, r.store, "proj-nmz", other)
	row := instanceRow("proj-nmz", other)
	row.Status = "PAUSING"
	failed := failedStepSamples(t)
	if err := r.store.UpdateIfStatus(row, "ACTIVE"); err != nil {
		t.Fatal(err)
	}
	if got := samplesOf(t, r.store, other); len(got) != 0 || failedStepSamples(t) != failed {
		t.Errorf("no credit account: %+v", got)
	}
}
