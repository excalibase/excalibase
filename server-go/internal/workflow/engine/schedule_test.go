package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
)

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func times(list []time.Time) string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = v.UTC().Format("01-02T15:04")
	}
	return strings.Join(out, " ")
}

// A daily schedule runs once on the day the clocks go back, and not at all on a
// day that has no such time, like the function scheduler.
func TestDueFires_AcrossClockChanges(t *testing.T) {
	for name, c := range map[string]struct{ cron, zone, from, now, want string }{
		"no summer time": {"30 2 * * *", "Asia/Ho_Chi_Minh", "2027-03-26T19:30:00Z", "2027-03-28T20:00:00Z", "03-26T19:30 03-27T19:30 03-28T19:30"},
		// 02:30 does not exist in Berlin on 28 March.
		"spring forward": {"30 2 * * *", "Europe/Berlin", "2027-03-27T01:30:00Z", "2027-03-30T00:00:00Z", "03-27T01:30 03-29T00:30"},
		// 02:30 happens twice in Berlin on 25 October; one run.
		"fall back":       {"30 2 * * *", "Europe/Berlin", "2026-10-24T00:30:00Z", "2026-10-26T02:00:00Z", "10-24T00:30 10-25T00:30 10-26T01:30"},
		"New York spring": {"0 9 * * *", "America/New_York", "2027-03-13T14:00:00Z", "2027-03-15T14:00:00Z", "03-13T14:00 03-14T13:00 03-15T13:00"},
		// Every hour means every hour, the repeated one too.
		"hourly fall back": {"30 * * * *", "Europe/Berlin", "2026-10-25T00:30:00Z", "2026-10-25T02:30:00Z", "10-25T00:30 10-25T01:30 10-25T02:30"},
		"UTC by default":   {"@hourly", "", "2026-12-23T01:00:00Z", "2026-12-23T03:00:00Z", "12-23T01:00 12-23T02:00 12-23T03:00"},
	} {
		s := model.Schedule{Cron: c.cron, Timezone: c.zone, RecoverMissed: "all", NextFireAt: at(t, c.from)}
		got, next, err := dueFires(s, at(t, c.now))
		if err != nil || times(got) != c.want || !next.After(at(t, c.now)) {
			t.Errorf("%s: %s next %v (%v)", name, times(got), next, err)
		}
	}
}

func TestDueFires_MissedRuns(t *testing.T) {
	from, now := "2026-12-23T00:00:00Z", "2026-12-23T05:30:00Z"
	for policy, want := range map[string]string{
		"last": "12-23T05:00", "none": "", "all": "12-23T00:00 12-23T01:00 12-23T02:00 12-23T03:00 12-23T04:00 12-23T05:00",
	} {
		got, next, err := dueFires(model.Schedule{Cron: "@hourly", RecoverMissed: policy, NextFireAt: at(t, from)}, at(t, now))
		if err != nil || times(got) != want || times([]time.Time{next}) != "12-23T06:00" {
			t.Errorf("%s: %q next %v %v", policy, times(got), next, err)
		}
	}
	// A run that is only a tick late is not a missed one.
	got, _, _ := dueFires(model.Schedule{Cron: "@hourly", RecoverMissed: "none", NextFireAt: at(t, from)}, at(t, "2026-12-23T00:00:20Z"))
	if times(got) != "12-23T00:00" {
		t.Errorf("late by a tick: %q", times(got))
	}
	// A month of a minute schedule keeps the newest.
	got, _, _ = dueFires(model.Schedule{Cron: "* * * * *", RecoverMissed: "all", NextFireAt: at(t, "2026-11-23T00:00:00Z")}, at(t, now))
	if len(got) != maxRecovered || times(got[len(got)-1:]) != "12-23T05:30" {
		t.Errorf("%d runs, last %s", len(got), times(got[len(got)-1:]))
	}
}

type scheduleStore struct {
	sources []model.ScheduleSource
	rows    []model.Schedule
	synced  map[string]int
}

func (s *scheduleStore) UnsyncedSchedules(context.Context, int) ([]model.ScheduleSource, error) {
	var out []model.ScheduleSource
	for _, src := range s.sources {
		if s.synced[src.WorkflowID] != src.Revision {
			out = append(out, src)
		}
	}
	return out, nil
}

func (s *scheduleStore) SaveSchedules(_ context.Context, src model.ScheduleSource, list []model.Schedule) error {
	s.synced[src.WorkflowID], s.rows = src.Revision, slices.Clone(list)
	return nil
}

func (s *scheduleStore) DueSchedules(_ context.Context, now time.Time, _ int) ([]model.Schedule, error) {
	var out []model.Schedule
	for _, row := range s.rows {
		if !row.NextFireAt.After(now) {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *scheduleStore) AdvanceSchedule(_ context.Context, row model.Schedule, next time.Time) error {
	for i := range s.rows {
		if s.rows[i].TriggerID == row.TriggerID && s.rows[i].NextFireAt.Equal(row.NextFireAt) {
			s.rows[i].NextFireAt = next
		}
	}
	return nil
}

const hourly = "  - {id: a, type: log, message: \"{{ trigger.date }} {{ trigger.type }}\"}\n"

func scheduleRig(t *testing.T, extra ...string) (*rig, *scheduleStore) {
	t.Helper()
	r := newRig(t, flow(hourly, append([]string{"triggers:\n  - {id: tick, type: schedule, cron: \"@hourly\", timezone: Asia/Ho_Chi_Minh}\n"}, extra...)...))
	s := &scheduleStore{synced: map[string]int{}, sources: []model.ScheduleSource{{ProjectID: project, WorkflowID: workflow,
		Revision: 1, Compiled: r.store.revisions[revKey(workflow, 1)].Compiled}}}
	r.engine.schedules = s
	return r, s
}

func (r *rig) runs() []*model.Execution {
	var out []*model.Execution
	for _, e := range r.store.execs {
		out = append(out, e)
	}
	return out
}

func TestSchedules_FireOnceAtTheirTime(t *testing.T) {
	r, s := scheduleRig(t)
	r.settle() // read from the saved revision; the first fire is an hour away
	if len(s.rows) != 1 || len(r.runs()) != 0 || times([]time.Time{s.rows[0].NextFireAt}) != "12-23T11:00" {
		t.Fatalf("%+v %d", s.rows, len(r.runs()))
	}
	r.clock.advance(time.Hour)
	before := s.rows[0]
	r.settle()
	// Another replica that read the same row before it moved on.
	s.rows[0] = before
	r.settle()
	runs := r.runs()
	if len(runs) != 1 || runs[0].TriggerKind != "schedule" || runs[0].TriggerKey != "tick" {
		t.Fatalf("%d runs: %+v", len(runs), runs)
	}
	var payload map[string]string
	if err := json.Unmarshal(runs[0].TriggerPayload, &payload); err != nil || payload["date"] != "2026-12-23T18:00:00+07:00" {
		t.Errorf("%v %v", payload, err)
	}
	if runs[0].State != model.ExecutionSuccess {
		t.Errorf("%s", runs[0].State)
	}
}

func TestSchedules_ARefusedFireIsSkippedAndAFailedOneTriedAgain(t *testing.T) {
	r, s := scheduleRig(t)
	r.settle()
	due := s.rows[0].NextFireAt
	r.clock.advance(time.Hour)
	r.gate.err = errors.New("db down")
	r.engine.Tick(context.Background())
	if !s.rows[0].NextFireAt.Equal(due) || len(r.runs()) != 0 {
		t.Fatal("a fire was lost while the platform could not tell")
	}
	r.gate.err, r.gate.running = nil, false
	r.engine.Tick(context.Background())
	if s.rows[0].NextFireAt.Equal(due) || len(r.runs()) != 0 {
		t.Fatal("a suspended project's fire should be skipped")
	}
}

func TestSchedules_ADisabledWorkflowDoesNotCatchUp(t *testing.T) {
	r, s := scheduleRig(t)
	r.settle()
	wf := r.store.workflows[workflow]
	wf.Enabled = false
	r.store.workflows[workflow] = wf
	r.clock.advance(5 * time.Hour)
	r.settle()
	wf.Enabled = true
	r.store.workflows[workflow] = wf
	r.settle()
	if len(r.runs()) != 0 || !s.rows[0].NextFireAt.After(r.clock.now()) {
		t.Fatalf("%d runs, next %v", len(r.runs()), s.rows[0].NextFireAt)
	}
}

func TestValidate_AScheduleNeedsNoRequiredInput(t *testing.T) {
	src := flow(hourly, "inputs:\n  - {id: n, type: INT, required: true}\ntriggers:\n  - {id: tick, type: schedule, cron: \"@daily\"}\n")
	if _, err := Validate([]byte(src)); err == nil || !strings.Contains(err.Error(), "schedule") {
		t.Fatal(err)
	}
}
