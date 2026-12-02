package behaviour

import (
	"context"
	"time"
)

// Run outcomes.
const (
	RunOK     = "ok"
	RunFailed = "failed"
)

// The step of a run that failed.
const (
	StageDirectory = "directory"
	StageHistory   = "history"
	StageRecord    = "record"
)

// MaxUnmeasuredListed caps the apps one run lists by name; the count is always whole.
const MaxUnmeasuredListed = 100

// maxRunError cuts the text a failed run keeps, so a long driver message cannot fill the ledger.
const maxRunError = 200

// SignalUnmeasured is the state of a running app the meter has nothing recent
// for. It is a third state beside clean and flagged, never a finding: it
// cannot open, lower or raise a review, and Actionable refuses it.
const SignalUnmeasured = "unmeasured"

// Unmeasured is a running app the meter has no recent samples for.
type Unmeasured struct {
	ProjectID string `json:"projectId"`
	AppID     string `json:"appId"`
	AppName   string `json:"appName"`
	OwnerID   string `json:"ownerId"`
}

// Run is one evaluation as the ledger keeps it. A step that fails is a failed
// run with its stage, never only a log line: a run that did not look must not
// read as a run that found nothing.
type Run struct {
	StartedAt, EndedAt time.Time
	Outcome            string
	Stage              string
	Error              string
	// UnmeasuredCount is every running app with no recent samples; Unmeasured names the first MaxUnmeasuredListed.
	UnmeasuredCount int
	Unmeasured      []Unmeasured
}

// Runs is the ledger the detector writes each evaluation to.
type Runs interface {
	RecordRun(ctx context.Context, run Run) error
}

// BlindAlert raises or clears the platform alert that detection cannot see.
type BlindAlert interface {
	SetBlind(ctx context.Context, blind bool, detail string)
}

// Actionable says whether a finding rests on measured evidence. Anything that
// stops, limits or suspends an app must ask this first: an unmeasured app is
// never evidence of abuse, and never evidence of its absence.
func Actionable(f Finding) bool { return f.Signal != SignalUnmeasured }

func clip(text string) string {
	if runes := []rune(text); len(runes) > maxRunError {
		return string(runes[:maxRunError]) + "..."
	}
	return text
}

// Detection states, as the admin sees them.
const (
	HealthOK       = "ok"
	HealthPartial  = "partial"
	HealthBlind    = "blind"
	HealthStarting = "starting"
)

// RunState is what the ledger holds that matters now: the latest run and, if
// it failed, when the unbroken run of failures began.
type RunState struct {
	Latest       *Run
	FailingSince *time.Time
}

// Health is whether detection can see, for the admin banner.
type Health struct {
	State      string     `json:"state"`
	Since      *time.Time `json:"since,omitempty"`
	Stage      string     `json:"stage,omitempty"`
	LastRun    *time.Time `json:"lastRun,omitempty"`
	Unmeasured int        `json:"unmeasured"`
}

// Assess reads the ledger. No run yet is "starting", never "ok". A latest run
// that failed, or that is older than staleAfter, is blind: a loop that stopped
// leaves no failed run, so silence is the failure.
func Assess(state RunState, now time.Time, staleAfter time.Duration) Health {
	latest := state.Latest
	if latest == nil {
		return Health{State: HealthStarting}
	}
	health := Health{LastRun: &latest.StartedAt, Unmeasured: latest.UnmeasuredCount}
	switch {
	case latest.Outcome == RunFailed:
		health.State, health.Stage, health.Since = HealthBlind, latest.Stage, state.FailingSince
		if health.Since == nil {
			health.Since = &latest.StartedAt
		}
	case now.Sub(latest.StartedAt) > staleAfter:
		due := latest.StartedAt.Add(staleAfter)
		health.State, health.Since = HealthBlind, &due
	case latest.UnmeasuredCount > 0:
		health.State = HealthPartial
	default:
		health.State = HealthOK
	}
	return health
}
