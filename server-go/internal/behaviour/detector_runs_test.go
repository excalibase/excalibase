package behaviour

import (
	"context"
	"errors"
	"testing"
	"time"
)

type recordedRuns struct {
	runs []Run
	err  error
}

func (r *recordedRuns) RecordRun(_ context.Context, run Run) error {
	r.runs = append(r.runs, run)
	return r.err
}

type recordedBlind struct{ states []bool }

func (r *recordedBlind) SetBlind(_ context.Context, blind bool, _ string) {
	r.states = append(r.states, blind)
}

func detectorWithLedger(history *fakeHistory, dir fakeDirectory, reviews *recordedReviews, runs *recordedRuns, blind *recordedBlind) *Detector {
	clock := now
	detector := NewDetector(DetectorDeps{History: history, Directory: dir, Reviews: reviews, Runs: runs, Blind: blind}, testConfig())
	detector.now = func() time.Time { return clock }
	return detector
}

func runningApps(apps []Subject, since time.Time) []Subject {
	out := make([]Subject, len(apps))
	for i, app := range apps {
		app.RunningSince = since
		out[i] = app
	}
	return out
}

func TestDetector_AFailedStepIsRecordedAsAFailedRunNotLostInTheLog(t *testing.T) {
	projects, apps := ownerProjects()
	for stage, c := range map[string]struct {
		history *fakeHistory
		dir     fakeDirectory
	}{
		StageDirectory: {&fakeHistory{}, fakeDirectory{err: errors.New("db")}},
		StageHistory:   {&fakeHistory{err: errors.New("db")}, fakeDirectory{apps: apps, projects: projects}},
	} {
		runs, blind := &recordedRuns{}, &recordedBlind{}
		detectorWithLedger(c.history, c.dir, &recordedReviews{}, runs, blind).Sample(context.Background())
		if len(runs.runs) != 1 || runs.runs[0].Outcome != RunFailed || runs.runs[0].Stage != stage || runs.runs[0].Error == "" {
			t.Errorf("%s: runs = %+v", stage, runs.runs)
		}
		if len(blind.states) != 1 || !blind.states[0] {
			t.Errorf("%s: a failed run raises the blind alert: %v", stage, blind.states)
		}
	}
}

func TestDetector_AFindingThatCannotBeStoredFailsTheRunButTheRestAreStillTried(t *testing.T) {
	projects, apps := ownerProjects()
	minutes := append(minutesFor("p1", "a", 95, 0.1), minutesFor("p3", "d", 95, 0.1)...)
	reviews, runs, blind := &recordedReviews{err: errors.New("db")}, &recordedRuns{}, &recordedBlind{}
	detectorWithLedger(&fakeHistory{minutes: minutes}, fakeDirectory{apps: apps, projects: projects}, reviews, runs, blind).Sample(context.Background())
	if len(reviews.findings) < 2 {
		t.Fatalf("every finding is attempted: %d", len(reviews.findings))
	}
	if len(runs.runs) != 1 || runs.runs[0].Outcome != RunFailed || runs.runs[0].Stage != StageRecord {
		t.Fatalf("runs = %+v", runs.runs)
	}
}

func TestDetector_ACleanRunIsRecordedOkAndClearsTheBlindAlert(t *testing.T) {
	projects, apps := ownerProjects()
	runs, blind := &recordedRuns{}, &recordedBlind{}
	minutes := append(append(minutesFor("p1", "a", 5, 1), minutesFor("p1", "b", 5, 1)...), append(minutesFor("p2", "c", 5, 1), minutesFor("p3", "d", 5, 1)...)...)
	detectorWithLedger(&fakeHistory{minutes: minutes}, fakeDirectory{apps: runningApps(apps, now.Add(-time.Hour)), projects: projects}, &recordedReviews{}, runs, blind).Sample(context.Background())
	if len(runs.runs) != 1 || runs.runs[0].Outcome != RunOK || len(runs.runs[0].Unmeasured) != 0 {
		t.Fatalf("runs = %+v", runs.runs)
	}
	if len(blind.states) != 1 || blind.states[0] {
		t.Fatalf("an ok run clears the alert: %v", blind.states)
	}
}

func TestDetector_ALedgerThatCannotBeWrittenIsBlindToo(t *testing.T) {
	projects, apps := ownerProjects()
	runs, blind := &recordedRuns{err: errors.New("db")}, &recordedBlind{}
	detectorWithLedger(&fakeHistory{}, fakeDirectory{apps: apps, projects: projects}, &recordedReviews{}, runs, blind).Sample(context.Background())
	if len(blind.states) != 1 || !blind.states[0] {
		t.Fatalf("a run nobody can see is not a clean run: %v", blind.states)
	}
}

func TestDetector_ARunningAppWithNoRecentSamplesIsUnmeasuredNeverClean(t *testing.T) {
	projects, apps := ownerProjects()
	apps = runningApps(apps, now.Add(-2*time.Hour))
	apps[3].RunningSince = now.Add(-5 * time.Minute) // d started 5 minutes ago: still inside the grace
	// a is measured now; b only 30 minutes ago; c has nothing at all.
	stale := minutesFor("p1", "b", 5, 1)[:30]
	minutes := append(minutesFor("p1", "a", 5, 1), stale...)
	runs := &recordedRuns{}
	reviews := &recordedReviews{}
	detectorWithLedger(&fakeHistory{minutes: minutes}, fakeDirectory{apps: apps, projects: projects}, reviews, runs, &recordedBlind{}).Sample(context.Background())
	got := runs.runs[0].Unmeasured
	if len(got) != 2 || got[0].AppID != "b" || got[1].AppID != "c" || got[0].OwnerID != "u1" || got[0].AppName != "name-b" {
		t.Fatalf("unmeasured = %+v, want b (stale) and c (none), not a (fresh) or d (just started)", got)
	}
	if runs.runs[0].Outcome != RunOK {
		t.Fatalf("unmeasured apps are reported beside an ok run: %+v", runs.runs[0])
	}
	if len(reviews.findings) != 0 {
		t.Fatalf("unmeasured is not a finding, so it can never open or lower a review: %+v", reviews.findings)
	}
}

func TestDetector_AnAppThatIsNotRunningIsNotUnmeasured(t *testing.T) {
	projects, apps := ownerProjects() // RunningSince is zero: stopped, failed or still being created
	runs := &recordedRuns{}
	detectorWithLedger(&fakeHistory{}, fakeDirectory{apps: apps, projects: projects}, &recordedReviews{}, runs, &recordedBlind{}).Sample(context.Background())
	if len(runs.runs[0].Unmeasured) != 0 {
		t.Fatalf("unmeasured = %+v", runs.runs[0].Unmeasured)
	}
}

func TestDetector_TheUnmeasuredListIsCappedButCountedInFull(t *testing.T) {
	projects, _ := ownerProjects()
	var apps []Subject
	for i := 0; i < MaxUnmeasuredListed+5; i++ {
		s := projects["p1"]
		s.AppID, s.RunningSince = string(rune('a'+i%26))+string(rune('a'+i/26)), now.Add(-time.Hour)
		apps = append(apps, s)
	}
	runs := &recordedRuns{}
	detectorWithLedger(&fakeHistory{}, fakeDirectory{apps: apps, projects: projects}, &recordedReviews{}, runs, &recordedBlind{}).Sample(context.Background())
	run := runs.runs[0]
	if len(run.Unmeasured) != MaxUnmeasuredListed || run.UnmeasuredCount != MaxUnmeasuredListed+5 {
		t.Fatalf("listed %d counted %d", len(run.Unmeasured), run.UnmeasuredCount)
	}
}

func TestActionable_OnlyMeasuredEvidenceMayEverBeActedOn(t *testing.T) {
	if !Actionable(Finding{Signal: SignalRelaySymmetry}) {
		t.Fatal("a measured signal is actionable")
	}
	if Actionable(Finding{Signal: SignalUnmeasured}) {
		t.Fatal("an unmeasured app is never actionable")
	}
}

func TestAssess_BlindWhenTheLastRunFailedOrWentStaleNeverWhenFreshAndOk(t *testing.T) {
	stale := 15 * time.Minute
	ok := &Run{StartedAt: now.Add(-2 * time.Minute), Outcome: RunOK}
	failed := &Run{StartedAt: now.Add(-2 * time.Minute), Outcome: RunFailed, Stage: StageHistory}
	since := now.Add(-time.Hour)
	for name, c := range map[string]struct {
		state RunState
		want  Health
	}{
		"fresh ok":       {RunState{Latest: ok}, Health{State: HealthOK, LastRun: &ok.StartedAt}},
		"failed":         {RunState{Latest: failed, FailingSince: &since}, Health{State: HealthBlind, Since: &since, Stage: StageHistory, LastRun: &failed.StartedAt}},
		"never ran":      {RunState{}, Health{State: HealthStarting}},
		"stale ok":       {RunState{Latest: &Run{StartedAt: now.Add(-time.Hour), Outcome: RunOK}}, Health{State: HealthBlind}},
		"unmeasured app": {RunState{Latest: &Run{StartedAt: now.Add(-time.Minute), Outcome: RunOK, UnmeasuredCount: 2}}, Health{State: HealthPartial, Unmeasured: 2}},
	} {
		got := Assess(c.state, now, stale)
		if got.State != c.want.State || got.Stage != c.want.Stage || got.Unmeasured != c.want.Unmeasured || (c.want.Since != nil && (got.Since == nil || !got.Since.Equal(*c.want.Since))) {
			t.Errorf("%s: got %+v want %+v", name, got, c.want)
		}
	}
	if got := Assess(RunState{Latest: &Run{StartedAt: now.Add(-time.Hour), Outcome: RunOK}}, now, stale); got.Since == nil || !got.Since.Equal(now.Add(-time.Hour).Add(stale)) {
		t.Errorf("a stale ledger has been blind since the run it should have had: %+v", got)
	}
}
