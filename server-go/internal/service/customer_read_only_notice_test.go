package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func (l *diskLab) readOnly(held, uploads bool) {
	l.notices.ReadOnly(context.Background(), l.inst, held, uploads, l.inst.StorageSize == "6Gi")
	l.notices.Flush(context.Background())
}

func TestReadOnlyNotice_OneMailForAsLongAsTheHoldLasts(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.readOnly(true, false)
	lab.readOnly(true, false)
	subjects := lab.subjects()
	if len(subjects) != 1 || subjects[0] != `Your database "Shop" is now read-only` {
		t.Fatalf("subjects %q", subjects)
	}
	body := lab.sender.sent[0].TextBody
	for _, want := range []string{"Reading your data", "signing in", "SET TRANSACTION READ WRITE", "SET default_transaction_read_only = off",
		"Do not run VACUUM FULL", "Rows removed with DELETE", "drop or empty tables, or write to support.", "write to support for a larger disk", "https://studio.example.test/project/p1"} {
		if !strings.Contains(body, want) {
			t.Errorf("the mail does not say %q:\n%s", want, body)
		}
	}
	for _, internal := range []string{"WAL", "CloudNativePG", "cluster", "PVC"} {
		if strings.Contains(body, internal) {
			t.Errorf("the mail names %q:\n%s", internal, body)
		}
	}
}

func TestReadOnlyNotice_OurUploadFailureNeverAsksTheCustomerToDelete(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.readOnly(true, true)
	if len(lab.sender.sent) != 1 {
		t.Fatalf("sent %d", len(lab.sender.sent))
	}
	body := lab.sender.sent[0].TextBody
	if !strings.Contains(body, "problem on our side") || !strings.Contains(body, "do not need to delete") {
		t.Errorf("the mail does not say it is ours:\n%s", body)
	}
	for _, advice := range []string{"DROP", "Delete data", "Free space", "larger disk", "VACUUM", "needs you"} {
		if strings.Contains(body, advice) {
			t.Errorf("the mail asks the customer to act (%q):\n%s", advice, body)
		}
	}
}

func TestReadOnlyNotice_ClosesWithTheHold(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.readOnly(true, false)
	lab.readOnly(false, false)
	if open := lab.open(); len(open) != 0 {
		t.Fatalf("open %v", open)
	}
}

func TestReadOnlyNotice_SpeaksForTheDiskWarnings(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.notices.ReadOnly(context.Background(), lab.inst, true, false, false)
	lab.pass(92)
	if subjects := lab.subjects(); len(subjects) != 1 || !strings.Contains(subjects[0], "read-only") {
		t.Fatalf("subjects %q", subjects)
	}
}

func TestReadOnlyNotice_OutlivesAPauseAndClosesWithTheProject(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.notices.ReadOnly(context.Background(), lab.inst, true, false, false)
	lab.inst.Status = string(domain.StatusPaused)
	if err := lab.instances.Update(lab.inst); err != nil {
		t.Fatal(err)
	}
	lab.notices.ReconcileDisk(context.Background())
	if len(lab.open()) != 1 {
		t.Fatalf("closed by a pause: %v", lab.open())
	}
	lab.inst.Status = string(domain.StatusDeleting)
	if err := lab.instances.Update(lab.inst); err != nil {
		t.Fatal(err)
	}
	lab.notices.ReconcileDisk(context.Background())
	if len(lab.open()) != 0 {
		t.Fatalf("open after deletion: %v", lab.open())
	}
}

func TestReadOnlyNotice_SaysTheExtraGigabyteDoesNotMakeThePlanBigger(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.inst.Tier, lab.inst.StorageSize = domain.Free, "6Gi"
	lab.readOnly(true, false)
	lab.readOnly(true, false)
	if len(lab.sender.sent) != 1 {
		t.Fatalf("sent %d", len(lab.sender.sent))
	}
	body := lab.sender.sent[0].TextBody
	for _, want := range []string{"1 GB", "once", "not bigger", "SET TRANSACTION READ WRITE"} {
		if !strings.Contains(body, want) {
			t.Errorf("the mail does not say %q:\n%s", want, body)
		}
	}
}

// A database that goes read-only, takes writes and goes read-only again is one piece of news that day.
func TestReadOnlyNotice_AtMostOneMailADayForEachDatabase(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.inst.Tier = domain.Free
	for range 3 {
		lab.readOnly(true, false)
		lab.clock = lab.clock.Add(time.Hour) // a later hold is a new alert
		lab.readOnly(false, false)
	}
	if len(lab.sender.sent) != 1 {
		t.Fatalf("sent %d in one day", len(lab.sender.sent))
	}
	lab.clock = lab.clock.Add(24 * time.Hour)
	lab.readOnly(true, false)
	if len(lab.sender.sent) != 2 {
		t.Fatalf("sent %d, want the next day's", len(lab.sender.sent))
	}
}

// Writes come back by themselves, and the mail says how long that can take (EXC-1305).
func TestReadOnlyNotice_SaysHowLongWritesTakeToComeBack(t *testing.T) {
	for engine, want := range map[domain.DatabaseType]string{
		domain.PostgreSQL: "After you drop or truncate tables, writing can take up to 10 minutes to come back",
		domain.MySQL:      "After you drop or empty tables, writing can take up to 10 minutes to come back",
	} {
		lab := newDiskLab(t, "owner@example.test")
		lab.inst.Tier, lab.inst.DBType = domain.Free, engine
		if err := lab.instances.Update(lab.inst); err != nil {
			t.Fatal(err)
		}
		lab.readOnly(true, false)
		if body := lab.sender.sent[0].TextBody; !strings.Contains(body, want) {
			t.Errorf("%s: %s", engine, body)
		}
	}
}

// A MongoDB client cannot switch the hold off, so a document database is not told to delete with SQL. Gateway
// 0.117.0 still takes deletes and drops while it is held, so its owner is told to make the room (EXC-1225).
func TestReadOnlyNotice_ADocumentDatabaseIsToldToDropOrDelete(t *testing.T) {
	for _, rescued := range []bool{false, true} {
		lab := newDiskLab(t, "owner@example.test")
		lab.inst.Tier, lab.inst.DocumentDB = domain.Free, true
		if err := lab.instances.Update(lab.inst); err != nil {
			t.Fatal(err)
		}
		lab.notices.ReadOnly(context.Background(), lab.inst, true, false, rescued)
		lab.notices.Flush(context.Background())
		body := lab.sender.sent[0].TextBody
		for _, wrong := range []string{"SQL editor", "TRANSACTION", "VACUUM", "room to delete"} {
			if strings.Contains(body, wrong) {
				t.Errorf("rescued=%v: says %q: %s", rescued, wrong, body)
			}
		}
		checkDocumentWayOut(t, rescued, body)
		if rescued != strings.Contains(body, "1 GB") {
			t.Errorf("rescued=%v: %s", rescued, body)
		}
	}
}

func checkDocumentWayOut(t *testing.T, rescued bool, body string) {
	t.Helper()
	for _, right := range []string{
		"deleting and dropping still work", "With your MongoDB client or on the Documents page", "drop a collection",
		"deleteOne", "findOneAndDelete is refused", "up to 10 minutes", "write to support for a larger disk",
	} {
		if !strings.Contains(body, right) {
			t.Errorf("rescued=%v: does not say %q: %s", rescued, right, body)
		}
	}
	for _, wrong := range []string{"deletes through your MongoDB client are refused", "writing is refused", "Writing is refused", "Contact us and we"} {
		if strings.Contains(body, wrong) {
			t.Errorf("rescued=%v: says %q: %s", rescued, wrong, body)
		}
	}
}

// A paid plan's disk is made larger, not left for another plan.
func TestReadOnlyNotice_APaidDocumentDatabaseIsToldToDropOrGrow(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.inst.Tier, lab.inst.DocumentDB = domain.Standard, true
	if err := lab.instances.Update(lab.inst); err != nil {
		t.Fatal(err)
	}
	lab.notices.ReadOnly(context.Background(), lab.inst, true, false, false)
	lab.notices.Flush(context.Background())
	body := lab.sender.sent[0].TextBody
	if !strings.Contains(body, "drop a collection") || !strings.Contains(body, "make the disk larger") || strings.Contains(body, "write to support for a larger disk") {
		t.Errorf("a paid plan's way out: %s", body)
	}
}

func TestReadOnlyNotice_AHoldThatChangesItsCauseIsToldAgain(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.readOnly(true, true)
	lab.inst.StorageSize = "6Gi"
	lab.readOnly(true, false)
	lab.readOnly(true, false)
	open := lab.open()
	if len(open) != 1 || len(lab.sender.sent) != 2 {
		t.Fatalf("open %v, sent %d", open, len(lab.sender.sent))
	}
	body := lab.sender.sent[1].TextBody
	if !strings.Contains(body, "SET TRANSACTION READ WRITE") || strings.Contains(body, "problem on our side") {
		t.Errorf("the second mail does not give the way out:\n%s", body)
	}
}

// The cause may be unclear after a crash, so the advice holds for both: backup files free their room by themselves.
func TestReadOnlyNotice_SaysEachThingOnce(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.inst.StorageSize = "6Gi"
	lab.readOnly(true, false)
	body := lab.sender.sent[0].TextBody
	for _, once := range []string{"We added 1 GB", "Your plan is not bigger", "because its disk is nearly full"} {
		if got := strings.Count(body, once); got != 1 {
			t.Errorf("%q said %d times:\n%s", once, got, body)
		}
	}
	if !strings.Contains(body, "Backup files waiting to be uploaded") {
		t.Errorf("says nothing of backup files:\n%s", body)
	}
}

// A paid plan's way out is its own disk: it can be made larger (owner, 24 Dec 2026).
func TestReadOnlyNotice_APaidPlanIsToldToMakeTheDiskLarger(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		lab := newDiskLab(t, "owner@example.test")
		lab.inst.Tier, lab.inst.DocumentDB = domain.Standard, documentDB
		if err := lab.instances.Update(lab.inst); err != nil {
			t.Fatal(err)
		}
		lab.readOnly(true, false)
		if len(lab.sender.sent) != 1 {
			t.Fatalf("sent %d", len(lab.sender.sent))
		}
		body := lab.sender.sent[0].TextBody
		if !strings.Contains(body, "make the disk larger") || strings.Contains(body, "write to support for a larger disk") {
			t.Errorf("documentDB=%v: the mail does not name the paid way out:\n%s", documentDB, body)
		}
	}
}
