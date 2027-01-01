//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// clickLimit is what a click may take while neither of its two samples can be written.
const clickLimit = 2 * time.Second

// takeTable keeps the samples' table locked in another session until the returned func is called.
func (r *stepRig) takeTable() (release func()) {
	r.t.Helper()
	holder, err := r.store.db.Begin()
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := holder.Exec(`LOCK TABLE usage_samples IN ACCESS EXCLUSIVE MODE`); err != nil {
		r.t.Fatal(err)
	}
	return func() { _ = holder.Rollback() }
}

// endsInTime runs the click and stops waiting after a while, so a click that hangs fails its own test only.
func endsInTime(t *testing.T, limit time.Duration, click func() error) {
	t.Helper()
	began, done := time.Now(), make(chan error, 1)
	go func() { done <- click() }()
	select {
	case err := <-done:
		if took := time.Since(began); err != nil || took > limit {
			t.Errorf("the click took %s and ended with %v, want it saved within %s", took, err, limit)
		}
	case <-time.After(4 * limit):
		t.Errorf("the click still waits after %s", 4*limit)
	}
}

func TestAClickEndsWhileTheCreditMetersTableHangs(t *testing.T) {
	clicks := map[string]struct {
		name string
		do   func(r *stepRig) error
		want string
	}{
		"pause":    {"hp", func(r *stepRig) error { return r.store.UpdateIfStatus(r.row("PAUSING"), "ACTIVE") }, "PAUSING"},
		"resume":   {"hr", func(r *stepRig) error { return r.store.UpdateIfStatus(r.row("RESUMING"), "PAUSED") }, "RESUMING"},
		"schedule": {"hs", func(r *stepRig) error { return r.store.UpdateIfStatus(r.row("PENDING_DELETION"), "ACTIVE") }, "PENDING_DELETION"},
		"delete":   {"hd", func(r *stepRig) error { _, err := r.store.BeginDeletion(r.project, nil); return err }, string(domain.StatusDeleting)},
	}
	for name, click := range clicks {
		t.Run(name, func(t *testing.T) {
			r := newStepRig(t, click.name)
			if name == "resume" {
				r.through("ACTIVE", "PAUSED")
			}
			failed := failedStepSamples(t)
			release := r.takeTable()
			defer release()
			endsInTime(t, clickLimit, func() error { return click.do(r) })
			if got := r.status(); got != click.want {
				t.Errorf("status %s, want the click kept: %s", got, click.want)
			}
			if failedStepSamples(t) == failed {
				t.Error("a lost sample is counted")
			}
		})
	}
}

// Every statement of the sample is slow, none so slow that the database ends it: the sample ends with its own time.
func TestASlowSampleBeforeAStepEndsWithItsTime(t *testing.T) {
	r := newStepRig(t, "sl")
	r.inStep(func(tx *sql.Tx) {
		began := time.Now()
		r.store.ObserveOrgUsage(context.Background(), faultyQuerier{Querier: tx, pause: 400 * time.Millisecond}, r.org)
		if took := time.Since(began); took > clickLimit {
			t.Errorf("the sample took %s", took)
		}
	})
}

func TestAFullDiskUnderTheSampleNeverFailsTheClick(t *testing.T) {
	r := newStepRig(t, "fd")
	r.breakStepSample(`RAISE EXCEPTION 'no space left on device' USING ERRCODE = 'disk_full';`)
	r.pauseWithoutItsSample()
}

// Two clicks of one customer wait for each other, each with its own limits; one of them wins, as without a fault.
func TestTwoClicksAtOnceBothEndWhileTheTableHangs(t *testing.T) {
	r := newStepRig(t, "tc")
	release := r.takeTable()
	defer release()
	var wg sync.WaitGroup
	results := make([]error, 2)
	endsInTime(t, 2*clickLimit, func() error {
		for i := range results {
			wg.Go(func() { results[i] = r.store.UpdateIfStatus(r.row("PAUSING"), "ACTIVE") })
		}
		wg.Wait()
		return nil
	})
	if (results[0] == nil) == (results[1] == nil) || r.status() != "PAUSING" {
		t.Errorf("%v, status %s; want one pause saved and the other refused", results, r.status())
	}
}

// What the lost samples missed is in the next one: the pause stays unpaid and no slot is billed twice.
func TestTheNextSampleAfterAHangKnowsThePause(t *testing.T) {
	r := newStepRig(t, "nx")
	release := r.takeTable()
	endsInTime(t, clickLimit, func() error { return r.store.UpdateIfStatus(r.row("PAUSED"), "ACTIVE") })
	release()
	for range 2 {
		if err := r.store.SampleOrg(context.Background(), r.org); err != nil {
			t.Fatal(err)
		}
	}
	if got := samplesOf(t, r.store, r.org); len(got) != 1 || !r.ended() {
		t.Errorf("slots %+v, runs %+v; want one slot and the run ended", got, r.runs())
	}
}

func TestACustomerWhoIsNotMeteredIsNotHeldUpByTheTable(t *testing.T) {
	store := testStore(t)
	r := &stepRig{t: t, store: store, org: creditPerson(t, store, "nu"), project: "proj-nu"}
	newDatabase(t, store, r.project, r.org)
	gate := gateOf(64000, 64*1024, 500, 50, true)
	gate.SetObserver(store.ObserveOrgUsage)
	store.SetPlanBudget(gate)
	t.Cleanup(fillSamplePlaces(store)) // no sample is left running for the next test
	release := r.takeTable()
	defer release()
	failed := failedStepSamples(t)
	endsInTime(t, clickLimit, func() error { return r.store.UpdateIfStatus(r.row("PAUSING"), "ACTIVE") })
	if failedStepSamples(t) != failed {
		t.Error("nothing is sampled for a customer without credit, so nothing can fail")
	}
}
