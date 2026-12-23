package plan

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// graph builds nodes from "key:dep,dep" words; a leading ! marks an error handler.
func graph(words ...string) []Node {
	var nodes []Node
	for _, w := range words {
		key, deps, _ := strings.Cut(w, ":")
		n := Node{Key: strings.TrimPrefix(key, "!"), ErrorHandler: strings.HasPrefix(key, "!")}
		if deps != "" {
			n.DependsOn = strings.Split(deps, ",")
		}
		nodes = append(nodes, n)
	}
	return Start(nodes)
}

func find(nodes []Node, key string) *Node {
	for i := range nodes {
		if nodes[i].Key == key {
			return &nodes[i]
		}
	}
	panic("no node " + key)
}

func set(nodes []Node, key string, state State, reason string) {
	n := find(nodes, key)
	n.State, n.Reason = state, reason
}

// describe renders a decision as "key=STATE(reason) ..." plus the outcome.
func describe(d Decision) string {
	var parts []string
	for _, t := range d.Transitions {
		s := t.Key + "=" + string(t.State)
		if t.Reason != "" {
			s += "(" + t.Reason + ")"
		}
		parts = append(parts, s)
	}
	slices.Sort(parts)
	if d.Done {
		parts = append(parts, "done:"+string(d.Outcome))
	}
	return strings.Join(parts, " ")
}

func expect(t *testing.T, d Decision, want string) {
	t.Helper()
	if got := describe(d); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestStart(t *testing.T) {
	nodes := graph("a", "b:a", "!h")
	got := fmt.Sprint(nodes[0].State, nodes[1].State, nodes[2].State)
	if got != "QUEUED WAITING DORMANT" && got != fmt.Sprint(Queued, Waiting, Dormant) {
		t.Fatal(got)
	}
}

func TestAdvance_UnlocksAJoinOnlyWhenEveryDependencyIsDone(t *testing.T) {
	nodes := graph("a", "b", "c:a,b")
	set(nodes, "a", Success, "")
	expect(t, Advance(nodes), "")
	set(nodes, "b", Warning, "")
	expect(t, Advance(nodes), "c=QUEUED")
}

func TestAdvance_AFailureSkipsEveryDependent(t *testing.T) {
	for _, state := range []State{Failed, TimedOut, Killed} {
		nodes := graph("a", "b:a", "c:b", "d")
		set(nodes, "a", state, "")
		expect(t, Advance(nodes), "b=SKIPPED(upstream_failed) c=SKIPPED(upstream_failed)")
		set(nodes, "b", Skipped, ReasonUpstreamFailed)
		set(nodes, "c", Skipped, ReasonUpstreamFailed)
		set(nodes, "d", Success, "")
		expect(t, Advance(nodes), "done:FAILED")
	}
}

// Tasks may be written in any order, a dependent before what it waits on.
func TestAdvance_SkipsReachTasksWrittenFirst(t *testing.T) {
	nodes := graph("c:b", "b:a", "a")
	set(nodes, "a", Failed, "")
	expect(t, Advance(nodes), "b=SKIPPED(upstream_failed) c=SKIPPED(upstream_failed) done:FAILED")
}

func TestAdvance_AnUnknownDependencyNeverRuns(t *testing.T) {
	expect(t, Advance(graph("a:ghost")), "a=SKIPPED(upstream_failed) done:FAILED")
}

func TestAdvance_RunIfFalseSatisfiesDependents(t *testing.T) {
	nodes := graph("a", "b:a")
	set(nodes, "a", Skipped, ReasonRunIfFalse)
	expect(t, Advance(nodes), "b=QUEUED")
}

func TestAdvance_Outcome(t *testing.T) {
	cases := map[State]string{Success: "done:SUCCESS", Warning: "done:WARNING", Failed: "done:FAILED", TimedOut: "done:FAILED"}
	for state, want := range cases {
		nodes := graph("a", "b")
		set(nodes, "a", Success, "")
		set(nodes, "b", state, "")
		expect(t, Advance(nodes), want)
	}
}

func TestAdvance_ErrorHandlers(t *testing.T) {
	nodes := graph("a", "b:a", "!h")
	set(nodes, "a", Success, "")
	expect(t, Advance(nodes), "b=QUEUED")
	set(nodes, "b", Success, "")
	expect(t, Advance(nodes), "h=SKIPPED(not_needed) done:SUCCESS")

	nodes = graph("a", "b", "!h")
	set(nodes, "a", Failed, "")
	expect(t, Advance(nodes), "h=QUEUED")
	set(nodes, "h", Queued, "")
	set(nodes, "b", Success, "")
	expect(t, Advance(nodes), "") // the handler is still to run
	set(nodes, "h", Failed, "")
	expect(t, Advance(nodes), "done:FAILED")
}

func TestKill(t *testing.T) {
	nodes := graph("a", "b", "c:a", "d", "q", "!h")
	set(nodes, "a", Running, "")
	set(nodes, "b", Paused, "")
	set(nodes, "d", Success, "")
	expect(t, Kill(nodes), "b=KILLED(killed_before_start) c=KILLED(killed_before_start) h=KILLED(killed_before_start) q=KILLED(killed_before_start)")
	for _, key := range []string{"b", "c", "h", "q"} {
		set(nodes, key, Killed, ReasonKilledBeforeStart)
	}
	set(nodes, "a", Killed, "")
	expect(t, Kill(nodes), "done:KILLED")
}

// branching is if -> (yes -> yes2) | (no), and a join of both sides.
func branching() []Node {
	nodes := graph("check", "yes:check", "yes2:yes", "no:check", "join:yes2,no")
	find(nodes, "check").Branches = map[string][]string{"true": {"yes"}, "false": {"no"}}
	return nodes
}

func TestAdvance_RunsOnlyTheTakenBranch(t *testing.T) {
	nodes := branching()
	set(nodes, "check", Success, "")
	find(nodes, "check").Taken = "false"
	expect(t, Advance(nodes), "no=QUEUED yes2=SKIPPED(branch_not_taken) yes=SKIPPED(branch_not_taken)")
	set(nodes, "yes", Skipped, ReasonBranchNotTaken)
	set(nodes, "yes2", Skipped, ReasonBranchNotTaken)
	set(nodes, "no", Success, "")
	expect(t, Advance(nodes), "join=QUEUED")
}

func TestAdvance_NoBranchRunsWhenTheStepDidNotChoose(t *testing.T) {
	for name, c := range map[string]struct {
		state  State
		reason string
	}{"skipped": {Skipped, ReasonRunIfFalse}, "allowed failure": {Warning, ""}} {
		nodes := branching()
		set(nodes, "check", c.state, c.reason)
		find(nodes, "check").Taken = "true"
		got := describe(Advance(nodes))
		for _, key := range []string{"yes", "no", "yes2", "join"} {
			if !strings.Contains(got, key+"=SKIPPED(branch_not_taken)") {
				t.Errorf("%s: %s not skipped: %s", name, key, got)
			}
		}
	}
}

func TestAdvance_AFailedBranchStepFailsItsBranches(t *testing.T) {
	nodes := branching()
	set(nodes, "check", Failed, "")
	got := describe(Advance(nodes))
	if !strings.Contains(got, "yes=SKIPPED(upstream_failed)") || !strings.Contains(got, "done:FAILED") {
		t.Error(got)
	}
}

func TestAdvance_NestedBranches(t *testing.T) {
	nodes := graph("outer", "inner:outer", "deep:inner", "other:outer", "end:deep,other")
	find(nodes, "outer").Branches = map[string][]string{"a": {"inner"}, "b": {"other"}}
	find(nodes, "inner").Branches = map[string][]string{"true": {"deep"}}
	set(nodes, "outer", Success, "")
	find(nodes, "outer").Taken = "b"
	expect(t, Advance(nodes), "deep=SKIPPED(branch_not_taken) inner=SKIPPED(branch_not_taken) other=QUEUED")
}

func TestAdvance_AnUnknownChoiceRunsNoBranch(t *testing.T) {
	nodes := graph("s", "a:s", "free:s")
	find(nodes, "s").Branches = map[string][]string{"x": {"a"}}
	set(nodes, "s", Success, "")
	find(nodes, "s").Taken = "default"
	expect(t, Advance(nodes), "a=SKIPPED(branch_not_taken) free=QUEUED")
}

// A join with one side that ran still runs, whichever side is written first.
func TestAdvance_JoinInEitherOrder(t *testing.T) {
	for _, join := range []string{"join:ran,untaken", "join:untaken,ran"} {
		nodes := graph("s", "ran:s", "untaken:s", join)
		find(nodes, "s").Branches = map[string][]string{"true": {"ran"}, "false": {"untaken"}}
		set(nodes, "s", Success, "")
		find(nodes, "s").Taken = "true"
		set(nodes, "ran", Success, "")
		set(nodes, "untaken", Skipped, ReasonBranchNotTaken)
		expect(t, Advance(nodes), "join=QUEUED")
	}
}

// j is in the branch s did not take and also waits on a task that fails: the
// answer must not depend on which of s and f reports first.
func TestAdvance_SameResultInEitherCompletionOrder(t *testing.T) {
	for _, order := range [][]string{{"s", "f", "g"}, {"f", "s", "g"}, {"g", "f", "s"}} {
		nodes := graph("s", "f", "g", "j:s,f", "k:j,g")
		find(nodes, "s").Branches = map[string][]string{"false": {"j"}}
		find(nodes, "s").Taken = "true"
		for _, key := range order {
			set(nodes, key, map[string]State{"s": Success, "f": Failed, "g": Success}[key], "")
			for _, tr := range Advance(nodes).Transitions {
				set(nodes, tr.Key, tr.State, tr.Reason)
			}
		}
		if j, k := find(nodes, "j"), find(nodes, "k"); j.Reason != ReasonBranchNotTaken || k.State != Queued {
			t.Errorf("%v: j=%s(%s) k=%s(%s)", order, j.State, j.Reason, k.State, k.Reason)
		}
	}
}

// A run in which no task ran did not do what was asked.
func TestAdvance_NothingRanIsNotSuccess(t *testing.T) {
	nodes := graph("a", "b:a", "!h")
	set(nodes, "a", Skipped, ReasonRunIfFalse)
	set(nodes, "b", Skipped, ReasonRunIfFalse)
	expect(t, Advance(nodes), "h=SKIPPED(not_needed) done:WARNING")
}
