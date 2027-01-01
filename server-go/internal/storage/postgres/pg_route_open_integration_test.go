//go:build integration

package postgres

import "testing"

// Open is any job of the queue that has not ended: waiting, held, asleep; not another project's, not today's other work.
func TestOpenRouteSeesEveryJobThatHasNotEnded(t *testing.T) {
	r := routeStore(t)
	want := func(when, project string, open bool) {
		t.Helper()
		if got, err := r.OpenRoute(t.Context(), project); got != open || err != nil {
			t.Errorf("%s: open is %v, %v", when, got, err)
		}
	}
	want("nothing asked", "p", false)
	r.mustStart("pause", "p", "o")
	want("waiting", "p", true)
	want("another project", "p2", false)
	jobs := r.claimed("a#1", 8)
	want("held", "p", true)
	if ok, err := r.EndRoute(t.Context(), jobs[0], nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	want("ended", "p", false)
	if _, err := r.db.Exec(`INSERT INTO due_work (kind, project_id, due_at) VALUES ('backup', 'p', now())`); err != nil {
		t.Fatal(err)
	}
	want("a backup is due", "p", false)
	_ = r.db.Close()
	if open, err := r.OpenRoute(t.Context(), "p"); err == nil {
		t.Errorf("without our database: %v, and no error", open)
	}
}
