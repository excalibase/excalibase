package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// removalReplay is one removal that fails every time after try minutes, swept every 15 minutes; one tick is kept while
// a pass runs, as time.Ticker does.
type removalReplay struct {
	t                *testing.T
	r                *openDeletionRig
	row              *domain.DatabaseInstance
	base, due        time.Time
	try, started     float64
	running, pending bool
}

func (p *removalReplay) at(m float64) time.Time {
	return p.base.Add(time.Duration(m * float64(time.Minute)))
}

// step is half a minute of the sweeps, the i-th one.
func (p *removalReplay) step(i int) {
	m := float64(i) / 2
	if p.running && m-p.started >= p.try {
		if err := storage.ApplyDeletionFailure(p.row, domain.StatusDeleting, "DELETE_DATABASE_RESOURCES", "not gone"); err != nil {
			p.t.Fatal(err)
		}
		p.row.UpdatedAt = &domain.FlexTime{Time: p.at(m)}
		p.running = false
	}
	p.pending = p.pending || i%30 == 0
	if p.pending && !p.running {
		if _, err := storage.ApplyBeginDeletion(p.row, nil); err != nil {
			p.t.Fatal(err)
		}
		p.row.DeletionDueAt = &p.due
		p.row.UpdatedAt = &domain.FlexTime{Time: p.at(m)}
		p.running, p.started, p.pending = true, m, false
	}
}

// look is the look at all open deletions, and says whether staff have been told by now.
func (p *removalReplay) look(m float64) bool {
	p.r.svc.SetDeletionClock(func() time.Time { return p.at(m) })
	p.r.svc.alertOpenDeletions(context.Background(), []*domain.DatabaseInstance{p.row})
	return p.r.mails.raised > 0
}

// firstAlarm is the minute in which staff are told, with a look every 5 minutes from phase; -1 is never.
func firstAlarm(t *testing.T, try, phase float64, hours int) float64 {
	t.Helper()
	r := newOpenDeletionRig(t)
	p := &removalReplay{t: t, r: r, row: r.row(t), base: time.Now().Add(-1000 * time.Hour), try: try}
	p.due = p.at(0)
	p.row.Status, p.row.DeletionDueAt = string(domain.StatusPendingDeletion), &p.due
	for i := range hours * 120 {
		p.step(i)
		m := float64(i) / 2
		if k := m - phase; k >= 0 && int(k*2)%10 == 0 && p.look(m) {
			return m
		}
	}
	return -1
}

func TestStaffHearOfAnOpenRemovalHoweverLongEachTryTakes(t *testing.T) {
	never := 0
	for _, try := range []float64{2, 5, 9, 10, 11, 12, 14, 15, 16, 20, 30, 45, 59, 61} {
		line := fmt.Sprintf("try %4.0f min:", try)
		for _, phase := range []float64{0.5, 1.5, 2.5, 3.5, 4.5} {
			got := firstAlarm(t, try, phase, 48)
			line += fmt.Sprintf(" %6.1f", got)
			if got < 0 || got > 90 {
				never++
			}
		}
		t.Log(line)
	}
	if never > 0 {
		t.Errorf("%d cases have no alarm within 90 minutes (-1: none in 48 hours)", never)
	}
}

// slowStart is a stopped database that never serves again: it takes all the time it is given.
type slowStart struct {
	r   *openDeletionRig
	t   *testing.T
	try int
}

func (s *slowStart) StartForBackup(ctx context.Context, _ *domain.DatabaseInstance) error {
	s.try++
	end, _ := ctx.Deadline()
	given := time.Until(end).Round(time.Second)
	row := s.r.row(s.t)
	due := row.UpdatedAt.Add(-2 * time.Hour)
	row.DeletionDueAt = &due
	for m := 0; m < int((given + 2*time.Minute).Minutes()); m++ { // the uninstall that follows waits 2 minutes, same row
		now := row.UpdatedAt.Add(time.Duration(m) * time.Minute)
		s.r.svc.SetDeletionClock(func() time.Time { return now })
		s.r.svc.alertOpenDeletions(ctx, []*domain.DatabaseInstance{row})
	}
	s.r.svc.SetDeletionClock(time.Now)
	s.t.Logf("try %d: start may take %s; row: step %q, counted %d; alarms so far %d", s.try, given, row.DeletionStep, row.PauseAttempts, s.r.mails.raised)
	return context.DeadlineExceeded
}

func TestStaffHearOfARemovalWhoseDatabaseNeverStartsForItsLastBackup(t *testing.T) {
	r := newOpenDeletionRig(t)
	held := newHeldFixture(t, true)
	named := r.row(t)
	named.DatabaseName = "appdb"
	if err := r.store.Update(named); err != nil {
		t.Fatal(err)
	}
	r.svc.SetHeldBackupWriter(held.writer)
	start := &slowStart{r: r, t: t}
	r.svc.SetHeldBackupStarter(start)
	due := time.Now().Add(-time.Minute)
	named.Status, named.DeletionDueAt = string(domain.StatusPendingDeletion), &due
	if err := r.store.Update(named); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		r.svc.RunDueDeletions(context.Background())
	}
	if start.try != 5 || r.mails.raised != 1 {
		t.Fatalf("%d tries, staff told %d times", start.try, r.mails.raised)
	}
}

// appThatStays is an app whose pods do not go.
type appThatStays struct{}

func (appThatStays) StopProjectWorkloads(context.Context, string) error {
	return errors.New("pause app a1: pods not gone in time")
}
func (appThatStays) RestartFunctionRuntime(context.Context, string) error { return nil }

func TestStaffHearOfAStoppedProjectWhoseDeletionCannotBeScheduled(t *testing.T) {
	r := newOpenDeletionRig(t)
	r.svc.workloads = appThatStays{}
	row := r.row(t)
	at := time.Now()
	row.Status, row.CurrentStage, row.PauseReason, row.DeletionScheduledAt = string(domain.StatusPaused), domain.StatusPaused, PauseReasonDeletion, &at
	if err := r.store.Update(row); err != nil {
		t.Fatal(err)
	}
	r.start = at
	for after := 15 * time.Minute; after <= 48*time.Hour; after += 15 * time.Minute {
		r.at(after)
	}
	t.Logf("after 48 h: %s, staff told %d times, open %v", r.row(t).Status, r.mails.raised, openPlatformAlerts(t, r.alerts))
	if r.mails.raised != 1 {
		t.Fatal("want one alarm")
	}
}
