package scheduler

import (
	"database/sql"
	"testing"
	"time"
)

// The next run is counted from the last queued one, so a late sweep does not push every later run back,
// and from now once runs have been missed, so a runner that was down does not queue them all at once.
func TestTheNextRunIsCountedFromTheLastOne(t *testing.T) {
	cr := NewCronRunner(CronRunnerConfig{})
	due := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	everyMinute := []byte(`{"kind":"interval","minutes":1}`)
	for name, tc := range map[string]struct {
		last sql.NullTime
		now  time.Time
		want time.Time
	}{
		"never queued":        {sql.NullTime{}, due, due.Add(time.Minute)},
		"a late sweep":        {sql.NullTime{Time: due, Valid: true}, due.Add(1500 * time.Millisecond), due.Add(time.Minute)},
		"an early sweep":      {sql.NullTime{Time: due, Valid: true}, due.Add(-time.Second), due.Add(time.Minute)},
		"a whole beat missed": {sql.NullTime{Time: due, Valid: true}, due.Add(5 * time.Minute), due.Add(6 * time.Minute)},
	} {
		got, ok := cr.nextEnqueue("proj_a", "beat", everyMinute, cr.countFrom(tc.last, tc.now), tc.last)
		if !ok || !got.Equal(tc.want) {
			t.Errorf("%s: next run %v (%v), want %v", name, got, ok, tc.want)
		}
	}
}

// After a gap a calendar job runs on its own minute: the minimum keeps two runs apart, not a run and "now".
func TestACalendarJobReturnsToItsMinuteAfterAGap(t *testing.T) {
	cr := NewCronRunner(CronRunnerConfig{})
	now := time.Date(2026, 1, 1, 12, 5, 30, 0, time.UTC)
	want := time.Date(2026, 1, 1, 12, 6, 0, 0, time.UTC)
	for name, last := range map[string]sql.NullTime{
		"never queued": {},
		"after a gap":  {Time: now.Add(-time.Hour), Valid: true},
	} {
		got, ok := cr.nextEnqueue("proj_a", "beat", []byte(`{"kind":"cron","expression":"* * * * *"}`), cr.countFrom(last, now), last)
		if !ok || !got.Equal(want) {
			t.Errorf("%s: next run %v (%v), want %v", name, got, ok, want)
		}
	}
}
