package plan

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
)

// randomDAG only lets a node depend on earlier ones, so it has no cycle.
func randomDAG(r *rand.Rand) []Node {
	nodes := make([]Node, 1+r.IntN(12))
	for i := range nodes {
		nodes[i] = Node{Key: fmt.Sprintf("n%d", i)}
		for j := range i {
			if r.IntN(3) == 0 {
				depend(r, &nodes[j], &nodes[i])
			}
		}
	}
	for i := range r.IntN(3) {
		nodes = append(nodes, Node{Key: fmt.Sprintf("h%d", i), ErrorHandler: true})
	}
	return Start(nodes)
}

// depend adds the edge, and sometimes puts the task in one of its branches.
func depend(r *rand.Rand, on, task *Node) {
	task.DependsOn = append(task.DependsOn, on.Key)
	if r.IntN(4) != 0 {
		return
	}
	if on.Branches == nil {
		on.Branches = map[string][]string{}
	}
	name := []string{"true", "false"}[r.IntN(2)]
	on.Branches[name] = append(on.Branches[name], task.Key)
}

// result is how one task ends if it gets to run, the same in every order.
type result struct {
	state         State
	reason, taken string
}

func randomResults(r *rand.Rand, nodes []Node) map[string]result {
	out := map[string]result{}
	for _, n := range nodes {
		res := result{state: []State{Success, Success, Success, Warning, Failed, TimedOut, Skipped}[r.IntN(7)]}
		if res.state == Skipped {
			res.reason = ReasonRunIfFalse
		}
		res.taken = []string{"true", "false"}[r.IntN(2)]
		out[n.Key] = res
	}
	return out
}

// play runs a graph to its end, finishing one queued node at a time in the
// order r picks, and returns how often each task was queued.
func play(t *testing.T, r *rand.Rand, nodes []Node, results map[string]result) (Outcome, map[string]int) {
	t.Helper()
	queued := map[string]int{}
	for _, n := range nodes {
		if n.State == Queued {
			queued[n.Key]++
		}
	}
	for range 200 {
		d := Advance(nodes)
		apply(t, nodes, d, queued)
		if d.Done {
			return d.Outcome, queued
		}
		n := pickQueued(t, r, nodes)
		res := results[n.Key]
		n.State, n.Reason, n.Taken = res.state, res.reason, res.taken
	}
	t.Fatal("did not finish")
	return "", nil
}

func apply(t *testing.T, nodes []Node, d Decision, queued map[string]int) {
	t.Helper()
	for _, tr := range d.Transitions {
		n := find(nodes, tr.Key)
		if n.State.Terminal() {
			t.Fatalf("%s left terminal %s for %s", tr.Key, n.State, tr.State)
		}
		n.State, n.Reason = tr.State, tr.Reason
		if tr.State == Queued {
			queued[tr.Key]++
		}
	}
}

func pickQueued(t *testing.T, r *rand.Rand, nodes []Node) *Node {
	t.Helper()
	var ready []int
	for i, n := range nodes {
		if n.State == Queued {
			ready = append(ready, i)
		}
	}
	if len(ready) == 0 {
		t.Fatalf("stuck: %+v", nodes)
	}
	return &nodes[ready[r.IntN(len(ready))]]
}

// TestAdvance_Properties: every run ends, no task is queued twice, a task runs
// only when its dependencies let it, and the outcome matches the states.
func TestAdvance_Properties(t *testing.T) {
	for seed := range uint64(3000) {
		r := rand.New(rand.NewPCG(seed, 7))
		nodes := randomDAG(r)
		results := randomResults(r, nodes)
		again := slices.Clone(nodes)
		got, queued := play(t, r, nodes, results)
		other, _ := play(t, rand.New(rand.NewPCG(seed, 99)), again, results)
		if other != got || !sameStates(nodes, again) {
			t.Fatalf("seed %d: another completion order gave another run\n%+v\n%+v", seed, nodes, again)
		}
		checkFinished(t, seed, nodes, queued)
		if want := expectedOutcome(nodes); got != want {
			t.Fatalf("seed %d: outcome %s want %s (%+v)", seed, got, want, nodes)
		}
	}
}

func checkFinished(t *testing.T, seed uint64, nodes []Node, queued map[string]int) {
	t.Helper()
	for _, n := range nodes {
		if !n.State.Terminal() || queued[n.Key] > 1 {
			t.Fatalf("seed %d: %s ended %s, queued %d times", seed, n.Key, n.State, queued[n.Key])
		}
		if queued[n.Key] == 1 && !n.ErrorHandler && !allowedToRun(nodes, n) {
			t.Fatalf("seed %d: %s ran against its dependencies (%+v)", seed, n.Key, nodes)
		}
	}
}

func sameStates(a, b []Node) bool {
	return slices.EqualFunc(a, b, func(x, y Node) bool { return x.State == y.State && x.Reason == y.Reason })
}

func expectedOutcome(nodes []Node) Outcome {
	want := Succeeded
	if !slices.ContainsFunc(nodes, func(n Node) bool { return !n.ErrorHandler && (n.State == Success || n.State == Warning) }) {
		want = Warned
	}
	for _, n := range nodes {
		if !n.ErrorHandler && (n.State == Failed || n.State == TimedOut) {
			return FailedRun
		}
		if n.State == Warning {
			want = Warned
		}
	}
	return want
}

// allowedToRun: no dependency failed, and each one that lists the task in a
// branch succeeded and chose it.
func allowedToRun(nodes []Node, n Node) bool {
	for _, key := range n.DependsOn {
		d := find(nodes, key)
		if d.State == Failed || d.State == TimedOut || d.Reason == ReasonUpstreamFailed {
			return false
		}
		if listed(d, n.Key) && (d.State != Success || !slices.Contains(d.Branches[d.Taken], n.Key)) {
			return false
		}
	}
	return true
}

func listed(n *Node, key string) bool {
	for _, keys := range n.Branches {
		if slices.Contains(keys, key) {
			return true
		}
	}
	return false
}

// Kill at any point of any run: nothing running is touched, everything else
// ends, and the run finishes as killed once nothing is running.
func TestKill_Properties(t *testing.T) {
	for seed := range uint64(3000) {
		r := rand.New(rand.NewPCG(seed, 11))
		nodes := randomDAG(r)
		playPartly(t, r, nodes)
		running := claimSome(r, nodes)
		d := Kill(nodes)
		apply(t, nodes, d, map[string]int{})
		checkKilled(t, seed, nodes, running)
		if d.Done != (len(running) == 0) {
			t.Fatalf("seed %d: done=%v with %d running", seed, d.Done, len(running))
		}
		for key := range running {
			find(nodes, key).State = Killed
		}
		if last := Kill(nodes); !last.Done || last.Outcome != KilledRun || len(last.Transitions) != 0 {
			t.Fatalf("seed %d: %+v", seed, last)
		}
	}
}

// playPartly finishes a random number of tasks.
func playPartly(t *testing.T, r *rand.Rand, nodes []Node) {
	t.Helper()
	results := randomResults(r, nodes)
	for range r.IntN(len(nodes)) {
		d := Advance(nodes)
		apply(t, nodes, d, map[string]int{})
		if d.Done {
			return
		}
		n := pickQueued(t, r, nodes)
		n.State, n.Reason, n.Taken = results[n.Key].state, results[n.Key].reason, results[n.Key].taken
	}
}

// claimSome marks some of the queued tasks running.
func claimSome(r *rand.Rand, nodes []Node) map[string]bool {
	running := map[string]bool{}
	for i := range nodes {
		if nodes[i].State == Queued && r.IntN(2) == 0 {
			nodes[i].State, running[nodes[i].Key] = Running, true
		}
	}
	return running
}

func checkKilled(t *testing.T, seed uint64, nodes []Node, running map[string]bool) {
	t.Helper()
	for _, n := range nodes {
		if running[n.Key] != (n.State == Running) || (!running[n.Key] && !n.State.Terminal()) {
			t.Fatalf("seed %d: %s is %s after kill", seed, n.Key, n.State)
		}
	}
}
