package plan

import "slices"

// Restart reopens an ended run from where it failed: what failed, was killed or
// was skipped because of either waits again, error handlers sleep again, and
// what succeeded keeps its result.
func Restart(nodes []Node) []Node {
	out := slices.Clone(nodes)
	for i, n := range out {
		switch {
		case n.ErrorHandler:
			out[i].State, out[i].Reason = Dormant, ""
		case reopens(n):
			out[i].State, out[i].Reason = Waiting, ""
		}
	}
	for _, t := range Advance(out).Transitions {
		i := slices.IndexFunc(out, func(n Node) bool { return n.Key == t.Key })
		out[i].State, out[i].Reason = t.State, t.Reason
	}
	return out
}

func reopens(n Node) bool {
	switch n.State {
	case Failed, TimedOut, Killed:
		return true
	case Skipped:
		return n.Reason == ReasonUpstreamFailed || n.Reason == ReasonKilledBeforeStart
	}
	return false
}
