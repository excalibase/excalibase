package planbudget

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func neverHad(open bool) answer {
	return answer{match: "first_database_at IS NULL", cols: []string{"never"}, rows: [][]driver.Value{{open}}}
}

func storedFreeDisk(size string) answer {
	rows := [][]driver.Value{}
	if size != "" {
		rows = append(rows, []driver.Value{size})
	}
	return answer{match: "FROM tier_configs", cols: []string{"storage_size"}, rows: rows}
}

var oneFreeDatabase = NewDatabase{Tier: domain.Free, DiskBytes: 5 << 30, Copies: 1}

func admitFirst(t *testing.T, database NewDatabase, answers ...answer) (error, *script) {
	t.Helper()
	db, asked := openScript(t, append([]answer{okLock, tierIs("FREE"), ownerHasAcceptedTerms(true), apps()}, answers...)...)
	step := Size{CPUMilli: 500, MemoryBytes: 512 << 20, DiskBytes: database.DiskBytes, Services: 1}
	return zeroGate(true).AdmitNewDatabase(context.Background(), db, "org-1", &database, grows(step)), asked
}

func TestTheFirstDatabaseTakesTheStoredFreePlansDisk(t *testing.T) {
	if err, _ := admitFirst(t, oneFreeDatabase, databases(), neverHad(true), storedFreeDisk("")); err != nil {
		t.Fatalf("the built-in Free plan's 5 GiB: %v", err)
	}
	err, _ := admitFirst(t, oneFreeDatabase, databases(), neverHad(true), storedFreeDisk("2Gi"))
	if refusalOf(t, err).Dimension != "disk" {
		t.Fatalf("an admin's smaller Free plan is the limit: %v", err)
	}
}

// What holds a reservation counts as a database, waiting for deletion included; a failed one does not.
func TestWhatCountsAsHoldingADatabase(t *testing.T) {
	for status, open := range map[string]bool{"FAILED": true, "PENDING_DELETION": false, "PROVISIONING": false, "PAUSED": false} {
		row := runningDatabase("p1")
		row[3] = status
		err, _ := admitFirst(t, oneFreeDatabase, databases(row), neverHad(true), storedFreeDisk("5Gi"))
		if (err == nil) != open {
			t.Errorf("with a %s database held, open=%v: %v", status, open, err)
		}
	}
}

func TestAnUnreadableMarkRefusesAndSaysWhatCouldNotBeRead(t *testing.T) {
	boom := errors.New("connection reset")
	for _, broken := range []answer{{match: "first_database_at IS NULL", err: boom}, {match: "FROM tier_configs", err: boom}} {
		err, _ := admitFirst(t, oneFreeDatabase, databases(), broken, neverHad(true), storedFreeDisk("5Gi"))
		var refusal *Refusal
		if !errors.Is(err, boom) || errors.As(err, &refusal) || !strings.Contains(err.Error(), "read ") {
			t.Fatalf("want the read error, got %v", err)
		}
		db, _ := openScript(t, broken, tierIs("FREE"), databases(), apps(), neverHad(true))
		if _, err := zeroGate(true).Report(context.Background(), db, "org-1"); !errors.Is(err, boom) {
			t.Fatalf("the report fails too: %v", err)
		}
	}
}

// Only a database create asks; an app's disk or a disk that grows never takes the first database's room.
func TestAnyOtherStepNeverReadsTheMark(t *testing.T) {
	db, asked := openScript(t, okLock, tierIs("FREE"), ownerHasAcceptedTerms(true), databases(), apps(), neverHad(true))
	err := zeroGate(true).Admit(context.Background(), db, "org-1", grows(Size{DiskBytes: 1 << 30, Services: 1}))
	if refusalOf(t, err).Dimension != "disk" || asked.askedAbout("first_database_at") {
		t.Fatalf("an app with a disk is refused without asking: %v", err)
	}
}

func TestWithCreditOrWithCreditRulesOffTheMarkIsNotRead(t *testing.T) {
	db, asked := openScript(t, okLock, tierIs("FREE"), databases(), apps())
	database := oneFreeDatabase
	if err := zeroGate(false).AdmitNewDatabase(context.Background(), db, "org-1", &database, grows(Size{DiskBytes: 5 << 30})); err != nil {
		t.Fatal(err)
	}
	if asked.askedAbout("first_database_at") {
		t.Fatal("an org that is not at zero never depends on the mark")
	}
}
