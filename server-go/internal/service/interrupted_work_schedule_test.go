package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// cutClaimer hands out leases that a later outage ends; a claim after it is alive.
type cutClaimer struct{ outages int }

func (c *cutClaimer) Claim(ctx context.Context, _ string, _ ProjectOperation) (func(), bool, error) {
	mine := c.outages
	noteLease(ctx, func(context.Context) bool { return c.outages == mine })
	return func() {}, true, nil
}

// stopThatHangs is a stop of the apps in which our database went away once, and meanwhile happened.
type stopThatHangs struct {
	at, n     int
	meanwhile func()
}

func (s *stopThatHangs) StopProjectWorkloads(context.Context, string) error {
	if s.n++; s.n == s.at {
		s.meanwhile()
	}
	return nil
}
func (s *stopThatHangs) RestartFunctionRuntime(context.Context, string) error { return nil }

// pausedFor makes the project PAUSED for that reason, with a deletion asked for at that time or none.
func (l *goesOnLab) pausedFor(t *testing.T, reason string, asked *time.Time) {
	t.Helper()
	inst := l.row(t)
	inst.Status, inst.PauseReason, inst.DeletionScheduledAt = string(domain.StatusPaused), reason, asked
	if err := l.store.Update(inst); err != nil {
		t.Fatal(err)
	}
}

// A second server scheduled the deletion while the first one hung; its owner took it back, resumed the project and
// paused it again. The first one must not schedule it once more.
func TestARunWithoutItsLeaseSchedulesNoDeletion(t *testing.T) {
	for name, c := range map[string]struct {
		recorded bool
		at       int
		run      func(*goesOnLab) error
	}{
		"the pass, in the last stop": {true, 1, func(l *goesOnLab) error { return l.svc.scheduleRecordedDeletion(context.Background(), graceProject) }},
		"the click, in the stop of apps": {false, 1, func(l *goesOnLab) error {
			_, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
			return err
		}},
		"the click, in the last stop": {false, 2, func(l *goesOnLab) error {
			_, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			l, claims := newGoesOnLab(t), &cutClaimer{}
			l.svc.SetOperationClaimer(claims)
			l.pauses.claimer = claims
			owners := func() { l.pausedFor(t, domain.PauseReasonManual, nil) }
			owners()
			if c.recorded {
				at := time.Now()
				l.pausedFor(t, PauseReasonDeletion, &at)
			}
			l.svc.SetProjectWorkloadStopper(&stopThatHangs{at: c.at, meanwhile: func() { claims.outages++; owners() }})
			err := c.run(l)
			if got := l.row(t); got.Status != string(domain.StatusPaused) || got.DeletionDueAt != nil {
				t.Fatalf("err %v; its owner took it back, it reads %s, due %v", err, got.Status, got.DeletionDueAt)
			}
		})
	}
}
