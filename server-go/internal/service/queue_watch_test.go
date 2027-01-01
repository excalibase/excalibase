package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

type fakeQueueTable struct {
	troubles []storage.QueueTrouble
	err      error
	ended    int
}

func (f *fakeQueueTable) EndTakenBack(context.Context) error { f.ended++; return nil }
func (f *fakeQueueTable) QueueTroubles(context.Context, time.Duration) ([]storage.QueueTrouble, error) {
	return f.troubles, f.err
}

type toldStaff struct{ raised, resolved []string }

func (s *toldStaff) Notify(_ context.Context, change AlertChange) {
	if change.Raised != nil {
		s.raised = append(s.raised, change.Raised.Metric)
	}
	if change.Resolved != nil {
		s.resolved = append(s.resolved, change.Resolved.Metric)
	}
}

type leads bool

func (l leads) IsLeader(context.Context) (bool, error) { return bool(l), nil }
func (l leads) Close(context.Context) error            { return nil }

func watched(t *testing.T) (*QueueWatch, *fakeQueueTable, *toldStaff, *error, *bool) {
	table, staff, notKnown, older := &fakeQueueTable{}, &toldStaff{}, new(error), new(bool)
	return &QueueWatch{Table: table, Alerts: NewAlertingService(t.TempDir()), Notifier: staff, Leader: leads(true),
		Older: func(context.Context) (bool, error) { return *older, *notKnown }}, table, staff, notKnown, older
}

// A machine is away for a day: staff read it once, not every minute; and once more when it is over. A second server that takes
// over the watch, or one that starts again, does not tell it again. A second project is told for itself.
func TestStaffAreToldOnceAndWhenItIsOver(t *testing.T) {
	w, table, staff, _, _ := watched(t)
	pass := func(times int) {
		t.Helper()
		for range times {
			if err := w.pass(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	table.troubles = []storage.QueueTrouble{{ProjectID: "p1", What: "stuck"}}
	pass(1440)
	w = &QueueWatch{Table: table, Alerts: w.Alerts, Notifier: staff, Leader: leads(true), Older: w.Older}
	table.troubles = append(table.troubles, storage.QueueTrouble{ProjectID: "p2", What: "stuck"}, storage.QueueTrouble{ProjectID: "p2", What: "taken_back"})
	pass(3)
	if want := []string{"queue.stuck:p1", "queue.stuck:p2", "queue.taken_back:p2"}; !slices.Equal(staff.raised, want) {
		t.Errorf("told %v, want %v", staff.raised, want)
	}
	table.troubles = table.troubles[1:2]
	pass(2)
	if want := []string{"queue.stuck:p1", "queue.taken_back:p2"}; !slices.Equal(slices.Sorted(slices.Values(staff.resolved)), want) {
		t.Errorf("over: %v, want %v", staff.resolved, want)
	}
	for what, text := range queueTroubleTexts {
		if strings.Count(text, "%s") != 1 {
			t.Errorf("%s names no project", what)
		}
	}
}

// Our database is older: told in the first pass. A cluster that does not answer says neither yes nor no, and hides no other
// trouble; a table that cannot be read closes no alert.
func TestStaffAreToldAtOnceThatTheDatabaseIsOlder(t *testing.T) {
	w, table, staff, notKnown, older := watched(t)
	*older = true
	table.troubles = []storage.QueueTrouble{{ProjectID: "p1", What: "deaths"}}
	if err := w.pass(t.Context()); err != nil || !slices.Equal(staff.raised, []string{"queue.older", "queue.deaths:p1"}) {
		t.Fatalf("told %v, %v", staff.raised, err)
	}
	*older, *notKnown = false, errors.New("the cluster does not answer")
	table.troubles = append(table.troubles, storage.QueueTrouble{ProjectID: "p2", What: "stuck"})
	if err := w.pass(t.Context()); err == nil || len(staff.raised) != 3 || len(staff.resolved) != 0 {
		t.Errorf("not known: told %v, over %v, %v", staff.raised, staff.resolved, err)
	}
	*notKnown, table.err = nil, errors.New("no database")
	table.troubles = nil
	*older = true
	if err := w.pass(t.Context()); err == nil || len(staff.resolved) != 0 {
		t.Errorf("a table that cannot be read: over %v, %v", staff.resolved, err)
	}
	table.err, *older = nil, false
	if err := w.pass(t.Context()); err != nil || len(staff.resolved) != 3 {
		t.Errorf("all well: over %v, %v", staff.resolved, err)
	}
}

func TestOnlyOneServerWatchesTheQueue(t *testing.T) {
	w, table, staff, _, older := watched(t)
	*older, w.Leader = true, leads(false)
	if err := w.pass(t.Context()); err != nil || table.ended != 0 || len(staff.raised) != 0 {
		t.Errorf("a server that does not lead: %d, %v, %v", table.ended, staff.raised, err)
	}
}

// The note cannot be read, or does not even answer: every delete and restore is refused and no job begins. Staff hear of it after
// five minutes, once, also from a watch that has just taken over, and once more when it is over. A short outage tells nobody.
func TestStaffHearThatTheNoteCannotBeRead(t *testing.T) {
	for name, silent := range map[string]bool{"refused": false, "hangs": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, _, staff, notKnown, _ := watched(t)
				fails := true
				w.Older = func(ctx context.Context) (bool, error) {
					if !fails {
						return false, nil
					}
					if silent {
						<-ctx.Done()
						return false, ctx.Err()
					}
					return false, *notKnown
				}
				*notKnown = errors.New("configmaps is forbidden")
				w.Notifier = onlyInTime{staff}
				passes := func(n int) {
					for range n {
						_ = w.pass(t.Context())
					}
				}
				passes(4)
				fails = false
				passes(1)
				fails = true
				passes(4)
				if len(staff.raised) != 0 {
					t.Errorf("a short outage: told %v", staff.raised)
				}
				passes(60)
				w = &QueueWatch{Table: w.Table, Alerts: w.Alerts, Notifier: w.Notifier, Leader: w.Leader, Older: w.Older}
				passes(60)
				if !slices.Equal(staff.raised, []string{"queue.note"}) || len(staff.resolved) != 0 {
					t.Errorf("told %v, over %v", staff.raised, staff.resolved)
				}
				fails = false
				passes(3)
				if !slices.Equal(staff.resolved, []string{"queue.note"}) {
					t.Errorf("over %v", staff.resolved)
				}
			})
		})
	}
}

// onlyInTime sends nothing once the pass has no time left, as a mail server does.
type onlyInTime struct{ to *toldStaff }

func (o onlyInTime) Notify(ctx context.Context, change AlertChange) {
	if ctx.Err() == nil {
		o.to.Notify(ctx, change)
	}
}
