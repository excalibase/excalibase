package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

var (
	asleepFull = planbudget.Size{CPUMilli: 500, MemoryBytes: 512 << 20, DiskBytes: 5 << 30, Services: 1}
	slotStart  = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	slotEnd    = slotStart.Add(meterSlot)
)

func at(offset time.Duration) time.Time { return slotStart.Add(offset) }

func TestAwakeShareIsZeroForAnAlwaysAsleepSlot(t *testing.T) {
	events := []stateEvent{{"asleep", at(-time.Hour)}}
	if got := awakeShare(events, slotStart, slotEnd); got != 0 {
		t.Fatalf("awake %v, want none", got)
	}
}

func TestAwakeShareIsTheWholeSlotWithoutAnyRecord(t *testing.T) {
	if got := awakeShare(nil, slotStart, slotEnd); got != meterSlot {
		t.Fatalf("awake %v, want the slot", got)
	}
}

func TestAnAwakeStretchRoundsUpToAWholeMinute(t *testing.T) {
	events := []stateEvent{{"asleep", at(-time.Hour)}, {"awake", at(time.Minute)}, {"asleep", at(2*time.Minute + time.Second)}}
	if got := awakeShare(events, slotStart, slotEnd); got != 2*time.Minute {
		t.Fatalf("61 s awake billed %v, want 2 minutes", got)
	}
}

func TestAnAwakeStretchAcrossTheSlotBoundaryIsSplitWithoutDoubleCounting(t *testing.T) {
	// Awake from 4:30 to 7:31 of two slots: 181 s rounds up to 4 minutes, 4:30 to 8:30.
	events := []stateEvent{{"asleep", at(-time.Hour)}, {"awake", at(4*time.Minute + 30*time.Second)}, {"asleep", at(7*time.Minute + 31*time.Second)}}
	first := awakeShare(events, slotStart, slotEnd)
	second := awakeShare(events, slotEnd, slotEnd.Add(meterSlot))
	if first != 30*time.Second || second != 3*time.Minute+30*time.Second {
		t.Fatalf("first slot %v, second slot %v", first, second)
	}
	if first+second != 4*time.Minute {
		t.Fatalf("the two slots bill %v, the stretch is 4 minutes", first+second)
	}
}

func TestAnOpenAwakeStretchRunsToTheEndOfTheSlot(t *testing.T) {
	events := []stateEvent{{"asleep", at(-time.Hour)}, {"awake", at(3 * time.Minute)}}
	if got := awakeShare(events, slotStart, slotEnd); got != 2*time.Minute {
		t.Fatalf("awake %v", got)
	}
}

func TestARoundedStretchNeverRunsIntoTheNextOne(t *testing.T) {
	events := []stateEvent{{"asleep", at(-time.Hour)}, {"awake", at(0)}, {"asleep", at(time.Second)}, {"sleeping", at(30 * time.Second)}, {"asleep", at(45 * time.Second)}}
	if got := awakeShare(events, slotStart, slotEnd); got != time.Minute+30*time.Second {
		t.Fatalf("awake %v", got)
	}
}

func TestComputeIsScaledToTheAwakeShareAndDiskIsKept(t *testing.T) {
	got := scaleCompute(asleepFull, 2*time.Minute)
	want := planbudget.Size{CPUMilli: 200, MemoryBytes: 214748365, DiskBytes: 5 << 30, Services: 1}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
	if got := scaleCompute(asleepFull, 0); got != (planbudget.Size{DiskBytes: 5 << 30, Services: 1}) {
		t.Fatalf("no awake time bills %+v, want the disk only", got)
	}
	if got := scaleCompute(asleepFull, meterSlot); got != asleepFull {
		t.Fatalf("a whole slot awake bills %+v", got)
	}
}

func services() []planbudget.ServiceUse {
	return []planbudget.ServiceUse{
		{Kind: planbudget.KindDatabase, ProjectID: "proj-serverless", Size: asleepFull},
		{Kind: planbudget.KindDatabase, ProjectID: "proj-always-on", Size: asleepFull},
		{Kind: planbudget.KindApp, ProjectID: "proj-serverless", Size: asleepFull},
	}
}

var diskOnly = planbudget.Size{DiskBytes: 5 << 30, Services: 1}

func TestTheOpenSlotBillsOnlyTheDiskOfADatabaseThatHasSlept(t *testing.T) {
	got := deferCompute(services(), map[string]bool{"proj-serverless": true})
	if got[0].Size != diskOnly || got[0].Full == nil || *got[0].Full != asleepFull {
		t.Fatalf("serverless: %+v full %v", got[0].Size, got[0].Full)
	}
	if got[1].Size != asleepFull || got[1].Full != nil || got[2].Size != asleepFull || got[2].Full != nil {
		t.Fatalf("always-on %+v and the app %+v are unchanged", got[1].Size, got[2].Size)
	}
}

// The slot that closed is billed whole, however the sample fell inside it: asleep at the sample,
// awake from 10:01 to 10:04:30 (4 minutes, rounded up), asleep again.
func TestAClosedSlotBillsAwakeTimeAfterTheSampleMoment(t *testing.T) {
	events := map[string][]stateEvent{"proj-serverless": {{"asleep", at(-time.Hour)}, {"awake", at(time.Minute)}, {"asleep", at(4*time.Minute + 30*time.Second)}}}
	before, _ := settleServices(deferCompute(services(), map[string]bool{services()[0].ProjectID: true}), events, false, nil, slotStart.Add(-meterSlot), slotStart)
	if before[0].Size != diskOnly {
		t.Fatalf("the slot before bills %+v", before[0].Size)
	}
	got, owed := settleServices(deferCompute(services(), map[string]bool{services()[0].ProjectID: true}), events, false, nil, slotStart, slotEnd)
	if want := scaleCompute(asleepFull, 4*time.Minute); got[0].Size != want || got[0].Full != nil {
		t.Fatalf("billed %+v want %+v", got[0].Size, want)
	}
	if owed.CPUMilli != 400+500 || owed.MemoryBytes != got[0].Size.MemoryBytes+asleepFull.MemoryBytes {
		t.Fatalf("both databases owe %+v", owed)
	}
	if got[1].Size != asleepFull {
		t.Fatalf("always-on %+v", got[1].Size)
	}
	next, _ := settleServices(deferCompute(services(), map[string]bool{services()[0].ProjectID: true}), events, false, nil, slotEnd, slotEnd.Add(meterSlot))
	if next[0].Size != diskOnly {
		t.Fatalf("the slot after bills %+v: the rounded stretch ended at 10:05", next[0].Size)
	}
}

func TestAStretchAcrossSeveralSlotsBillsEachSlotItsPartAndTheWholeOnce(t *testing.T) {
	// Awake 10:02:00 to 10:17:10: 15 min 10 s, rounded up to 16 minutes, 10:02 to 10:18.
	events := map[string][]stateEvent{"proj-serverless": {{"asleep", at(-time.Hour)}, {"awake", at(2 * time.Minute)}, {"asleep", at(17*time.Minute + 10*time.Second)}}}
	var total time.Duration
	for i, want := range []time.Duration{3 * time.Minute, 5 * time.Minute, 5 * time.Minute, 3 * time.Minute} {
		from := slotStart.Add(time.Duration(i) * meterSlot)
		share := awakeShare(events["proj-serverless"], from, from.Add(meterSlot))
		if share != want {
			t.Fatalf("slot %d: %v want %v", i, share, want)
		}
		total += share
	}
	if total != 16*time.Minute {
		t.Fatalf("total %v", total)
	}
}

func TestAnUnreadableStateSettlesTheWholeSlotAtFullSize(t *testing.T) {
	got, owed := settleServices(deferCompute(services(), map[string]bool{services()[0].ProjectID: true}), nil, true, nil, slotStart, slotEnd)
	if got[0].Size != asleepFull || owed.CPUMilli != 2*asleepFull.CPUMilli {
		t.Fatalf("billed %+v, both owe %+v", got[0].Size, owed)
	}
}

func TestASettledSlotIsNotSettledTwice(t *testing.T) {
	events := map[string][]stateEvent{"proj-serverless": {{"awake", at(-time.Hour)}}}
	once, first := settleServices(deferCompute(services(), map[string]bool{services()[0].ProjectID: true}), events, false, nil, slotStart, slotEnd)
	_, second := settleServices(once, events, false, nil, slotStart, slotEnd)
	if first.CPUMilli != 500+500 || second != first {
		t.Fatalf("first %+v, second %+v", first, second)
	}
}

func asleepDB(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, mock
}

func TestApplyAsleepDefersTheComputeOfADatabaseThatHasSlept(t *testing.T) {
	db, mock := asleepDB(t)
	mock.ExpectExec(`SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`FROM serverless_state_log`).WithArgs("org-1").WillReturnRows(sqlmock.NewRows([]string{"project_id"}).AddRow("proj-serverless"))
	mock.ExpectExec(`RELEASE SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
	got, _ := applyAsleep(context.Background(), db, "org-1", services())
	if got[0].Size != diskOnly || got[1].Size != asleepFull {
		t.Fatalf("got %+v and %+v", got[0].Size, got[1].Size)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAnUnreadableStateBillsTheOpenSlotAtFullSize(t *testing.T) {
	for name, arrange := range map[string]func(sqlmock.Sqlmock){
		"the log cannot be read": func(m sqlmock.Sqlmock) {
			m.ExpectExec(`SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
			m.ExpectQuery(`FROM serverless_state_log`).WillReturnError(errors.New("down"))
			m.ExpectExec(`ROLLBACK TO SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
		},
		"a row cannot be scanned": func(m sqlmock.Sqlmock) {
			m.ExpectExec(`SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
			m.ExpectQuery(`FROM serverless_state_log`).WillReturnRows(sqlmock.NewRows([]string{"project_id"}).AddRow(nil))
			m.ExpectExec(`ROLLBACK TO SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
		},
		"no savepoint can be made": func(m sqlmock.Sqlmock) {
			m.ExpectExec(`SAVEPOINT serverless_state`).WillReturnError(errors.New("down"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			db, mock := asleepDB(t)
			arrange(mock)
			billed, _ := applyAsleep(context.Background(), db, "org-1", services())
			for _, service := range billed {
				if service.Size != asleepFull || service.Full != nil {
					t.Fatalf("%s bills %+v", service.ProjectID, service.Size)
				}
			}
		})
	}
}

func TestSettleSlotsWritesWhatTheClosedSlotWasAwakeFor(t *testing.T) {
	db, mock := asleepDB(t)
	deferred, _ := json.Marshal(deferCompute(services(), map[string]bool{"proj-serverless": true}))
	mock.ExpectQuery(`date_bin`).WillReturnRows(sqlmock.NewRows([]string{"slot"}).AddRow(slotEnd))
	mock.ExpectQuery(`FROM usage_samples`).WithArgs("org-1", slotEnd.Add(-3*meterSlot), slotEnd).
		WillReturnRows(sqlmock.NewRows([]string{"slot_start", "breakdown"}).AddRow(slotStart, deferred))
	mock.ExpectQuery(`FROM serverless_state_log`).WillReturnRows(sqlmock.NewRows([]string{"project_id", "state", "at"}).
		AddRow("proj-serverless", "asleep", at(-time.Hour)).AddRow("proj-serverless", "awake", at(time.Minute)).AddRow("proj-serverless", "asleep", at(4*time.Minute+30*time.Second)))
	mock.ExpectExec(`UPDATE usage_samples`).WithArgs("org-1", slotStart, int64(900), sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := settleSlots(context.Background(), db, "org-1", nil); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestASlotThatCannotBeSettledFailsOnlyTheSettling(t *testing.T) {
	db, mock := asleepDB(t)
	mock.ExpectExec(`SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`date_bin`).WillReturnError(errors.New("down"))
	mock.ExpectExec(`ROLLBACK TO SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
	settleClosedSlots(context.Background(), db, "org-1", nil)
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
