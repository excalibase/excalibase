package postgres

import (
	"context"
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

func TestOnlyAServerlessDatabaseWithARecordIsBilledByTheMinute(t *testing.T) {
	events := map[string][]stateEvent{"proj-serverless": {{"asleep", at(-time.Hour)}}}
	got := billAwakeMinutes(services(), events, slotStart, slotEnd)
	if got[0].Size != (planbudget.Size{DiskBytes: 5 << 30, Services: 1}) {
		t.Fatalf("serverless asleep: %+v", got[0].Size)
	}
	if got[1].Size != asleepFull || got[2].Size != asleepFull {
		t.Fatalf("always-on %+v and the app %+v must be unchanged", got[1].Size, got[2].Size)
	}
}

func readSlot(t *testing.T, mock sqlmock.Sqlmock) {
	t.Helper()
	mock.ExpectExec(`SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`date_bin`).WillReturnRows(sqlmock.NewRows([]string{"slot"}).AddRow(slotStart))
}

func TestApplyAsleepBillsFromTheRecordedStateChanges(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	readSlot(t, mock)
	mock.ExpectQuery(`FROM serverless_state_log`).WithArgs("org-1", slotStart.Add(-time.Minute), slotEnd).
		WillReturnRows(sqlmock.NewRows([]string{"project_id", "state", "at"}).AddRow("proj-serverless", "asleep", at(-time.Hour)))
	mock.ExpectExec(`RELEASE SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
	got := applyAsleep(context.Background(), db, "org-1", services())
	if got[0].Size.CPUMilli != 0 || got[0].Size.DiskBytes != 5<<30 {
		t.Fatalf("asleep database bills %+v", got[0].Size)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAnUnreadableStateBillsTheWholeIntervalAtFullSize(t *testing.T) {
	for name, arrange := range map[string]func(sqlmock.Sqlmock){
		"the slot cannot be read": func(m sqlmock.Sqlmock) {
			m.ExpectExec(`SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
			m.ExpectQuery(`date_bin`).WillReturnError(errors.New("down"))
			m.ExpectExec(`ROLLBACK TO SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
		},
		"the log cannot be read": func(m sqlmock.Sqlmock) {
			readSlot(t, m)
			m.ExpectQuery(`FROM serverless_state_log`).WillReturnError(errors.New("down"))
			m.ExpectExec(`ROLLBACK TO SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
		},
		"a row cannot be scanned": func(m sqlmock.Sqlmock) {
			readSlot(t, m)
			m.ExpectQuery(`FROM serverless_state_log`).WillReturnRows(sqlmock.NewRows([]string{"project_id", "state", "at"}).AddRow("proj-serverless", "asleep", "not a time"))
			m.ExpectExec(`ROLLBACK TO SAVEPOINT serverless_state`).WillReturnResult(sqlmock.NewResult(0, 0))
		},
		"no savepoint can be made": func(m sqlmock.Sqlmock) {
			m.ExpectExec(`SAVEPOINT serverless_state`).WillReturnError(errors.New("down"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			arrange(mock)
			for _, service := range applyAsleep(context.Background(), db, "org-1", services()) {
				if service.Size != asleepFull {
					t.Fatalf("%s bills %+v, want the full size", service.ProjectID, service.Size)
				}
			}
		})
	}
}
