package postgres

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// sampled is one sample of a database "db" and an app beside it, as billableServices hands it over.
func sampled(status string, slept bool, appCPU int64) []planbudget.ServiceUse {
	size := planbudget.Size{CPUMilli: 500, MemoryBytes: 1 << 30, DiskBytes: 5 << 30, Services: 1}
	if status == "PAUSED" {
		size.CPUMilli, size.MemoryBytes = 0, 0
	}
	list := []planbudget.ServiceUse{
		{Kind: planbudget.KindDatabase, ProjectID: "db", Status: status, Size: size},
		{Kind: planbudget.KindApp, ProjectID: "db", Size: planbudget.Size{CPUMilli: appCPU}},
	}
	return stopBill(deferCompute(list, map[string]bool{"db": slept}))
}

type sampleAt struct {
	status string
	at     time.Duration
	appCPU int64
}

// play joins the samples of one slot as the row does, through JSON, and settles it once with the database running or not.
func play(t *testing.T, slept, runningAfter bool, samples ...sampleAt) int64 {
	t.Helper()
	var row []planbudget.ServiceUse
	last := slotStart
	for _, s := range samples {
		raw, err := json.Marshal(joinSamples(row, sampled(s.status, slept, s.appCPU), slotAt{slotStart, at(s.at), last}))
		if err != nil {
			t.Fatal(err)
		}
		row, last = nil, at(s.at)
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
	}
	running := map[string]bool{"db": runningAfter}
	settled, owed := settleServices(row, nil, false, running, slotStart, slotEnd)
	settled, again := settleServices(settled, nil, false, running, slotStart, slotEnd)
	if again.CPUMilli > max(owed.CPUMilli, databaseOf(settled, "db").Size.CPUMilli) {
		t.Errorf("settled twice the slot owes %d CPU, once %d", again.CPUMilli, owed.CPUMilli)
	}
	return databaseOf(settled, "db").Size.CPUMilli
}

func TestNoLaterSampleTakesAwayWhatASlotOwes(t *testing.T) {
	runs := func(at time.Duration) sampleAt { return sampleAt{"ACTIVE", at, 0} }
	pausing := func(at time.Duration) sampleAt { return sampleAt{"PAUSING", at, 0} }
	paused := func(at time.Duration) sampleAt { return sampleAt{"PAUSED", at, 0} }
	resuming := func(at time.Duration) sampleAt { return sampleAt{"RESUMING", at, 0} }
	for _, c := range []struct {
		name         string
		slept, after bool
		samples      []sampleAt
		want         int64
	}{
		{"slept, pause stays: up to the click", true, false, []sampleAt{runs(0), pausing(3 * time.Minute), paused(4 * time.Minute)}, 300},
		{"slept, pause taken back: up to the stop", true, true, []sampleAt{runs(0), pausing(3 * time.Minute), paused(4 * time.Minute), resuming(4 * time.Minute)}, 400},
		{"slept, pause still under way", true, false, []sampleAt{runs(0), pausing(3 * time.Minute)}, 300},
		{"slept, pause given up", true, true, []sampleAt{runs(0), pausing(3 * time.Minute)}, 500},
		{"slept, a second click does not move the first", true, false, []sampleAt{runs(0), pausing(time.Minute), pausing(4 * time.Minute)}, 100},
		{"slept, stopped is the first moment", true, true, []sampleAt{runs(0), pausing(time.Minute), paused(2 * time.Minute), paused(4 * time.Minute)}, 200},
		{"slept, runs again in the slot", true, true, []sampleAt{runs(0), pausing(time.Minute), paused(2 * time.Minute), runs(3 * time.Minute)}, 500},
		{"slept, the sample at the click was missed", true, false, []sampleAt{runs(0), paused(2 * time.Minute)}, 200},
		{"always on, ran in the slot", false, false, []sampleAt{runs(0), pausing(time.Minute), paused(2 * time.Minute)}, 500},
		{"always on, only pauses in the slot", false, false, []sampleAt{pausing(0), pausing(2 * time.Minute)}, 0},
		{"always on, only pauses, then given up", false, true, []sampleAt{pausing(0), pausing(2 * time.Minute)}, 500},
		{"always on, only pauses, stops, taken back", false, true, []sampleAt{pausing(0), paused(2 * time.Minute)}, 200},
		{"paused all along", false, false, []sampleAt{paused(0), paused(time.Minute)}, 0},
		{"resuming all along", true, true, []sampleAt{resuming(0), resuming(time.Minute)}, 0},
		{"slept, a larger app leaves before it runs", true, true, []sampleAt{{"PAUSED", 0, 2000}, runs(time.Minute)}, 500},
		{"slept, back and paused again: what it ran", true, false, []sampleAt{paused(0), resuming(2 * time.Minute), runs(2 * time.Minute), pausing(3 * time.Minute), paused(4 * time.Minute)}, 100},
		{"slept, back twice in the slot: both", true, false, []sampleAt{paused(time.Minute), runs(time.Minute), pausing(2 * time.Minute), paused(2 * time.Minute), resuming(3 * time.Minute), runs(3 * time.Minute), pausing(4 * time.Minute)}, 200},
		{"slept, back and given up: until the slot ends", true, true, []sampleAt{paused(time.Minute), runs(time.Minute), pausing(2 * time.Minute)}, 400},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := play(t, c.slept, c.after, c.samples...); got != c.want {
				t.Errorf("the slot costs %d CPU, want %d", got, c.want)
			}
		})
	}
}

// During an update a server of the release before writes the slot first: its row has a waiting compute and nothing about
// a pause. A pause sampled after it still ends the slot at the click, and the row alone costs what it cost before.
func TestASlotTheReleaseBeforeWroteIsSettledOnce(t *testing.T) {
	for _, c := range []struct {
		name  string
		pause bool
		want  int64
	}{{"then the pause is sampled", true, 300}, {"and nobody samples it again", false, 500}} {
		t.Run(c.name, func(t *testing.T) {
			var row []planbudget.ServiceUse
			if err := json.Unmarshal([]byte(`[{"kind":"database","projectId":"db","size":{"diskBytes":1},"full":{"cpuMilli":500}}]`), &row); err != nil {
				t.Fatal(err)
			}
			if c.pause {
				row = joinSamples(row, sampled("PAUSING", true, 0), slotAt{slotStart, at(3 * time.Minute), slotStart})
			}
			settled, _ := settleServices(row, nil, false, nil, slotStart, slotEnd)
			settled, again := settleServices(settled, nil, false, nil, slotStart, slotEnd)
			if got := databaseOf(settled, "db").Size.CPUMilli; got != c.want || again.CPUMilli != c.want {
				t.Errorf("the slot costs %d CPU and %d the second time, want %d", got, again.CPUMilli, c.want)
			}
		})
	}
}

// A new size in the slot: each size is paid for the time it ran.
func TestEachSizeOfASlotIsPaidForItsTime(t *testing.T) {
	small := sampled("ACTIVE", true, 0)
	small[0].Full.CPUMilli = 100
	row := joinSamples(nil, sampled("ACTIVE", true, 0), slotAt{slotStart, slotStart, slotStart})
	row = joinSamples(row, small, slotAt{slotStart, at(3 * time.Minute), slotStart})
	if _, owed := settleServices(row, nil, false, nil, slotStart, slotEnd); owed.CPUMilli != 340 {
		t.Errorf("three minutes of 500 and two of 100 cost %d CPU, want 340", owed.CPUMilli)
	}
}

// A sleep log that cannot be read makes the database count as awake, and still only up to its click.
func TestAnUnreadableSleepLogBillsAPauseUpToItsClick(t *testing.T) {
	row := joinSamples(nil, sampled("ACTIVE", true, 0), slotAt{slotStart, slotStart, slotStart})
	row = joinSamples(row, sampled("PAUSING", true, 0), slotAt{slotStart, at(3 * time.Minute), slotStart})
	events := map[string][]stateEvent{"db": {{state: stateAsleep, at: at(-time.Hour)}}}
	if _, owed := settleServices(row, events, true, nil, slotStart, slotEnd); owed.CPUMilli != 300 {
		t.Errorf("bills %d CPU, want 300", owed.CPUMilli)
	}
}

// Parts of odd length that fill the slot cost the slot, not a rounding more.
func TestPartsThatFillASlotCostTheSlot(t *testing.T) {
	row := joinSamples(nil, sampled("ACTIVE", true, 0), slotAt{slotStart, slotStart, slotStart})
	row = joinSamples(row, sampled("PAUSING", true, 0), slotAt{slotStart, at(61 * time.Second), slotStart})
	row = joinSamples(row, sampled("ACTIVE", true, 0), slotAt{slotStart, at(128 * time.Second), at(61 * time.Second)})
	if _, owed := settleServices(row, nil, false, nil, slotStart, slotEnd); owed.CPUMilli != 500 || owed.MemoryBytes != 1<<30 {
		t.Errorf("a slot it ran through costs %+v", owed)
	}
}

// The sample after a start was dropped: the database counts from the last sample that did not see it run.
func TestAMissedSampleNeverMakesASlotCheaper(t *testing.T) {
	row := joinSamples(nil, sampled("PAUSED", true, 0), slotAt{slotStart, at(time.Minute), slotStart})
	row = joinSamples(row, sampled("ACTIVE", true, 0), slotAt{slotStart, at(4 * time.Minute), at(time.Minute)})
	if _, owed := settleServices(row, nil, false, nil, slotStart, slotEnd); owed.CPUMilli != 400 {
		t.Errorf("bills %d CPU, want 400", owed.CPUMilli)
	}
}

// A server that knows no runs bills Full whole: the row of a pause has none, so it cannot bill that slot twice.
func TestThePauseOfASlotIsNotOfferedToAnOlderServer(t *testing.T) {
	for _, slept := range []bool{false, true} {
		row := joinSamples(nil, sampled("ACTIVE", slept, 0), slotAt{slotStart, slotStart, slotStart})
		row = joinSamples(row, sampled("PAUSING", slept, 0), slotAt{slotStart, at(time.Minute), slotStart})
		if database := databaseOf(row, "db"); database.Full != nil || len(database.Ran) != 2 {
			t.Errorf("slept %v: the row of a pause is %+v", slept, database)
		}
	}
}

// A database that is removed for good in the slot leaves the list, and what it ran is still paid. A row without a
// pause is written as it was before: nothing new stands in it.
func TestARemovedDatabaseStillPaysAndAQuietRowIsUnchanged(t *testing.T) {
	quiet := joinSamples(nil, sampled("ACTIVE", true, 0), slotAt{slotStart, slotStart, slotStart})
	quiet = joinSamples(quiet, sampled("ACTIVE", true, 0), slotAt{slotStart, at(time.Minute), slotStart})
	if raw, err := json.Marshal(quiet); err != nil || strings.Contains(string(raw), `"ran"`) {
		t.Errorf("a slot without a pause is written as %s (%v)", raw, err)
	}
	gone := joinSamples(quiet, sampled("ACTIVE", true, 0)[1:], slotAt{slotStart, at(2 * time.Minute), at(time.Minute)})
	if _, owed := settleServices(gone, nil, false, nil, slotStart, slotEnd); owed.CPUMilli != 200 {
		t.Errorf("the removed database pays %d CPU, want 200", owed.CPUMilli)
	}
}
