package apphost

import (
	"errors"
	"fmt"
	"strings"
)

// A canary deploy (EXC-919) runs a few copies of the new version beside the serving ones and sends them a share
// of the traffic, until a promote makes it the blue-green switch or an abort removes it.
const (
	StrategyCanary = "canary"
	// MaxCanaryPercent: a canary that takes more than half the traffic is a switch, not a test.
	MaxCanaryPercent = 50
	// DefaultCanaryHoldMinutes is how long a canary may run before it is aborted, when the app asked for none.
	DefaultCanaryHoldMinutes = 30
	MinCanaryHoldMinutes     = 5
	MaxCanaryHoldMinutes     = 120
	// canaryPercentSlack is how far the reachable share may be from the one asked for.
	canaryPercentSlack = 15
)

// The statuses of a canary deploy: canary while its copies take a share of the traffic, aborted once removed
// without serving it all. Both are distinct from succeeded and failed so history and CI can tell them apart.
const (
	DeployStatusCanary  = "canary"
	DeployStatusAborted = "aborted"
)

// The report's phases of a running canary: canary while the new version takes a share of the traffic, promoting
// once a promote was accepted and its copies are being brought up to the app's count, traffic still shared.
const (
	PhaseCanary    = "canary"
	PhasePromoting = "promoting"
)

// Promoting is true for a canary whose promote was accepted and has not ended.
func (d *Deploy) Promoting() bool {
	report := d.Spec.Report
	return d.Status == DeployStatusCanary && report != nil && report.Strategy != nil &&
		report.Strategy.Phase == PhasePromoting && report.Strategy.PromoteAt != nil
}

// UnavailableCanaryPercent: the app's copies cannot give a share near the one asked for, so it rolled.
const UnavailableCanaryPercent = "strategy-unavailable: canary-percent-unreachable"

// UnavailableCanaryUnbilled: the install burns credit without surge billing, so the canary's extra copies cannot be billed and the deploy
// runs as a rolling one rather than give compute away.
const UnavailableCanaryUnbilled = "strategy-unavailable: canary-unbilled"

// Why a canary ended without being promoted.
const (
	CanaryAbortAsked      = "asked"
	CanaryAbortHoldEnded  = "hold-ended"
	CanaryAbortUnhealthy  = "unhealthy"
	CanaryAbortNewDeploy  = "new-deploy"
	CanaryAbortStopped    = "stopped"
	CanaryAbortNeverReady = "never-ready"
)

// ErrCanaryPercentUnreachable: no number of copies gives a share within 15 points of the one asked for.
var ErrCanaryPercentUnreachable = errors.New("canaryPercent cannot be reached with this many copies")

// ChooseCanaryCopies is how many copies of the new version run beside replicas serving ones so that they take
// the share nearest percent, and the share they take, rounded. The share is copies/(replicas+copies): traffic
// is spread evenly over ready copies, so it is counted in copies, not set exactly. Copies run from 1 to
// replicas, ties go to fewer copies, and a share more than 15 points from the one asked for is refused with
// the shares that are reachable. A percent of 0 asks for the smallest share: one copy.
func ChooseCanaryCopies(replicas, percent int) (copies, effective int, err error) {
	if replicas < 1 {
		return 0, 0, errors.New("a canary needs at least one serving copy")
	}
	if percent == 0 {
		return 1, canaryShare(replicas, 1), nil
	}
	if percent < 1 || percent > MaxCanaryPercent {
		return 0, 0, fmt.Errorf("canaryPercent must be from 1 to %d", MaxCanaryPercent)
	}
	best := 1
	for c := 2; c <= replicas; c++ {
		// |100c - p(r+c)| / (r+c) compared without division: smaller distance wins, a tie keeps fewer copies.
		if distance(replicas, c, percent)*(replicas+best) < distance(replicas, best, percent)*(replicas+c) {
			best = c
		}
	}
	if distance(replicas, best, percent) > canaryPercentSlack*(replicas+best) {
		return 0, 0, fmt.Errorf("%w: with %d serving copies the reachable shares are %s", ErrCanaryPercentUnreachable, replicas, reachableShares(replicas))
	}
	return best, canaryShare(replicas, best), nil
}

func distance(replicas, copies, percent int) int {
	d := 100*copies - percent*(replicas+copies)
	if d < 0 {
		return -d
	}
	return d
}

// canaryShare is copies' share of replicas+copies, in whole percent, rounded half up.
func canaryShare(replicas, copies int) int {
	return (200*copies + replicas + copies) / (2 * (replicas + copies))
}

func reachableShares(replicas int) string {
	shares := make([]string, 0, replicas)
	for c := 1; c <= replicas; c++ {
		shares = append(shares, fmt.Sprintf("%d%%", canaryShare(replicas, c)))
	}
	return strings.Join(shares, ", ")
}

// CanaryHold is the hold the app asked for, or the default for none.
func CanaryHold(minutes int) int {
	if minutes == 0 {
		return DefaultCanaryHoldMinutes
	}
	return minutes
}

// validateCanary checks the canary settings, which belong to the canary strategy only.
func validateCanary(a *App) error {
	if a.DeployStrategy != StrategyCanary {
		if a.CanaryPercent != 0 || a.CanaryHoldMinutes != 0 {
			return errors.New("canaryPercent and canaryHoldMinutes apply only to deployStrategy canary")
		}
		return nil
	}
	if a.Disk != nil {
		return errors.New("deployStrategy canary needs two versions running at once, and an app with a disk has one writer")
	}
	if a.CanaryPercent < 0 || a.CanaryPercent > MaxCanaryPercent {
		return fmt.Errorf("canaryPercent must be 0 (one copy, the smallest share) or from 1 to %d", MaxCanaryPercent)
	}
	if a.CanaryHoldMinutes != 0 && (a.CanaryHoldMinutes < MinCanaryHoldMinutes || a.CanaryHoldMinutes > MaxCanaryHoldMinutes) {
		return fmt.Errorf("canaryHoldMinutes must be 0 (the default of %d) or from %d to %d", DefaultCanaryHoldMinutes, MinCanaryHoldMinutes, MaxCanaryHoldMinutes)
	}
	return nil
}

// CanaryReachable refuses a canary share the app's copies cannot give within 15 points. It is asked when the
// setting is saved, not by Validate: a frozen config whose share became unreachable deploys as rolling and says
// why, it is not an invalid app. A stopped app is checked when it runs again.
func CanaryReachable(a *App) error {
	if a.DeployStrategy != StrategyCanary || a.Replicas == 0 {
		return nil
	}
	_, _, err := ChooseCanaryCopies(a.Replicas, a.CanaryPercent)
	return err
}
