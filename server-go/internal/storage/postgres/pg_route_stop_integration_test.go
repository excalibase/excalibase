//go:build integration

package postgres

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A job begun before a stop waits for the staff's yes; a new click after it goes on.
func TestAJobBegunBeforeAStopWaits(t *testing.T) {
	for _, by := range []time.Duration{0, 100 * time.Millisecond, 5 * time.Second} {
		t.Run(by.String(), func(t *testing.T) { begunBeforeAStop(t, by) })
	}
}

func begunBeforeAStop(t *testing.T, by time.Duration) {
	r := routeStore(t)
	stopped := func(c *storage.RouteClaim) { c.Stopped, c.GoOn = true, []string{"pause"} }
	r.mustStart("pause", "old", "o")
	mustExec(t, r.Store, `UPDATE due_work SET begun_at = clock_timestamp() + make_interval(secs => $1)`, by.Seconds())
	if got := r.claimed("a#1", 8, stopped); len(got) != 0 {
		t.Errorf("begun before the stop, runs without staff: %+v", got)
	}
	q, err := r.RouteQueue(t.Context())
	if err != nil || q.Before.Jobs != 1 {
		t.Errorf("staff see %d of 1, %v", q.Before.Jobs, err)
	}
	r.mustStart("pause", "new", "o2")
	if got := r.claimed("a#2", 8, stopped); len(got) != 1 || got[0].ProjectID != "new" {
		t.Errorf("the new click: %+v", got)
	}
	if ok, err := r.AcceptRoutes(t.Context(), q.Before); !ok || err != nil {
		t.Errorf("accept: %v %v", ok, err)
	}
	if got := r.claimed("a#3", 8); len(got) != 1 || got[0].ProjectID != "old" {
		t.Errorf("after the accept: %+v", got)
	}
}
