package abusetriage

import (
	"strings"
	"time"
)

// Outcomes of one run of the agent's job.
const (
	RunOK    = "ok"
	RunError = "error"

	maxRunError = 500
)

// Run is one heartbeat: the job says it looked, how much, and whether it failed.
// The console reads the newest one to say whether the agent is silent.
type Run struct {
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
	Seen       int       `json:"seen"`
	Reported   int       `json:"reported"`
	Errors     int       `json:"errors"`
	Outcome    string    `json:"outcome"`
	Error      string    `json:"error,omitempty"`
}

// Validate refuses a heartbeat that cannot be true.
func (run Run) Validate(now time.Time) error {
	switch {
	case run.Outcome != RunOK && run.Outcome != RunError:
		return invalid("outcome must be ok or error")
	case run.Outcome == RunError && run.Error == "":
		return invalid("an error outcome needs an error text")
	case len(run.Error) > maxRunError:
		return invalid("error may be at most %d characters", maxRunError)
	case strings.ContainsFunc(run.Error, hiddenChar):
		return invalid("error may not hold control or invisible characters")
	case run.FinishedAt.Before(run.StartedAt):
		return invalid("the run finished before it started")
	case run.FinishedAt.After(now.Add(clockSkew)):
		return invalid("the run finished in the future")
	}
	for _, count := range []int{run.Seen, run.Reported, run.Errors} {
		if count < 0 || count > maxRunCount {
			return invalid("counts must be between 0 and %d", maxRunCount)
		}
	}
	return nil
}
