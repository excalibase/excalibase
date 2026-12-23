package scheduler

import (
	"testing"
	"time"
)

func TestDescriptorSchedulesRunOnTheRunner(t *testing.T) {
	r := NewCronRunner(CronRunnerConfig{})
	now := time.Date(2026, 1, 1, 10, 30, 0, 0, time.UTC)
	cases := map[string]time.Time{
		"@hourly":  time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC),
		"@daily":   time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
		"@weekly":  time.Date(2026, 1, 4, 0, 0, 0, 0, time.UTC),
		"@monthly": time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
	}
	for expr, want := range cases {
		var s struct {
			Kind       string `json:"kind"`
			Expression string `json:"expression,omitempty"`
			Hours      int    `json:"hours,omitempty"`
			Minutes    int    `json:"minutes,omitempty"`
			Seconds    int    `json:"seconds,omitempty"`
			HourUTC    int    `json:"hourUTC,omitempty"`
			MinuteUTC  int    `json:"minuteUTC,omitempty"`
		}
		s.Kind, s.Expression = "cron", expr
		got, ok := nextDueAt(s, now, r.parser)
		if !ok || !got.Equal(want) {
			t.Errorf("%s: next = %v (%v), want %v", expr, got, ok, want)
		}
	}
}
