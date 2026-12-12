package domain

import (
	"testing"
	"time"
)

func utc(day, hour, minute int) time.Time {
	// 2026-11-29 is a Sunday.
	return time.Date(2026, 11, day, hour, minute, 0, 0, time.UTC)
}

func TestMaintenanceSlot_OpenInsideWindowOnly(t *testing.T) {
	slot, err := ParseMaintenanceSlot("sunday 02:00", 120)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		now  time.Time
		open bool
	}{
		{"before the window", utc(29, 1, 59), false},
		{"first minute", utc(29, 2, 0), true},
		{"last minute", utc(29, 3, 59), true},
		{"window ended", utc(29, 4, 0), false},
		{"another day", utc(30, 2, 30), false},
	}
	for _, c := range cases {
		if _, open := slot.Occurrence(c.now); open != c.open {
			t.Errorf("%s: open = %v, want %v", c.name, open, c.open)
		}
	}
}

func TestMaintenanceSlot_OccurrenceStartIsStableAcrossTheWindow(t *testing.T) {
	slot, _ := ParseMaintenanceSlot("sunday 02:00", 120)
	early, _ := slot.Occurrence(utc(29, 2, 5))
	late, _ := slot.Occurrence(utc(29, 3, 55))
	if !early.Equal(late) || !early.Equal(utc(29, 2, 0)) {
		t.Fatalf("occurrence start = %v and %v, want both %v", early, late, utc(29, 2, 0))
	}
}

func TestMaintenanceSlot_WindowCrossingMidnightAndWeekEnd(t *testing.T) {
	slot, _ := ParseMaintenanceSlot("saturday 23:00", 180)
	start, open := slot.Occurrence(utc(29, 1, 0)) // Sunday 01:00, two hours in
	if !open || !start.Equal(utc(28, 23, 0)) {
		t.Fatalf("Sunday 01:00 = %v open=%v, want open from Saturday 23:00", start, open)
	}
	if _, open := slot.Occurrence(utc(29, 2, 0)); open {
		t.Fatal("the window should have ended at 02:00")
	}
}

func TestMaintenanceSlot_DefaultWhenNothingIsSet(t *testing.T) {
	slot, err := ParseMaintenanceSlot("", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, open := slot.Occurrence(utc(29, 2, 30)); !open {
		t.Fatal("default window should be open Sunday 02:30 UTC")
	}
	if _, open := slot.Occurrence(utc(29, 5, 0)); open {
		t.Fatal("default window should be shut Sunday 05:00 UTC")
	}
}

func TestParseMaintenanceSlot_RefusesBadInput(t *testing.T) {
	for _, window := range []string{"sunday", "funday 02:00", "sunday 25:00", "sunday 02:61"} {
		if _, err := ParseMaintenanceSlot(window, 60); err == nil {
			t.Errorf("window %q accepted", window)
		}
	}
	if _, err := ParseMaintenanceSlot("sunday 02:00", 0); err == nil {
		t.Error("a window with no duration accepted")
	}
}

func TestMaintenanceSlot_NextStartIsTheNextOpening(t *testing.T) {
	slot, _ := ParseMaintenanceSlot("sunday 02:00", 120)
	cases := map[string]struct{ now, want time.Time }{
		"before this week's window":        {utc(27, 12, 0), utc(29, 2, 0)},
		"inside the window, run still due": {utc(29, 2, 10), utc(29, 2, 0)},
		"at its start":                     {utc(29, 2, 0), utc(29, 2, 0)},
		"open but too little left":         {utc(29, 3, 30), utc(29+7, 2, 0)},
		"just enough left":                 {utc(29, 3, 15), utc(29, 2, 0)},
		"after the window":                 {utc(29, 5, 0), utc(29+7, 2, 0)},
		"a local zone is read in UTC":      {utc(29, 1, 0).In(time.FixedZone("x", 7*3600)), utc(29, 2, 0)},
	}
	for name, tc := range cases {
		if got := slot.NextStart(tc.now, 45*time.Minute); !got.Equal(tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

func TestUpdatesRunOnlyOnActiveKubernetesPostgres(t *testing.T) {
	optedOut := false
	cases := map[string]struct {
		change func(*DatabaseInstance)
		want   bool
	}{
		"active postgres, no mode":  {func(*DatabaseInstance) {}, true},
		"kubernetes mode":           {func(i *DatabaseInstance) { i.DeploymentMode = ModeK8s }, true},
		"opted out":                 {func(i *DatabaseInstance) { i.AutoMinorVersionUpgrade = &optedOut }, false},
		"single host":               {func(i *DatabaseInstance) { i.DeploymentMode = "docker" }, false},
		"mysql":                     {func(i *DatabaseInstance) { i.DBType = MySQL }, false},
		"documentdb":                {func(i *DatabaseInstance) { i.DocumentDB = true }, false},
		"no database":               {func(i *DatabaseInstance) { i.NoDatabase = true }, false},
		"paused":                    {func(i *DatabaseInstance) { i.Status = "PAUSED" }, false},
		"no postgres version known": {func(i *DatabaseInstance) { i.PostgresVersion = "" }, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			inst := &DatabaseInstance{DBType: PostgreSQL, Status: string(StatusActive), PostgresVersion: "17"}
			tc.change(inst)
			if got := UpdatesRun(inst); got != tc.want {
				t.Errorf("UpdatesRun = %v, want %v", got, tc.want)
			}
		})
	}
}
