//go:build integration

package duework_test

import (
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/duework"
)

// killedEverywhere takes its routes and steps from the lists themselves: a new route or step is killed too, with nothing
// added here. The end must be the one of the same route undisturbed, and another customer's job beside it ends well.
func killedEverywhere(t *testing.T, undo bool, points []string) {
	for name, route := range (&world{}).routes() {
		if undo && route.Tries == 0 {
			continue
		}
		t.Run(name, func(t *testing.T) { killedAtEveryPoint(t, route, undo, points) })
	}
}

func killedAtEveryPoint(t *testing.T, route duework.Route, undo bool, points []string) {
	t.Helper()
	ends := &endings{of: map[string]string{}}
	t.Run("all", func(t *testing.T) {
		t.Run("undisturbed", func(t *testing.T) { ends.set("undisturbed", killedAt(t, route, undo, "", "")) })
		for _, step := range route.Names() {
			for _, point := range points {
				t.Run(step+"-"+point, func(t *testing.T) { ends.set(step+"-"+point, killedAt(t, route, undo, step, point)) })
			}
		}
	})
	for as, end := range ends.of {
		if want := ends.of["undisturbed"]; end != want {
			t.Errorf("killed at %s it ends as %q, undisturbed as %q", as, end, want)
		}
	}
	t.Logf("%s: %d ends, all must be %q", route.Name, len(ends.of), ends.of["undisturbed"])
}

type endings struct {
	mu sync.Mutex
	of map[string]string
}

func (e *endings) set(as, end string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.of[as] = end
}

// killedAt runs one route with two servers, one of which is killed there, and answers how it ended.
func killedAt(t *testing.T, route duework.Route, undo bool, step, point string) string {
	r := newRig(t)
	r.before(route.Name)
	r.mustClick(route.Name, "p", "o")
	r.mustClick("create", "neighbour", "another")
	last, tag := route.Names()[len(route.Steps)-1], step
	env := []string{"KILLPROJECT=p", "LEASE=" + shortLease.String()}
	if undo {
		tag = "undo-" + step
		env = append(env, "FAILPROJECT=p", "FAIL="+last+":99:error")
	}
	if step != "" {
		env = append(env, "KILL="+tag+":"+point+":1")
	}
	start(t, r.dsn, "a", env...)
	start(t, r.dsn, "b", env...)
	r.gone("p")
	r.wait("neighbour", "READY")
	r.sawOneKill(step, point, undo)
	if again := r.ask(`SELECT string_agg(step, ',') FROM (SELECT step FROM calls WHERE project = 'p' GROUP BY step, undo HAVING count(*) > 1 AND step <> $1 AND step <> $2) x`, step, last); again != "" {
		t.Errorf("steps already saved ran again: %s", again)
	}
	return r.status("p") + ": " + r.things("p")
}

func (r *rig) sawOneKill(step, point string, undo bool) {
	r.t.Helper()
	if step == "" || r.ask(`SELECT count(*) FROM killed`) == "1" {
		return
	}
	// a step (or its undo) without a call to the outside has no half way
	if point != "half" || r.ask(`SELECT count(*) FROM calls WHERE project = 'p' AND step = $1 AND undo = $2`, step, undo) != "0" {
		r.t.Error("nobody was killed")
	}
}

func TestKilledAfterEveryStep(t *testing.T) {
	killedEverywhere(t, false, []string{"before", "half", "after", "saving"})
}

func TestKilledAfterEveryUndoStep(t *testing.T) {
	killedEverywhere(t, true, []string{"before", "half", "after"})
}
