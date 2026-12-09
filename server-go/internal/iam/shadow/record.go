package shadow

import (
	"fmt"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// The route label is a pattern from the route table, the action a name from
// the action catalogue, and the other labels a fixed word: none of them can
// carry a project, org or user id.
var (
	decisions = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "excalibase_iam_shadow_total",
		Help: "Requests whose answer was compared with the policy decision, by route, action, outcome and direction.",
	}, []string{"route", "action", "outcome", "direction"})

	events = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "excalibase_iam_shadow_events_total",
		Help: "Requests the IAM shadow check did not compare, and routes the table and the router read differently, by kind.",
	}, []string{"kind"})
)

const (
	outcomeMatch    = "match"
	outcomeMismatch = "mismatch"
	noAction        = "none"
	unknownRoute    = "unmatched"
)

// Result is what the shadow check found for one request. It carries no path,
// id, token or body.
type Result struct {
	Kind       Kind
	Direction  Direction
	Route      string
	Method     string
	Action     string
	RealStatus int
	Decision   int
	Reason     string
	// Routed is the pattern the router reports, set only when it differs from the table's.
	Routed string
}

func count(result Result) {
	route, action := result.Route, result.Action
	if route == "" {
		route = unknownRoute
	}
	if action == "" {
		action = noAction
	}
	if result.Kind != KindCompared {
		events.WithLabelValues(string(result.Kind)).Inc()
		return
	}
	outcome := outcomeMatch
	if result.Direction.Mismatch() {
		outcome = outcomeMismatch
	}
	decisions.WithLabelValues(route, action, outcome, string(result.Direction)).Inc()
}

// mismatchLogBudget is how many mismatches are written to the log a minute; the
// metric counts every one.
const mismatchLogBudget = 20

// lineLimiter lets a fixed number of lines through each window.
type lineLimiter struct {
	mu      sync.Mutex
	window  time.Time
	written int
	now     func() time.Time
}

func (l *lineLimiter) allow() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.window) >= time.Minute {
		l.window, l.written = now, 0
	}
	if l.written >= mismatchLogBudget {
		return false
	}
	l.written++
	return true
}

// lineOf is the log line a result earns, or "" when it earns none; only a line
// that would be written spends the budget.
func lineOf(result Result) string {
	switch {
	case result.Kind == KindCompared && result.Direction.Mismatch():
		return fmt.Sprintf("iam shadow mismatch: %s %s action=%s direction=%s real=%d decision=%d reason=%s",
			result.Method, result.Route, result.Action, result.Direction, result.RealStatus, result.Decision, result.Reason)
	case result.Kind == KindPatternMismatch || result.Kind == KindParamsMismatch:
		return fmt.Sprintf("iam shadow: the route table and the router read %s %s differently (%s, router says %q)", result.Method, result.Route, result.Kind, result.Routed)
	case result.Kind == KindPanic:
		return fmt.Sprintf("iam shadow: the check of %s %s panicked and was dropped", result.Method, result.Route)
	}
	return ""
}
