package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/excalibase/provisioning-poc/internal/workflow/spec"
	"github.com/excalibase/provisioning-poc/internal/workqueue"
)

const (
	// maxRecovered is the most missed runs "all" starts for one schedule.
	maxRecovered = 100
	// onTime is how late a fire may be and still not count as missed.
	onTime      = time.Minute
	recoverAll  = "all"
	logWorkflow = "workflow"
)

// ScheduleStore keeps the live schedules. Replicas need no leader: a fire is one
// execution per schedule and time, and a schedule only moves from the time read.
type ScheduleStore interface {
	// UnsyncedSchedules lists workflows whose current revision is not the one
	// their live schedules came from.
	UnsyncedSchedules(ctx context.Context, limit int) ([]model.ScheduleSource, error)
	// SaveSchedules replaces a workflow's schedules with those of the revision.
	// One whose cron and timezone did not change keeps its next fire time.
	SaveSchedules(ctx context.Context, source model.ScheduleSource, schedules []model.Schedule) error
	DueSchedules(ctx context.Context, now time.Time, limit int) ([]model.Schedule, error)
	// AdvanceSchedule sets the next fire time if it is still the one read.
	AdvanceSchedule(ctx context.Context, read model.Schedule, next time.Time) error
}

func parseSchedule(s model.Schedule) (interface{ Next(time.Time) time.Time }, *time.Location, error) {
	location, err := time.LoadLocation(s.Timezone) // "" is UTC
	if err != nil {
		return nil, nil, fmt.Errorf("timezone %q: %w", s.Timezone, err)
	}
	schedule, err := workqueue.CronParser().Parse(s.Cron)
	if err != nil {
		return nil, nil, fmt.Errorf("cron %q: %w", s.Cron, err)
	}
	return schedule, location, nil
}

// dueFires lists the times to start runs for, oldest first, and the next fire
// after now. s.NextFireAt is due.
func dueFires(s model.Schedule, now time.Time) ([]time.Time, time.Time, error) {
	schedule, location, err := parseSchedule(s)
	if err != nil {
		return nil, time.Time{}, err
	}
	var due []time.Time
	next := s.NextFireAt.In(location)
	for !next.IsZero() && !next.After(now) {
		due = append(due, next)
		if len(due) > maxRecovered {
			due = due[1:]
		}
		next = following(schedule, s.Cron, next)
	}
	switch {
	case len(due) == 0 || s.RecoverMissed == recoverAll:
	case s.RecoverMissed == "none" && now.Sub(due[len(due)-1]) > onTime:
		due = nil
	default:
		due = due[len(due)-1:]
	}
	return due, next, nil
}

// following is the fire after previous. When the clocks go back a time of day
// happens twice: a schedule of set hours fires at the first one only, as cron does.
func following(schedule interface{ Next(time.Time) time.Time }, cron string, previous time.Time) time.Time {
	next := schedule.Next(previous)
	const wall = "2006-01-02 15:04"
	if everyHour := cron == "@hourly" || strings.HasPrefix(fieldOfHours(cron), "*"); !everyHour && next.Format(wall) == previous.Format(wall) {
		return schedule.Next(next)
	}
	return next
}

func fieldOfHours(cron string) string {
	if fields := strings.Fields(cron); len(fields) > 1 {
		return fields[1]
	}
	return ""
}

// syncSchedules makes the live schedules those of each workflow's current revision.
func (e *Engine) syncSchedules(ctx context.Context) error {
	sources, err := e.schedules.UnsyncedSchedules(ctx, sweepLimit)
	if err != nil {
		return err
	}
	var problems []error
	for _, source := range sources {
		problems = append(problems, e.schedules.SaveSchedules(ctx, source, e.schedulesOf(source)))
	}
	return errors.Join(problems...)
}

func (e *Engine) schedulesOf(source model.ScheduleSource) []model.Schedule {
	var def spec.Definition
	if err := json.Unmarshal(source.Compiled, &def); err != nil {
		e.log.Error("workflow: a stored definition cannot be read", logWorkflow, source.WorkflowID, "err", err)
		return nil
	}
	var out []model.Schedule
	for _, t := range def.Triggers {
		if t.Type != spec.TriggerSchedule {
			continue
		}
		s := model.Schedule{ProjectID: source.ProjectID, WorkflowID: source.WorkflowID, TriggerID: t.ID,
			Cron: t.Cron, Timezone: t.Timezone, RecoverMissed: t.RecoverMissed}
		schedule, location, err := parseSchedule(s)
		if err != nil {
			e.log.Error("workflow: a stored schedule cannot be read", logWorkflow, source.WorkflowID, "err", err)
			continue
		}
		s.NextFireAt = schedule.Next(e.now().In(location))
		out = append(out, s)
	}
	return out
}

// fireSchedules starts the runs that are due.
func (e *Engine) fireSchedules(ctx context.Context) error {
	due, err := e.schedules.DueSchedules(ctx, e.now(), sweepLimit)
	if err != nil {
		return err
	}
	var problems []error
	for _, s := range due {
		problems = append(problems, e.fire(ctx, s))
	}
	return errors.Join(problems...)
}

// fire starts one schedule's due runs and moves it on. A fire that fails for the
// platform's reasons leaves the schedule where it is, to be tried again.
func (e *Engine) fire(ctx context.Context, s model.Schedule) error {
	times, next, err := dueFires(s, e.now())
	if err != nil {
		return err
	}
	for _, fireAt := range times {
		if err := e.startScheduled(ctx, s, fireAt); err != nil {
			return err
		}
	}
	return e.schedules.AdvanceSchedule(ctx, s, next)
}

func (e *Engine) startScheduled(ctx context.Context, s model.Schedule, fireAt time.Time) error {
	date := fireAt.Format(time.RFC3339)
	_, _, err := e.Start(ctx, StartRequest{ProjectID: s.ProjectID, WorkflowID: s.WorkflowID, TriggerKind: spec.TriggerSchedule,
		TriggerKey: s.TriggerID, TriggerPayload: map[string]any{"date": date},
		IdempotencyKey: "sched:" + s.TriggerID + ":" + fireAt.UTC().Format(time.RFC3339)})
	var input *spec.InputError
	// Refusals that trying again would not change: this fire is skipped.
	for _, refusal := range []error{ErrDisabled, ErrNotServable, ErrBadRequest, model.ErrConcurrencyLimit, model.ErrNotFound} {
		if errors.Is(err, refusal) {
			e.log.Info("workflow: scheduled run not started", logWorkflow, s.WorkflowID, "at", date, "why", err)
			return nil
		}
	}
	if errors.As(err, &input) {
		e.log.Warn("workflow: scheduled run not started", logWorkflow, s.WorkflowID, "why", err)
		return nil
	}
	return err
}

// scheduleProblems refuses a schedule on a workflow that cannot run without
// somebody giving a value.
func scheduleProblems(def *spec.Definition) spec.Problems {
	needed := slices.ContainsFunc(def.Inputs, func(in spec.Input) bool { return in.Required && in.Default == nil })
	var out spec.Problems
	for i, t := range def.Triggers {
		if t.Type == spec.TriggerSchedule && needed {
			out = append(out, spec.Problem{Path: fmt.Sprintf("triggers[%d]", i),
				Message: "a schedule cannot give inputs: give every required input a default"})
		}
	}
	return out
}
