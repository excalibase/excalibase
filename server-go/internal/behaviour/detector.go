package behaviour

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/netmeter"
)

// History reads what the meter stored.
type History interface {
	RecentNetMinutes(ctx context.Context, since time.Time) ([]netmeter.Sample, error)
	// RecentNetHours is the minutes since a time folded into hours, one row per app and hour.
	RecentNetHours(ctx context.Context, since time.Time) ([]netmeter.Hourly, error)
	NetVolumes(ctx context.Context, now time.Time) ([]AppVolume, error)
}

// Directory says who owns what.
type Directory interface {
	// ReviewDirectory returns every live app and every project, each with its owner, org and tier.
	ReviewDirectory(ctx context.Context) (apps []Subject, projects map[string]Subject, err error)
}

// Reviews keeps the findings for a person to look at.
type Reviews interface {
	RecordFinding(ctx context.Context, f Finding, now time.Time, rules Rules) (Outcome, error)
	PruneReviews(ctx context.Context, now time.Time, dismissedRetentionDays int) error
}

// DetectorDeps wires a Detector. It can read, and it can record a finding;
// it holds nothing that stops, limits or suspends anything.
type DetectorDeps struct {
	History   History
	Directory Directory
	Reviews   Reviews
	// Runs and Blind make a failed or silent evaluation visible; the server wires both.
	Runs  Runs
	Blind BlindAlert
}

// Detector looks at the meter's history on the metrics loop and records what
// behaves like a proxy. It does not act on any app or account.
type Detector struct {
	deps DetectorDeps
	cfg  Config
	now  func() time.Time

	lastEval  time.Time
	lastPrune time.Time
}

const pruneEvery = 24 * time.Hour

func NewDetector(deps DetectorDeps, cfg Config) *Detector {
	return &Detector{deps: deps, cfg: cfg, now: time.Now}
}

// Sample is one tick of the metrics loop; the detector looks at most every cfg.EvalEvery.
func (d *Detector) Sample(ctx context.Context) {
	now := d.now()
	if !d.lastEval.IsZero() && now.Sub(d.lastEval) < d.cfg.EvalEvery {
		return
	}
	d.lastEval = now
	d.evaluate(ctx, now)
	d.pruneIfDue(ctx, now)
}

const dayWindow = 24 * time.Hour

// stepError is a failed step of an evaluation and the stage it belongs to.
type stepError struct {
	stage string
	err   error
}

func (e stepError) Error() string { return e.stage + ": " + e.err.Error() }

func (d *Detector) evaluate(ctx context.Context, now time.Time) {
	run := Run{StartedAt: now, Outcome: RunOK}
	unmeasured, err := d.look(ctx, now)
	run.UnmeasuredCount, run.Unmeasured = len(unmeasured), unmeasured
	if len(run.Unmeasured) > MaxUnmeasuredListed {
		run.Unmeasured = run.Unmeasured[:MaxUnmeasuredListed]
	}
	if err != nil {
		var step stepError
		run.Outcome, run.Stage, run.Error = RunFailed, StageRecord, clip(err.Error())
		if errors.As(err, &step) {
			run.Stage, run.Error = step.stage, clip(step.err.Error())
		}
		log.Printf("ERROR: behaviour review: %s run failed: %s", run.Stage, run.Error)
	}
	run.EndedAt = d.now()
	d.settle(ctx, run)
}

// settle writes the run to the ledger and sets the blind alert. A ledger that
// cannot be written is as blind as a run that failed.
func (d *Detector) settle(ctx context.Context, run Run) {
	blind := run.Outcome == RunFailed
	detail := "behaviour detection failed at " + run.Stage
	if d.deps.Runs != nil {
		if err := d.deps.Runs.RecordRun(ctx, run); err != nil {
			log.Printf("ERROR: behaviour review: record run: %v", err)
			blind, detail = true, "behaviour detection cannot write its run ledger"
		}
	}
	if d.deps.Blind != nil {
		d.deps.Blind.SetBlind(ctx, blind, detail)
	}
}

// look reads the meter's history and records what behaves like a proxy. It
// returns the running apps it has nothing recent for, with the first step that failed.
func (d *Detector) look(ctx context.Context, now time.Time) ([]Unmeasured, error) {
	apps, projects, err := d.deps.Directory.ReviewDirectory(ctx)
	if err != nil {
		return nil, stepError{StageDirectory, fmt.Errorf("directory: %w", err)}
	}
	minutes, err := d.deps.History.RecentNetMinutes(ctx, now.Add(-time.Duration(d.cfg.WindowMinutes)*time.Minute))
	if err != nil {
		return nil, stepError{StageHistory, fmt.Errorf("recent minutes: %w", err)}
	}
	hours, err := d.deps.History.RecentNetHours(ctx, now.Add(-dayWindow))
	if err != nil {
		return nil, stepError{StageHistory, fmt.Errorf("recent hours: %w", err)}
	}
	volumes, err := d.deps.History.NetVolumes(ctx, now)
	if err != nil {
		return nil, stepError{StageHistory, fmt.Errorf("volumes: %w", err)}
	}
	seen := newObservations(minutes, hours, volumes)
	var findings []Finding
	for _, app := range apps {
		key := appKey{app.ProjectID, app.AppID}
		findings = append(findings, Evaluate(d.cfg, app, d.cfg.Reference(app.Tier), seen.app(key))...)
	}
	findings = append(findings, d.ownerFindings(projects, seen)...)
	unmeasured := d.unmeasured(apps, seen, now)
	return unmeasured, d.record(ctx, findings, now)
}

// record stores every finding; one that cannot be stored does not stop the rest, and fails the run.
func (d *Detector) record(ctx context.Context, findings []Finding, now time.Time) error {
	rules := Rules{MuteDays: d.cfg.MuteDays, GrowthFactor: d.cfg.GrowthFactor}
	var failed error
	for _, finding := range findings {
		if _, err := d.deps.Reviews.RecordFinding(ctx, finding, now, rules); err != nil {
			log.Printf("behaviour review: record %s for owner %s: %v", finding.Signal, finding.OwnerID, err)
			failed = stepError{StageRecord, fmt.Errorf("record %s: %w", finding.Signal, err)}
		}
	}
	return failed
}

// unmeasured lists the running apps the meter has no sample of in the last
// UnmeasuredAfter. An app that started inside that time is still within its grace.
func (d *Detector) unmeasured(apps []Subject, seen observations, now time.Time) []Unmeasured {
	cutoff := now.Add(-d.cfg.UnmeasuredAfter)
	var out []Unmeasured
	for _, app := range apps {
		if app.RunningSince.IsZero() || app.RunningSince.After(cutoff) || measuredSince(seen.minutes[appKey{app.ProjectID, app.AppID}], cutoff) {
			continue
		}
		out = append(out, Unmeasured{ProjectID: app.ProjectID, AppID: app.AppID, AppName: app.AppName, OwnerID: app.OwnerID})
	}
	return out
}

func measuredSince(minutes []netmeter.Sample, cutoff time.Time) bool {
	for _, minute := range minutes {
		if !minute.At.Before(cutoff) {
			return true
		}
	}
	return false
}

// ownerFindings judges each owner's traffic per tier: every app it ran on
// that tier, live or deleted, using the owner and tier stored with the
// traffic, so splitting a workload across apps, or deleting and recreating
// one, does not reset the evidence.
func (d *Detector) ownerFindings(projects map[string]Subject, seen observations) []Finding {
	owners := newAttributor(projects)
	for _, key := range seen.keys() {
		owners.add(key, seen)
	}
	return owners.findings(d.cfg)
}

func (d *Detector) pruneIfDue(ctx context.Context, now time.Time) {
	if !d.lastPrune.IsZero() && now.Sub(d.lastPrune) < pruneEvery {
		return
	}
	d.lastPrune = now
	if err := d.deps.Reviews.PruneReviews(ctx, now, d.cfg.DismissedRetentionDays); err != nil {
		log.Printf("behaviour review: prune: %v", err)
	}
}
