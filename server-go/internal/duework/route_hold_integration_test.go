//go:build integration

package duework_test

import (
	"syscall"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Staff hold a job while a server is at it: the step that has begun ends, the next one never starts, also not on another server
// or after a restart, until staff let it go.
func TestAHeldJobStaysHeld(t *testing.T) {
	r := newRig(t)
	r.ready("p")
	r.project("p", domain.StatusActive)
	r.asked("delete", "p", domain.StatusPendingDeletion)
	s := start(t, r.dsn, "a", "SLOWSTEP=database", "SLOW=700ms")
	for r.ask(`SELECT count(*) FROM calls WHERE step = 'database'`) == "0" {
		time.Sleep(10 * time.Millisecond)
	}
	if found, running, err := r.store.HoldRoute(t.Context(), "p"); !found || !running || err != nil {
		t.Fatal(found, running, err)
	}
	time.Sleep(time.Second)
	s.signal(syscall.SIGKILL)
	start(t, r.dsn, "b")
	time.Sleep(3 * time.Second)
	if got := r.ask(`SELECT string_agg(DISTINCT step, ',') FROM calls`); got != "close,database" {
		t.Errorf("steps while staff hold it: %s", got)
	}
	if ok, err := r.store.StartRoute(t.Context(), "p"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	r.wait("p", "GONE")
}
