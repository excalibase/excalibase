package plan

import (
	"fmt"
	"strings"
	"testing"
)

func states(nodes []Node) string {
	parts := make([]string, len(nodes))
	for i, n := range nodes {
		parts[i] = fmt.Sprintf("%s=%s", n.Key, n.State)
	}
	return strings.Join(parts, " ")
}

func TestRestart_ReopensWhatFailedAndKeepsWhatWorked(t *testing.T) {
	nodes := []Node{
		{Key: "ok", State: Success},
		{Key: "warned", State: Warning},
		{Key: "bad", State: Failed, DependsOn: []string{"ok"}},
		{Key: "slow", State: TimedOut},
		{Key: "after", State: Skipped, Reason: ReasonUpstreamFailed, DependsOn: []string{"bad"}},
		{Key: "cut", State: Killed, Reason: ReasonKilledBeforeStart},
		{Key: "later", State: Skipped, Reason: ReasonKilledBeforeStart, DependsOn: []string{"cut"}},
		{Key: "off", State: Skipped, Reason: ReasonRunIfFalse},
		{Key: "branch", State: Skipped, Reason: ReasonBranchNotTaken},
		{Key: "handler", State: Success, ErrorHandler: true},
		{Key: "unused", State: Skipped, Reason: ReasonNotNeeded, ErrorHandler: true},
	}
	got := states(Restart(nodes))
	want := "ok=SUCCESS warned=WARNING bad=QUEUED slow=QUEUED after=WAITING cut=QUEUED later=WAITING off=SKIPPED branch=SKIPPED handler=DORMANT unused=DORMANT"
	if got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
	if nodes[2].State != Failed {
		t.Error("changed its argument")
	}
}
