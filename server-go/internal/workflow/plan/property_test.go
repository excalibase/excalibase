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

// play runs a graph to its end, finishing one queued node at a time at random,
// and returns how often each task was queued.
func play(t *testing.T, r *rand.Rand, nodes []Node) (Outcome, map[string]int) {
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
		finishOne(t, r, nodes)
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

func finishOne(t *testing.T, r *rand.Rand, nodes []Node) {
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
	n := &nodes[ready[r.IntN(len(ready))]]
	n.State = []State{Success, Success, Success, Warning, Failed, TimedOut, Skipped}[r.IntN(7)]
	if n.State == Skipped {
		n.Reason = ReasonRunIfFalse
	}
	n.Taken = []string{"true", "false"}[r.IntN(2)]
}

// TestAdvance_Properties: every run ends, no task is queued twice, a task runs
// only when its dependencies let it, and the outcome matches the states.
func TestAdvance_Properties(t *testing.T) {
	for seed := range uint64(3000) {
		r := rand.New(rand.NewPCG(seed, 7))
		nodes := randomDAG(r)
		got, queued := play(t, r, nodes)
		for _, n := range nodes {
			if !n.State.Terminal() || queued[n.Key] > 1 {
				t.Fatalf("seed %d: %s ended %s, queued %d times", seed, n.Key, n.State, queued[n.Key])
			}
			if queued[n.Key] == 1 && !n.ErrorHandler && !allowedToRun(nodes, n) {
				t.Fatalf("seed %d: %s ran against its dependencies (%+v)", seed, n.Key, nodes)
			}
		}
		if want := expectedOutcome(nodes); got != want {
			t.Fatalf("seed %d: outcome %s want %s (%+v)", seed, got, want, nodes)
		}
	}
}

func expectedOutcome(nodes []Node) Outcome {
	want := Succeeded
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
