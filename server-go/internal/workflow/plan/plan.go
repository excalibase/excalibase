// Package plan is the state machine of one run: given every task's state, what
// changes next. It does no I/O, so the caller applies its answer in the same
// transaction it read the states in.
package plan

import "slices"

// State is where one task run is.
type State string

// Task run states.
const (
	Waiting  State = "WAITING" // dependencies are not done
	Dormant  State = "DORMANT" // an error handler nothing has woken
	Queued   State = "QUEUED"
	Running  State = "RUNNING"
	Paused   State = "PAUSED"
	Success  State = "SUCCESS"
	Warning  State = "WARNING" // failed, and allowed to
	Failed   State = "FAILED"
	TimedOut State = "TIMED_OUT"
	Killed   State = "KILLED"
	Skipped  State = "SKIPPED"
)

// Terminal says the task will not change again.
func (s State) Terminal() bool {
	switch s {
	case Success, Warning, Failed, TimedOut, Killed, Skipped:
		return true
	}
	return false
}

// Why a task was skipped or killed.
const (
	ReasonRunIfFalse        = "run_if_false"
	ReasonBranchNotTaken    = "branch_not_taken"
	ReasonUpstreamFailed    = "upstream_failed"
	ReasonKilledBeforeStart = "killed_before_start"
	ReasonNotNeeded         = "not_needed"
)

// Outcome is how a finished run ended.
type Outcome string

// Run outcomes.
const (
	Succeeded Outcome = "SUCCESS"
	Warned    Outcome = "WARNING"
	FailedRun Outcome = "FAILED"
	KilledRun Outcome = "KILLED"
)

// Node is one task run as the planner sees it.
type Node struct {
	Key          string
	State        State
	Reason       string
	DependsOn    []string
	ErrorHandler bool
	// Branches names, for an if or switch task, the tasks each choice lets run,
	// and Taken is the choice it made when it succeeded: "true" or "false" for
	// if; for switch the matched case, or "default" when the value matched none.
	// The engine must set it: a name not in Branches runs no branch at all.
	Branches map[string][]string
	Taken    string
}

// Transition is one change to apply.
type Transition struct {
	Key    string
	State  State
	Reason string
}

// Decision is what to do now. Done means the run is over, with Outcome.
type Decision struct {
	Transitions []Transition
	Done        bool
	Outcome     Outcome
}

// Start sets the first state of every node of a new run.
func Start(nodes []Node) []Node {
	out := slices.Clone(nodes)
	for i := range out {
		switch {
		case out[i].ErrorHandler:
			out[i].State = Dormant
		case len(out[i].DependsOn) == 0:
			out[i].State = Queued
		default:
			out[i].State = Waiting
		}
	}
	return out
}

// run is a working copy of the nodes that records every change made to it.
type run struct {
	nodes       []Node
	byKey       map[string]int
	transitions []Transition
}

func newRun(nodes []Node) *run {
	r := &run{nodes: slices.Clone(nodes), byKey: make(map[string]int, len(nodes))}
	for i, n := range r.nodes {
		r.byKey[n.Key] = i
	}
	return r
}

func (r *run) move(i int, state State, reason string) {
	r.nodes[i].State, r.nodes[i].Reason = state, reason
	r.transitions = append(r.transitions, Transition{Key: r.nodes[i].Key, State: state, Reason: reason})
}

// Advance unlocks, skips and wakes tasks until nothing more changes, and says
// whether the run is over. It does not change nodes.
func Advance(nodes []Node) Decision {
	r := newRun(nodes)
	for r.settle() {
	}
	if slices.ContainsFunc(r.nodes, failedStep) {
		r.moveAll(Dormant, Queued, "")
	}
	if slices.ContainsFunc(r.nodes, pending) {
		return Decision{Transitions: r.transitions}
	}
	outcome := r.outcome()
	r.moveAll(Dormant, Skipped, ReasonNotNeeded)
	return Decision{Transitions: r.transitions, Done: true, Outcome: outcome}
}

// Kill ends every task that has not started. A running one is left to report;
// the run is over once none is running.
func Kill(nodes []Node) Decision {
	r := newRun(nodes)
	for i, n := range r.nodes {
		if !n.State.Terminal() && n.State != Running {
			r.move(i, Killed, ReasonKilledBeforeStart)
		}
	}
	if slices.ContainsFunc(r.nodes, func(n Node) bool { return n.State == Running }) {
		return Decision{Transitions: r.transitions}
	}
	return Decision{Transitions: r.transitions, Done: true, Outcome: KilledRun}
}

func (r *run) moveAll(from, to State, reason string) {
	for i, n := range r.nodes {
		if n.State == from {
			r.move(i, to, reason)
		}
	}
}

// settle moves every waiting task whose fate is now known, and reports whether
// any moved: a skip can decide the tasks behind it.
func (r *run) settle() bool {
	changed := false
	for i, n := range r.nodes {
		if n.State != Waiting {
			continue
		}
		if state, reason, ok := r.fate(n); ok {
			r.move(i, state, reason)
			changed = true
		}
	}
	return changed
}

// fate says what a waiting task becomes, or false while it must still wait.
// It depends only on how the dependencies end, never on which ended first:
// first whether a branching step left the task out, so that step is waited for,
// then whether a dependency failed.
func (r *run) fate(n Node) (State, string, bool) {
	var seen struct{ waiting, choiceOpen, blocked, declined, ran bool }
	for _, key := range n.DependsOn {
		i, known := r.byKey[key]
		if !known {
			seen.blocked = true
			continue
		}
		dep := r.nodes[i]
		switch {
		case !dep.State.Terminal():
			seen.waiting = true
			seen.choiceOpen = seen.choiceOpen || lists(dep, n.Key)
		case blocks(dep):
			seen.blocked = true
		default:
			seen.declined = seen.declined || declined(dep, n.Key)
			seen.ran = seen.ran || dep.State != Skipped || dep.Reason != ReasonBranchNotTaken
		}
	}
	switch {
	case seen.declined:
		return Skipped, ReasonBranchNotTaken, true
	case seen.blocked && !seen.choiceOpen:
		return Skipped, ReasonUpstreamFailed, true
	case seen.waiting:
		return "", "", false
	case len(n.DependsOn) > 0 && !seen.ran:
		return Skipped, ReasonBranchNotTaken, true
	}
	return Queued, "", true
}

// blocks reports a dependency that can never be satisfied.
func blocks(n Node) bool {
	switch n.State {
	case Failed, TimedOut, Killed:
		return true
	case Skipped:
		return n.Reason == ReasonUpstreamFailed
	}
	return false
}

// lists reports that a branch of the step names key.
func lists(step Node, key string) bool {
	for _, keys := range step.Branches {
		if slices.Contains(keys, key) {
			return true
		}
	}
	return false
}

// declined reports that the finished dependency has key in a branch and did not
// take it. A branching step that was skipped, or allowed to fail, took none.
func declined(dep Node, key string) bool {
	return lists(dep, key) && (dep.State != Success || !slices.Contains(dep.Branches[dep.Taken], key))
}

func failedStep(n Node) bool {
	return !n.ErrorHandler && (n.State == Failed || n.State == TimedOut || n.State == Killed)
}

// pending is a task the run still waits for.
func pending(n Node) bool { return !n.State.Terminal() && n.State != Dormant }

func (r *run) outcome() Outcome {
	switch {
	case slices.ContainsFunc(r.nodes, failedStep), r.broken():
		return FailedRun
	case slices.ContainsFunc(r.nodes, func(n Node) bool { return n.State == Warning }):
		return Warned
	}
	// A run in which nothing ran did not do what was asked.
	if !slices.ContainsFunc(r.nodes, ran) {
		return Warned
	}
	return Succeeded
}

// broken reports a task waiting on one that does not exist.
func (r *run) broken() bool {
	return slices.ContainsFunc(r.nodes, func(n Node) bool {
		return slices.ContainsFunc(n.DependsOn, func(key string) bool {
			_, known := r.byKey[key]
			return !known
		})
	})
}

func ran(n Node) bool { return !n.ErrorHandler && n.State == Success }
