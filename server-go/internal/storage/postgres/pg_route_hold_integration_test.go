//go:build integration

package postgres

import (
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

func (r routeTest) hold(project string, on bool) (holder string) {
	r.t.Helper()
	return r.one(`UPDATE due_work SET on_hold = $2 WHERE project_id = $1 RETURNING COALESCE(lease_owner, '')`, project, on)
}

// Staff hold a job: no server takes it, its customer's other jobs go on, and no click of the customer lets it go.
func TestAHeldJobIsNotClaimed(t *testing.T) {
	r := routeStore(t)
	r.mustStart("pause", "held", "o")
	r.mustStart("pause", "other", "o")
	r.hold("held", true)
	onePlace := func(c *storage.RouteClaim) { c.PerOrg = 1 }
	if got := r.claimed("a#1", 8, onePlace); len(got) != 1 || got[0].ProjectID != "other" {
		t.Errorf("claimed %+v, want the other job only", got)
	}
	if err := r.start("delete", "held", "o", nil, "*"); err != nil {
		t.Errorf("a delete over a held job is refused: %v", err)
	}
	if got := r.claimed("a#2", 8); len(got) != 0 {
		t.Errorf("the customer's delete let it go: %+v", got)
	}
	r.hold("held", false)
	if got := r.claimed("a#3", 8); len(got) != 1 || got[0].Route != "delete" {
		t.Errorf("let go, claimed %+v", got)
	}
}

// manySleepers makes a claim slow enough for something else to happen in the middle of it.
func (r routeTest) manySleepers() {
	r.t.Helper()
	if _, err := r.db.Exec(`INSERT INTO due_work (kind, project_id, route, org_id, steps, due_at)
		SELECT 'project', 'later' || i, 'pause', 'o' || i, '{work}', now() + interval '1 day' FROM generate_series(1, 3000) i`); err != nil {
		r.t.Fatal(err)
	}
}

// Staff hold a job at the very moment a server claims it: either the hold sees the server's name, or the server does not get it.
func TestAHoldBesideAClaim(t *testing.T) {
	r := routeStore(t)
	r.manySleepers()
	for i := range 150 {
		p := fmt.Sprint("p", i)
		r.mustStart("pause", p, p)
		seen := make(chan string, 1)
		go func() { seen <- r.hold(p, true) }()
		got := r.claimed(fmt.Sprintf("a#%d", i), 8)
		if holder := <-seen; holder == "" && len(got) != 0 {
			t.Fatalf("round %d: held while nobody had it, and claimed all the same", i)
		}
		if _, err := r.db.Exec(`DELETE FROM due_work WHERE project_id = $1`, p); err != nil {
			t.Fatal(err)
		}
	}
}

// Staff accept while another server's look is between "is it older?" and its claim. Days later our database is restored again:
// a row from before that must wait. And a look that asked before the stop: the stop is written again, no old row runs.
func TestALookThatMeetsTheAcceptLeavesNoOldStop(t *testing.T) {
	r := routeStore(t)
	stopped := func(c *storage.RouteClaim) { c.Stopped, c.GoOn = true, []string{"pause"} }
	r.claimed("a#1", 8, stopped)
	if err := r.Accepted(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.claimed("b#1", 8, stopped) // b asked before the accept
	r.claimed("b#2", 8)          // all is well again
	r.mustStart("pause", "old", "o")
	if got := r.claimed("b#3", 8, stopped); len(got) != 0 {
		t.Errorf("a row from before the stop runs before staff have looked: %+v", got)
	}
	r.mustStart("pause", "between", "o2")
	r.claimed("c#1", 0) // c asked before the stop and takes nothing
	if got := r.claimed("b#4", 8, stopped); len(got) != 0 {
		t.Errorf("after a late ordinary look: %+v", got)
	}
	r.mustStart("pause", "new", "o3")
	if got := r.claimed("b#5", 8, stopped); len(got) != 1 || got[0].ProjectID != "new" {
		t.Errorf("a new click does not go on: %+v", got)
	}
}
