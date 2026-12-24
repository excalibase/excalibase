package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// troubledStore fails or hangs on the binlog objects whose key contains a name.
type troubledStore struct {
	*fakeShipStore
	unreadable string
	hangs      string
}

func (s *troubledStore) Download(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	if s.unreadable != "" && strings.Contains(key, s.unreadable) {
		return nil, errors.New("the object cannot be read")
	}
	return s.fakeShipStore.Download(ctx, bucket, key)
}

func (s *troubledStore) Upload(ctx context.Context, bucket, key string, body io.Reader) (int64, error) {
	if s.hangs != "" && strings.Contains(key, s.hangs) {
		_, _ = io.Copy(io.Discard, body)
		<-ctx.Done()
		return 0, ctx.Err()
	}
	return s.fakeShipStore.Upload(ctx, bucket, key, body)
}

func (lab *mysqlShipLab) trouble() *troubledStore {
	store := &troubledStore{fakeShipStore: lab.store}
	lab.adapter.openStore = func(context.Context, *domain.S3Credentials) (ObjectDeleter, error) { return store, nil }
	return store
}

func (lab *mysqlShipLab) mark(t *testing.T) mysqlShipMark {
	t.Helper()
	mark, err := readMySQLShipMark(context.Background(), lab.store, "", lab.shipped()+mysqlShipMarkFile)
	if err != nil {
		t.Fatal(err)
	}
	return mark
}

// A file that cannot be read back is not counted; the files before it are, and it is tried again.
func TestMySQLShipDoesNotCountAFileItCannotReadBack(t *testing.T) {
	lab := newMySQLShipLab(t)
	store := lab.trouble()
	store.unreadable = "binlog.000005"
	if err := lab.adapter.ShipBinlogs(context.Background(), lab.source); err == nil {
		t.Fatal("counted a file that was not read back")
	}
	if mark := lab.mark(t); mark.NextBinlog != "binlog.000005" || mark.Checked != mark.NextBinlog || mark.GTIDs != "" {
		t.Fatalf("mark %+v", mark)
	}
	store.unreadable = ""
	lab.ship(t)
	if mark := lab.mark(t); mark.NextBinlog != "binlog.000006" && mark.NextBinlog != "binlog.000007" {
		t.Fatalf("mark %+v", mark)
	}
}

func TestMySQLShipGivesUpOnAStoreCallThatHangs(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.trouble().hangs = "binlog.000004"
	lab.adapter.storeTransferLimit = 100 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- lab.adapter.ShipBinlogs(context.Background(), lab.source) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a hung upload was reported shipped")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the upload was waited for without a limit")
	}
}

// One project's turn is bounded, so the projects after it are still shipped.
func TestMySQLSweepBoundsEachProjectsTurn(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.trouble().hangs = "binlog.000004"
	sweep := lab.sweep(t)
	sweep.turn = 200 * time.Millisecond
	done := make(chan struct{})
	go func() { sweep.Sweep(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("one project's hung upload stopped the sweep")
	}
}

// Logs that can no longer be saved are never silent: staff are told and a backup starts, once.
func TestMySQLSweepTellsStaffAndBacksUpWhenLogsAreLost(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.pods.oldest = 5
	lab.cronJob()
	alerts := NewAlertingService(t.TempDir())
	sweep := lab.sweep(t)
	sweep.SetAlerts(alerts, nil)
	before := lab.backupsAsked(t)
	sweep.Sweep(context.Background())
	sweep.Sweep(context.Background())
	if raised := alerts.GetActiveAlerts(); len(raised) != 1 {
		t.Fatalf("alerts %+v", raised)
	}
	if asked := lab.backupsAsked(t) - before; asked != 1 {
		t.Fatalf("%d backups started", asked)
	}
	lab.pods.oldest = 2
	sweep.Sweep(context.Background())
	if raised := alerts.GetActiveAlerts(); len(raised) != 0 {
		t.Fatalf("the alert stayed open: %+v", raised)
	}
}

func (lab *mysqlShipLab) sweep(t *testing.T) *MySQLBinlogSweep {
	t.Helper()
	store := emptyInstanceStore(t)
	if err := store.Create(lab.source); err != nil {
		t.Fatal(err)
	}
	return NewMySQLBinlogSweep(lab.adapter, store, NewLeadership(AlwaysLeader{}))
}

func (lab *mysqlShipLab) backupsAsked(t *testing.T) (asked int) {
	t.Helper()
	for key := range lab.mock.CRDs {
		if strings.Contains(key, "-manual-") {
			asked++
		}
	}
	return asked
}

// An object an earlier pass counted is not read again, so one that cannot be read blocks nothing.
func TestMySQLShipGoesOnPastAnUnreadableOldObject(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.ship(t)
	lab.trouble().unreadable = "binlog.000004"
	lab.pods.gtid = serverA + ":1-200"
	lab.ship(t)
	if mark := lab.mark(t); mark.NextBinlog != "binlog.000007" {
		t.Fatalf("mark %+v", mark)
	}
}
