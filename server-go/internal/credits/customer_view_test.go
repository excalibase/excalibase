package credits

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

const (
	staffUserID = "61182b6433221dc9062e5944a1056453"
	staffReason = "t21x test grant: goodwill after the node-b outage"
)

// statementLedger answers a month's statement with what the staff wrote.
type statementLedger struct {
	readLedger
	statement Statement
}

func (l *statementLedger) CreditStatement(context.Context, string, time.Time) (Statement, error) {
	return l.statement, nil
}

func staffWritten() []Entry {
	at := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	return []Entry{
		{ID: 3, Kind: KindGrantAdmin, Amount: 5_000_000, Actor: staffUserID, Reason: staffReason, Details: map[string]any{"staff": staffUserID}, CreatedAt: at},
		{ID: 2, Kind: KindAdjustAdmin, Amount: -1_000_000, Actor: staffUserID, Reason: staffReason, Details: map[string]any{}, CreatedAt: at},
		{ID: 1, Kind: KindUsage, Amount: -2_000, Actor: "meter", Reason: "usage 2026-12-20", Details: map[string]any{"uncovered_micros": float64(0)}, CreatedAt: at},
	}
}

func assertCustomerReadable(t *testing.T, where string, entries []Entry) {
	t.Helper()
	for _, entry := range entries {
		if entry.Kind != KindGrantAdmin && entry.Kind != KindAdjustAdmin {
			continue
		}
		if entry.Actor != CustomerActor {
			t.Errorf("%s: entry %d shows the actor %q", where, entry.ID, entry.Actor)
		}
		raw := entry.Reason
		for _, value := range entry.Details {
			raw += " " + value.(string)
		}
		if strings.Contains(raw, staffUserID) || strings.Contains(raw, "t21x") || strings.Contains(raw, "node-b") {
			t.Errorf("%s: entry %d shows what the staff wrote: %q", where, entry.ID, raw)
		}
		if entry.Reason == "" {
			t.Errorf("%s: entry %d has no customer-facing reason", where, entry.ID)
		}
	}
}

func TestACustomerReadsAnAdminGrantAsExcalibaseWithAPlainReason(t *testing.T) {
	ledger := &statementLedger{readLedger: readLedger{entries: staffWritten()}, statement: Statement{Month: "2026-12", Entries: staffWritten()}}
	service := NewService(ledger, Rules{}, nil)
	ctx := context.Background()

	overview, err := service.Overview(ctx, "org1", "u1")
	if err != nil {
		t.Fatal(err)
	}
	assertCustomerReadable(t, "overview", overview.Entries)

	page, _ := service.Entries(ctx, "org1", 0, 10)
	assertCustomerReadable(t, "entries", page)

	statement, _ := service.Statement(ctx, "org1", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	assertCustomerReadable(t, "statement", statement.Entries)

	var csv bytes.Buffer
	if err := WriteStatementCSV(&csv, statement); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(csv.String(), staffUserID) || strings.Contains(csv.String(), "node-b") {
		t.Errorf("the statement download shows what the staff wrote: %s", csv.String())
	}
}

func TestUsageEntriesAreNotRewritten(t *testing.T) {
	service := NewService(&readLedger{entries: staffWritten()}, Rules{}, nil)
	page, _ := service.Entries(context.Background(), "org1", 0, 10)
	usage := page[2]
	if usage.Actor != "meter" || usage.Reason != "usage 2026-12-20" {
		t.Fatalf("a usage line is the platform's own and stays: %+v", usage)
	}
}

// The ledger itself keeps what the staff wrote, for the audit and the console.
func TestTheLedgerKeepsTheStaffRecord(t *testing.T) {
	ledger := &readLedger{entries: staffWritten()}
	NewService(ledger, Rules{}, nil).Entries(context.Background(), "org1", 0, 10)
	if ledger.entries[0].Actor != staffUserID || ledger.entries[0].Reason != staffReason {
		t.Fatalf("the customer view rewrote the stored entry: %+v", ledger.entries[0])
	}
}
