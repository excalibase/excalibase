package warmpool

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// A user's resume restarts the watchers itself once the database serves
// (PauseService.runResume). The pool's wake for it must not restart them too:
// the resume holds the project, so a second restart would fail the resume.
func TestWakeOnResumeLeavesTheWatchersToTheResume(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	if err := w.pool.WakeOnResume(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
	if len(w.woken) != 0 {
		t.Fatalf("after-wake ran for %v", w.woken)
	}
	want := []string{"attach", "resize sold", "attach", "stamp", "unfence", "resume backups"}
	if got := w.actions(); !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
	if w.record.records[0].Action != ActionWake {
		t.Fatalf("recorded %q", w.record.records[0].Action)
	}
}

// The database serves once the fence lifted; a watcher restart that failed after
// that is reported as ErrWatchersStopped, so a caller can tell "serving, without
// realtime" from "not woken".
func TestWakeSaysTheWatchersStoppedWhenAfterWakeFails(t *testing.T) {
	steps := warmSteps()
	w := newPoolWorld(t, steps)
	cause := errors.New("project busy")
	w.pool.cfg.AfterWake = func(context.Context, Database) error { return cause }
	err := w.pool.Wake(context.Background(), testDatabase())
	if !errors.Is(err, ErrWatchersStopped) || !errors.Is(err, cause) {
		t.Fatalf("got %v", err)
	}
	if steps.fenced || !steps.pod.Ready {
		t.Fatalf("the database does not serve: fenced=%v ready=%v", steps.fenced, steps.pod.Ready)
	}
}

// A re-apply of a pooled Cluster carries over everything the pool keeps on it:
// the fence, the hibernation, the lease token and the sleep's own records.
func TestHibernationNamesEveryAnnotationThePoolKeeps(t *testing.T) {
	got := (&Hibernation{}).PoolAnnotations()
	for _, key := range []string{"cnpg.io/fencedInstances", hibernationAnnotation, LeaseTokenAnnotation, ProjectAnnotation, AsleepSinceAnnotation} {
		if !slices.Contains(got, key) {
			t.Errorf("%s is not carried over: %v", key, got)
		}
	}
}
