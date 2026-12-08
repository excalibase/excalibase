package service

import (
	"strings"
	"testing"
)

func TestActivityText_ShowsOnlyNormalizedStatements(t *testing.T) {
	cases := []struct {
		name, in string
		shown    bool
		want     string
	}{
		{"normalized select", "SELECT * FROM orders WHERE id = $1", true, "SELECT * FROM orders WHERE id = $1"},
		{"leading space and case", "  with x as (select 1) select * from x", true, "with x as (select 1) select * from x"},
		{"a comment is dropped with what it says", "SELECT * FROM orders /* token=abc123 */ WHERE id = $1 -- password hunter2\n", true, "SELECT * FROM orders   WHERE id = $1"},
		{"a nested comment is dropped", "SELECT /* a /* b */ secret */ $1", true, "SELECT   $1"},
		{"a comment marker inside a quoted identifier stays", `SELECT "a--b" FROM t WHERE x = $1`, true, `SELECT "a--b" FROM t WHERE x = $1`},
		{"a string literal the server left in is never shown", "SELECT * FROM t WHERE note = 'card 4111'", false, ""},
		{"a dollar quote left in is never shown", "SELECT $tag$ secret $tag$", false, ""},
		{"a quote that only opens inside a comment is dropped with the comment", "SELECT $1 -- it's", true, "SELECT $1"},
		{"a utility statement keeps its literals in pg_stat_statements", "CREATE ROLE x PASSWORD 'p'", false, ""},
		{"a dollar quote tag with a digit", "SELECT $a1$ secret $a1$", false, ""},
		{"a dollar quote tag with a non-ascii letter", "SELECT $é$ secret $é$", false, ""},
		{"a parameter followed by another is no dollar quote", "SELECT $1, $2 FROM t WHERE a = $10", true, "SELECT $1, $2 FROM t WHERE a = $10"},
		{"a utility statement without a quote is still not shown", "CREATE TABLE t (a int)", false, ""},
		{"alter role", "ALTER ROLE x PASSWORD 'p'", false, ""},
		{"set", "SET search_path = 'a'", false, ""},
		{"a call", "CALL do_it('x')", false, ""},
		{"empty", "   ", false, ""},
		{"too long is cut, not refused", "SELECT " + strings.Repeat("a", activityTextMax+50), true, ""},
	}
	for _, tc := range cases {
		got, shown, _ := activityText(tc.in)
		if shown != tc.shown {
			t.Errorf("%s: shown = %v, want %v (%q)", tc.name, shown, tc.shown, got)
			continue
		}
		if tc.want != "" && strings.TrimSpace(got) != strings.TrimSpace(tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
		if shown && len(got) > activityTextMax {
			t.Errorf("%s: %d bytes shown, cap %d", tc.name, len(got), activityTextMax)
		}
	}
}

func TestLockTree_RootsAreBlockersNobodyBlocks(t *testing.T) {
	sessions := []ActivitySession{
		{PID: 10, BlockedBy: nil},
		{PID: 11, BlockedBy: []int{10}},
		{PID: 12, BlockedBy: []int{11}},
		{PID: 13, BlockedBy: []int{10}},
		{PID: 20, BlockedBy: []int{99}},
		{PID: 30},
	}
	tree := lockTree(sessions)
	if len(tree) != 2 || tree[0].PID != 10 || tree[1].PID != 99 {
		t.Fatalf("roots %+v", tree)
	}
	if len(tree[0].Blocking) != 2 || tree[0].Blocking[0].PID != 11 || len(tree[0].Blocking[0].Blocking) != 1 || tree[0].Blocking[0].Blocking[0].PID != 12 {
		t.Errorf("tree under 10: %+v", tree[0])
	}
	if !tree[1].Hidden || tree[1].Blocking[0].PID != 20 {
		t.Errorf("a blocker that is not a session of this project is shown as a pid only: %+v", tree[1])
	}
}

func TestLockTree_ACycleDoesNotLoop(t *testing.T) {
	tree := lockTree([]ActivitySession{{PID: 1, BlockedBy: []int{2}}, {PID: 2, BlockedBy: []int{1}}})
	if len(tree) == 0 {
		t.Fatal("a deadlock is a lock tree too")
	}
}

func countNodes(nodes []LockNode) int {
	total := 0
	for _, node := range nodes {
		total += 1 + countNodes(node.Blocking)
	}
	return total
}

// pg_blocking_pids lists every waiter ahead in the queue as a blocker too: N waiters on one row would be 2^(N-1)
// paths. Each pid shows once, and the output is as long as the sessions are.
func TestLockTree_AQueueOnOneRowIsLinear(t *testing.T) {
	const waiting = 200
	sessions := []ActivitySession{{PID: 1}}
	for pid := 2; pid <= waiting; pid++ {
		blockers := make([]int, 0, pid-1)
		for earlier := pid - 1; earlier >= 1; earlier-- {
			blockers = append(blockers, earlier, earlier) // parallel workers repeat a pid
		}
		sessions = append(sessions, ActivitySession{PID: pid, BlockedBy: blockers})
	}
	tree := lockTree(sessions)
	if got := countNodes(tree); got != waiting {
		t.Fatalf("%d nodes for %d sessions", got, waiting)
	}
	if len(tree) != 1 || tree[0].PID != 1 {
		t.Errorf("roots %+v", tree[0].PID)
	}
}

func TestLockTree_ACycleShowsBesideOtherRoots(t *testing.T) {
	tree := lockTree([]ActivitySession{
		{PID: 1}, {PID: 2, BlockedBy: []int{1}},
		{PID: 7, BlockedBy: []int{8}}, {PID: 8, BlockedBy: []int{7}},
	})
	if countNodes(tree) != 4 || len(tree) != 2 || tree[0].PID != 1 || tree[1].PID != 7 {
		t.Fatalf("tree %+v", tree)
	}
}

// Breadth-first from the holder: every waiter hangs directly under the session to act on, not in a chain.
func TestLockTree_EveryWaiterHangsUnderTheHolder(t *testing.T) {
	const waiting = 200
	sessions := []ActivitySession{{PID: 1}}
	for pid := 2; pid <= waiting; pid++ {
		blockers := []int{}
		for earlier := pid - 1; earlier >= 1; earlier-- {
			blockers = append(blockers, earlier)
		}
		sessions = append(sessions, ActivitySession{PID: pid, BlockedBy: blockers})
	}
	tree := lockTree(sessions)
	if len(tree) != 1 || len(tree[0].Blocking) != waiting-1 {
		t.Fatalf("the holder has %d waiters under it, want %d", len(tree[0].Blocking), waiting-1)
	}
	for _, waiter := range tree[0].Blocking {
		if len(waiter.Blocking) != 0 {
			t.Fatalf("waiter %d has children: a chain, not a fan", waiter.PID)
		}
	}
}

func TestActivityText_SaysWhenTheTextWasCut(t *testing.T) {
	_, shown, cut := activityText("SELECT " + strings.Repeat("a", activityTextMax+50))
	if !shown || !cut {
		t.Errorf("shown %v cut %v", shown, cut)
	}
	if _, _, cut := activityText("SELECT 1"); cut {
		t.Error("a short statement is not cut")
	}
}
