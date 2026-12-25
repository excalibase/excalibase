package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"io"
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
func (lab *mysqlShipLab) storeFile(t *testing.T, key string, content []byte) {
	t.Helper()
	var packed bytes.Buffer
	writer := gzip.NewWriter(&packed)
	_, _ = writer.Write(content)
	_ = writer.Close()
	if _, err := lab.store.Upload(context.Background(), "", key, &packed); err != nil {
		t.Fatal(err)
	}
}

func (lab *mysqlShipLab) storeOldRun(t *testing.T, files map[string][]byte) {
	t.Helper()
	for name, content := range files {
		lab.storeFile(t, lab.shipped()+name+".gz", content)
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
	lab.firstLook(t)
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
	report, err := lab.adapter.CheckStoredBinlogs(context.Background(), lab.source)
	if err != nil {
		t.Fatalf("CheckStoredBinlogs: %v", err)
	}
	return report.Lost
}

// An old stored file that cannot be judged now must not stop today's shipping.
func TestMySQLShipGoesOnWhileAnOldFileCannotBeChecked(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.storeOldRun(t, map[string][]byte{"binlog.000004": []byte("events of"), "binlog.000005": testBinlog(binlogClosedAt, true)})
	lab.pods.oldest = 6
	lab.trouble().unreadable = "binlog.000004"
	lab.checkStored(t)
	if mark := lab.mark(t); len(mark.Unread) != 1 || mark.Unread[0].Tries != 1 {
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
	lab.firstLook(t)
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
	lab.firstLook(t)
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

// downloads counts what is read from the store.
type downloads struct {
	*troubledStore
	read []string
}

func (d *downloads) Download(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	d.read = append(d.read, key)
	return d.troubledStore.Download(ctx, bucket, key)
}

func (lab *mysqlShipLab) counted() *downloads {
	store := &downloads{troubledStore: lab.trouble()}
	lab.adapter.openStore = func(context.Context, *domain.S3Credentials) (ObjectDeleter, error) { return store, nil }
	return store
}

// An in-place restore is refused before writes close and before the safety copy.
func TestMySQLInPlaceTargetChecksAnUncheckedRange(t *testing.T) {
	for name, tc := range map[string]struct {
		file  []byte
		wants bool
	}{"whole": {testBinlog(binlogClosedAt, true), true}, "cut off": {testBinlog(binlogClosedAt, true)[:40], false}} {
		t.Run(name, func(t *testing.T) {
			lab := newMySQLShipLab(t)
			lab.storeOldRun(t, map[string][]byte{"binlog.000004": testBinlog(binlogClosedAt, true), "binlog.000005": tc.file})
			lab.pods.oldest = 6
			store := lab.counted()
			point := domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: binlogClosedAt.Add(5 * time.Minute)}}
			_, err := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, point)
			if tc.wants != (err == nil) {
				t.Fatalf("err %v", err)
			}
			if !tc.wants {
				return
			}
			requireNoSecondRead(t, lab, store, point.TargetTime.Time)
		})
	}
}

// A file that cannot be read is tried three times, further apart, then its range is given up.
func TestMySQLCheckStoredGivesUpOnAFileItCannotRead(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.storeOldRun(t, map[string][]byte{"binlog.000004": testBinlog(binlogClosedAt, true), "binlog.000005": testBinlog(binlogClosedAt, true)})
	lab.pods.oldest = 6
	lab.trouble().unreadable = "binlog.000005"
	for _, step := range []struct {
		wait  time.Duration
		tries int
		lost  bool
	}{{0, 1, false}, {time.Minute, 1, false}, {15 * time.Minute, 2, false}, {time.Hour, 2, false}, {time.Hour, 0, true}} {
		lab.now = lab.now.Add(step.wait)
		lost := lab.checkStored(t)
		mark := lab.mark(t)
		tries := 0
		if len(mark.Unread) == 1 {
			tries = mark.Unread[0].Tries
		}
		if lost != step.lost || tries != step.tries || mark.Gap != step.lost {
			t.Fatalf("after %s: lost %v, mark %+v", step.wait, lost, mark)
		}
	}
	if lab.checkStored(t) {
		t.Fatal("told twice")
	}
	if mark := lab.mark(t); mark.NextBinlog != "binlog.000005" {
		t.Fatalf("mark %+v", mark)
	}
}

// Retries take at most two places of a pass, and the newest run is checked first.
func TestMySQLCheckStoredKeepsPlacesForNewFiles(t *testing.T) {
	lab := newMySQLShipLab(t)
	files := map[string][]byte{}
	for index := 4; index < 20; index++ {
		files[binlogName(index)] = testBinlog(binlogClosedAt, true)
	}
	lab.storeOldRun(t, files)
	mark := lab.mark(t)
	mark.NextBinlog, mark.Checked = binlogName(20), binlogName(8)
	for index := 4; index < 8; index++ {
		mark.Unread = append(mark.Unread, unreadFile{Name: binlogName(index), Tries: 1})
	}
	if err := writeMySQLShipMark(context.Background(), lab.store, "", lab.shipped(), mark); err != nil {
		t.Fatal(err)
	}
	lab.checkStored(t)
	got := lab.mark(t)
	if len(got.Unread) != 2 || got.Checked != binlogName(8+mysqlCheckedPerPass-mysqlRetriesPerPass) {
		t.Fatalf("mark %+v", got)
	}
}

func TestMySQLCheckStoredTakesTheNewestRunFirst(t *testing.T) {
	lab := newMySQLShipLab(t)
	older := strings.Replace(lab.shipped(), "20261011-120000", "20261011-060000", 1)
	_ = lab.objects.DeleteKeys(context.Background(), "", []string{strings.Replace(older, "excalibase-binlogs/", "", 1) + "binlog.tar.zst"})
	lab.storeOldRun(t, map[string][]byte{"binlog.000004": testBinlog(binlogClosedAt, true), "binlog.000005": testBinlog(binlogClosedAt, true)})
	for index := 4; index < 16; index++ {
		lab.storeFile(t, older+binlogName(index)+".gz", testBinlog(binlogClosedAt, true))
	}
	if err := writeMySQLShipMark(context.Background(), lab.store, "", older, mysqlShipMark{Run: "20261011-060000", Server: serverB,
		FirstBinlog: binlogName(4), NextBinlog: binlogName(16), Through: at(11, 0)}); err != nil {
		t.Fatal(err)
	}
	lab.checkStored(t)
	if got := lab.mark(t); !got.restorable() {
		t.Fatalf("the newest run waits: %+v", got)
	}
	// The older run got what was left of the pass, so it was in the check too.
	old, err := readMySQLShipMark(context.Background(), lab.store, "", older+mysqlShipMarkFile)
	if err != nil || old.Checked != binlogName(4+mysqlCheckedPerPass-2) {
		t.Fatalf("older mark %+v, %v", old, err)
	}
}

// Once every old mark is checked, the project's marks are not read every minute any more.
func TestMySQLSweepRemembersACheckedProject(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.storeOldRun(t, map[string][]byte{"binlog.000004": testBinlog(binlogClosedAt, true), "binlog.000005": testBinlog(binlogClosedAt, true)})
	sweep := lab.sweep(t)
	store := lab.counted()
	sweep.checkStored(context.Background(), lab.source)
	if len(store.read) == 0 {
		t.Fatal("nothing was checked")
	}
	store.read = nil
	sweep.checkStored(context.Background(), lab.source)
	if len(store.read) != 0 {
		t.Fatalf("read again: %v", store.read)
	}
}

// requireNoSecondRead runs the late check of a restore and sees it read no file again.
func requireNoSecondRead(t *testing.T, lab *mysqlShipLab, store *downloads, point time.Time) {
	t.Helper()
	store.read = nil
	backups, marks, err := lab.adapter.catalog(context.Background(), lab.source)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := lab.adapter.restoreAt(context.Background(), lab.source, backups, marks, point); err != nil {
		t.Fatal(err)
	}
	for _, key := range store.read {
		if strings.HasSuffix(key, ".gz") {
			t.Fatalf("read %s again", key)
		}
	}
}

// firstLook is the pass that misses a file for the first time, and the pass's time after it.
func (lab *mysqlShipLab) firstLook(t *testing.T) {
	t.Helper()
	if report, err := lab.adapter.CheckStoredBinlogs(context.Background(), lab.source); err == nil || report.Lost {
		t.Fatalf("one list without the file: %+v %v", report, err)
	}
	if mark := lab.mark(t); mark.Gap {
		t.Fatalf("cut on one list: %+v", mark)
	}
	lab.now = lab.now.Add(time.Minute)
}

// Two lists with the file between them listed again are not two misses of it.
func TestMySQLCheckStoredForgetsAMissOnceTheFileIsListedAgain(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.storeOldRun(t, map[string][]byte{"binlog.000004": []byte("events of"), "binlog.000005": testBinlog(binlogClosedAt, true)})
	lab.pods.oldest = 6
	lab.firstLook(t)
	lab.pods.oldest, lab.pods.failOn = 2, "/var/lib/mysql/data/binlog.000004"
	lab.checkStored(t)
	lab.pods.oldest, lab.pods.failOn = 6, ""
	lab.now = lab.now.Add(time.Hour)
	if report, err := lab.adapter.CheckStoredBinlogs(context.Background(), lab.source); err == nil || report.Lost {
		t.Fatalf("one list without the file: %+v %v", report, err)
	}
	if mark := lab.mark(t); mark.Gap {
		t.Fatalf("cut on one list: %+v", mark)
	}
}

// An unreadable file is not given up on the only list that ever missed it.
func TestMySQLCheckStoredGivesUpAnUnreadableFileOnlyAfterTwoListsMissIt(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.storeOldRun(t, map[string][]byte{"binlog.000004": testBinlog(binlogClosedAt, true), "binlog.000005": testBinlog(binlogClosedAt, true)})
	lab.trouble().unreadable = "binlog.000005"
	lab.checkStored(t)
	lab.now = lab.now.Add(16 * time.Minute)
	lab.checkStored(t)
	lab.pods.oldest = 6
	lab.now = lab.now.Add(3 * time.Hour)
	lab.checkStored(t)
	if mark := lab.mark(t); mark.Gap {
		t.Fatalf("cut on one list: %+v", mark)
	}
	lab.now = lab.now.Add(3 * time.Hour)
	lab.checkStored(t)
	if mark := lab.mark(t); !mark.Gap || mark.NextBinlog != "binlog.000005" {
		t.Fatalf("a second list without it: %+v", mark)
	}
}
