package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// testBinlog is a binlog of one data event and, when closed, the rotate event that ends it.
func testBinlog(at time.Time, closed bool) []byte {
	event := func(kind byte, body int) []byte {
		out := make([]byte, 19+body)
		binary.LittleEndian.PutUint32(out, uint32(at.Unix()))
		out[4] = kind
		binary.LittleEndian.PutUint32(out[9:], uint32(len(out)))
		return out
	}
	content := append([]byte("\xfebin"), event(30, 40)...)
	if closed {
		content = append(content, event(4, 20)...)
	}
	return content
}

var binlogClosedAt = time.Date(2026, 10, 11, 12, 20, 0, 0, time.UTC)

// storeOldRun is what an earlier shipper left: the files as stored and a mark nobody checked.
func (lab *mysqlShipLab) storeOldRun(t *testing.T, files map[string][]byte) {
	t.Helper()
	for name, content := range files {
		var packed bytes.Buffer
		writer := gzip.NewWriter(&packed)
		_, _ = writer.Write(content)
		_ = writer.Close()
		if _, err := lab.store.Upload(context.Background(), "", lab.shipped()+name+".gz", &packed); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeMySQLShipMark(context.Background(), lab.store, "", lab.shipped(), mysqlShipMark{
		Run: "20261011-120000", Server: serverB, FirstBinlog: "binlog.000004", NextBinlog: "binlog.000006",
		Through: binlogClosedAt.Add(30 * time.Minute), GTIDs: serverA + ":1-100",
	}); err != nil {
		t.Fatal(err)
	}
}

func (lab *mysqlShipLab) storedBytes(t *testing.T, name string) int64 {
	t.Helper()
	stored, err := measureStored(context.Background(), lab.store, "", lab.shipped()+name+".gz")
	if err != nil {
		t.Fatal(err)
	}
	return stored.bytes
}

func TestMySQLShipSendsAShortStoredFileAgain(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.storeOldRun(t, map[string][]byte{"binlog.000004": []byte("events of"), "binlog.000005": []byte(binlogContent("binlog.000005"))})
	lab.checkStored(t)
	if got, want := lab.storedBytes(t, "binlog.000004"), int64(len(binlogContent("binlog.000004"))); got != want {
		t.Fatalf("stored %d bytes, want %d", got, want)
	}
	if mark := lab.mark(t); mark.Gap || mark.Checked != mark.NextBinlog {
		t.Fatalf("mark %+v", mark)
	}
}

// The file is short in the store and gone from the server: nothing after the last whole file is offered.
func TestMySQLShipCutsTheWindowAtAShortFileTheServerNoLongerHas(t *testing.T) {
	lab := newMySQLShipLab(t)
	whole := testBinlog(binlogClosedAt, true)
	lab.storeOldRun(t, map[string][]byte{"binlog.000004": whole, "binlog.000005": testBinlog(binlogClosedAt, true)[:40]})
	lab.pods.oldest = 6
	if !lab.checkStored(t) {
		t.Fatal("the loss was not reported")
	}
	mark := lab.mark(t)
	if !mark.Gap || mark.NextBinlog != "binlog.000005" || !mark.Through.Equal(binlogClosedAt.Add(-time.Second)) {
		t.Fatalf("mark %+v", mark)
	}
	lab.pods.gtid = serverA + ":1-200"
	if err := lab.adapter.ShipBinlogs(context.Background(), lab.source); !errors.Is(err, errBinlogLost) {
		t.Fatalf("shipping past a cut: %v", err)
	}
	if again := lab.mark(t); !again.Through.Equal(mark.Through) || lab.pods.flushes != 0 {
		t.Fatalf("shipping went on past the gap: %+v", again)
	}
	after := domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: binlogClosedAt.Add(time.Minute)}}
	if err := lab.adapter.CheckRestoreTarget(context.Background(), lab.source, after); err == nil {
		t.Fatal("a time past the gap is offered")
	}
}

func TestMySQLShipKeepsAWholeFileTheServerNoLongerHas(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.storeOldRun(t, map[string][]byte{"binlog.000004": testBinlog(binlogClosedAt, true), "binlog.000005": testBinlog(binlogClosedAt, true)})
	lab.pods.oldest = 6
	lab.checkStored(t)
	if mark := lab.mark(t); mark.Gap || mark.Checked != "binlog.000006" {
		t.Fatalf("mark %+v", mark)
	}
}

func (lab *mysqlShipLab) checkStored(t *testing.T) bool {
	t.Helper()
	lost, err := lab.adapter.CheckStoredBinlogs(context.Background(), lab.source)
	if err != nil {
		t.Fatalf("CheckStoredBinlogs: %v", err)
	}
	return lost
}

// An old stored file that cannot be judged now must not stop today's shipping.
func TestMySQLShipGoesOnWhileAnOldFileCannotBeChecked(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.storeOldRun(t, map[string][]byte{"binlog.000004": []byte("events of"), "binlog.000005": testBinlog(binlogClosedAt, true)})
	lab.pods.oldest = 6
	lab.trouble().unreadable = "binlog.000004"
	lab.checkStored(t)
	if mark := lab.mark(t); len(mark.Unread) != 1 {
		t.Fatalf("mark %+v", mark)
	}
	lab.pods.gtid = serverA + ":1-200"
	lab.ship(t)
	mark := lab.mark(t)
	if lab.pods.flushes != 1 || mark.NextBinlog != "binlog.000006" || mark.restorable() {
		t.Fatalf("flushes %d, mark %+v", lab.pods.flushes, mark)
	}

}

// Without a backup on the cluster, a stopped one or a new one, old marks are still checked; a whole
// file needs no server.
func TestMySQLCheckStoredNeedsNoServerForWholeFiles(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.storeOldRun(t, map[string][]byte{"binlog.000004": testBinlog(binlogClosedAt, true), "binlog.000005": testBinlog(binlogClosedAt, true)})
	unstructured.RemoveNestedField(lab.mock.CRDs[sourceClusterKey].Object, "status", "backup")
	_ = unstructured.SetNestedField(lab.mock.CRDs[sourceClusterKey].Object, true, "spec", "offline")
	if lab.checkStored(t) {
		t.Fatal("whole files reported lost")
	}
	if mark := lab.mark(t); mark.Checked != "binlog.000006" {
		t.Fatalf("mark %+v", mark)
	}
}

// One pass reads back a few files and keeps what it did.
func TestMySQLCheckStoredIsBoundedPerPass(t *testing.T) {
	lab := newMySQLShipLab(t)
	files := map[string][]byte{}
	for index := 4; index < 16; index++ {
		files[binlogName(index)] = testBinlog(binlogClosedAt, true)
	}
	lab.storeOldRun(t, files)
	mark := lab.mark(t)
	mark.NextBinlog = binlogName(16)
	if err := writeMySQLShipMark(context.Background(), lab.store, "", lab.shipped(), mark); err != nil {
		t.Fatal(err)
	}
	lab.checkStored(t)
	if got := lab.mark(t).Checked; got != binlogName(4+mysqlCheckedPerPass) {
		t.Fatalf("checked to %s", got)
	}
	lab.checkStored(t)
	if got := lab.mark(t).Checked; got != binlogName(16) {
		t.Fatalf("checked to %s", got)
	}
}

// A restore into a range nobody has checked checks it first, before anything is created.
func TestMySQLRestoreChecksAnUncheckedRangeFirst(t *testing.T) {
	for name, tc := range map[string]struct {
		file  []byte
		wants bool
	}{"whole": {testBinlog(binlogClosedAt, true), true}, "cut off": {testBinlog(binlogClosedAt, true)[:40], false}} {
		t.Run(name, func(t *testing.T) {
			lab := newMySQLShipLab(t)
			lab.storeOldRun(t, map[string][]byte{"binlog.000004": testBinlog(binlogClosedAt, true), "binlog.000005": tc.file})
			lab.pods.oldest = 6
			backups, marks, err := lab.adapter.catalog(context.Background(), lab.source)
			if err != nil {
				t.Fatal(err)
			}
			_, tail, err := lab.adapter.restoreAt(context.Background(), lab.source, backups, marks, binlogClosedAt.Add(10*time.Minute))
			if tc.wants != (err == nil && tail != nil) {
				t.Fatalf("tail %v, err %v", tail, err)
			}
			if err != nil && !strings.Contains(err.Error(), "cannot be used") {
				t.Fatalf("refusal %v", err)
			}
		})
	}
}

// A cut is told to staff and a new backup is started at once.
func TestMySQLSweepTellsStaffAndBacksUpAfterACut(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.storeOldRun(t, map[string][]byte{"binlog.000004": testBinlog(binlogClosedAt, true), "binlog.000005": testBinlog(binlogClosedAt, true)[:40]})
	lab.pods.oldest = 6
	lab.cronJob()
	alerts := NewAlertingService(t.TempDir())
	sweep := lab.sweep(t)
	sweep.SetAlerts(alerts, nil)
	before := lab.backupsAsked(t)
	sweep.Sweep(context.Background())
	sweep.Sweep(context.Background())
	if raised := alerts.GetActiveAlerts(); len(raised) == 0 {
		t.Fatal("no staff alert")
	}
	if asked := lab.backupsAsked(t) - before; asked != 1 {
		t.Fatalf("%d backups started", asked)
	}
	lab.pods.gtid = serverA + ":1-200"
	sweep.Sweep(context.Background())
	if mark := lab.mark(t); mark.NextBinlog != "binlog.000005" || lab.pods.flushes != 0 {
		t.Fatalf("shipping went on past the cut: %+v", mark)
	}
}

// The copies were switched off and the instance the logs came from is gone: that is a loss too.
func TestMySQLShipSeesTheLossWhenItsSourceInstanceIsRemoved(t *testing.T) {
	lab := newMySQLShipLab(t)
	_ = unstructured.SetNestedField(lab.mock.CRDs[sourceClusterKey].Object, int64(1), "spec", "replicas")
	if err := lab.adapter.ShipBinlogs(context.Background(), lab.source); !errors.Is(err, errBinlogLost) {
		t.Fatalf("error %v", err)
	}
}

// The backup a cut calls for is owed until one starts, though the cut itself is seen once.
func TestMySQLSweepOwesTheBackupAfterACutUntilOneStarts(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.storeOldRun(t, map[string][]byte{"binlog.000004": testBinlog(binlogClosedAt, true), "binlog.000005": testBinlog(binlogClosedAt, true)[:40]})
	lab.pods.oldest = 6
	sweep := lab.sweep(t)
	before := lab.backupsAsked(t)
	// No backup schedule yet: the try fails. An older run's cut does not show in shipping again.
	sweep.checkStored(context.Background(), lab.source)
	lab.cronJob()
	sweep.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	sweep.checkStored(context.Background(), lab.source)
	sweep.checkStored(context.Background(), lab.source)
	if asked := lab.backupsAsked(t) - before; asked != 1 {
		t.Fatalf("%d backups started", asked)
	}
}
