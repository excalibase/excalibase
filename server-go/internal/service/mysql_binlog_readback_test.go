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
	// pace makes an upload slow but moving: one byte each time.
	pace time.Duration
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
	if s.pace > 0 {
		body = &pacedReader{done: ctx.Done(), r: body, pace: s.pace}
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
	lab.adapter.storeStallLimit = 100 * time.Millisecond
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

// A long upload does not hold the sweep: it goes on aside, and its project is left alone meanwhile.
func TestMySQLSweepDoesNotWaitForALongTurn(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.trouble().hangs = "binlog.000004"
	lab.adapter.storeStallLimit = time.Minute
	sweep := lab.sweep(t)
	sweep.patience = 100 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for range 2 {
		done := make(chan struct{})
		go func() { sweep.Sweep(ctx); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("one project's upload held the sweep")
		}
	}
	lab.pods.mu.Lock()
	defer lab.pods.mu.Unlock()
	if lab.pods.flushes != 1 {
		t.Fatalf("%d turns ran at once for one project", lab.pods.flushes)
	}
}

// The limit is on standing still, not on the time a large file takes.
func TestMySQLShipLetsASlowButMovingUploadFinish(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.trouble().pace = 20 * time.Millisecond
	lab.adapter.storeStallLimit = 200 * time.Millisecond
	lab.ship(t)
}

func TestMySQLSweepTellsStaffWhenAFileFailsThreeTimes(t *testing.T) {
	lab := newMySQLShipLab(t)
	store := lab.trouble()
	store.unreadable = "binlog.000004"
	alerts := NewAlertingService(t.TempDir())
	sweep := lab.sweep(t)
	sweep.SetAlerts(alerts, nil)
	sweep.Sweep(context.Background())
	sweep.Sweep(context.Background())
	if raised := alerts.GetActiveAlerts(); len(raised) != 0 {
		t.Fatalf("alerted after two failures: %+v", raised)
	}
	sweep.Sweep(context.Background())
	if raised := alerts.GetActiveAlerts(); len(raised) != 1 {
		t.Fatalf("alerts %+v", raised)
	}
	store.unreadable = ""
	sweep.Sweep(context.Background())
	if raised := alerts.GetActiveAlerts(); len(raised) != 0 {
		t.Fatalf("the alert stayed open: %+v", raised)
	}
}

// A backup that did not start is asked again on the next pass.
func TestMySQLSweepRetriesTheBackupUntilOneStarts(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.pods.oldest = 5
	sweep := lab.sweep(t)
	sweep.SetAlerts(NewAlertingService(t.TempDir()), nil)
	before := lab.backupsAsked(t)
	lab.lose(sweep)
	lab.cronJob()
	sweep.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	sweep.Sweep(context.Background())
	sweep.Sweep(context.Background())
	if asked := lab.backupsAsked(t) - before; asked != 1 {
		t.Fatalf("%d backups started", asked)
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
	lab.lose(sweep)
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

type pacedReader struct {
	done <-chan struct{}
	r    io.Reader
	pace time.Duration
}

func (p *pacedReader) Read(b []byte) (int, error) {
	select {
	case <-p.done:
		return 0, context.Canceled
	case <-time.After(p.pace):
	}
	return p.r.Read(b[:1])
}

// stuckTail is a pod whose file read sends of the file, then nothing, and ends only
// when it is given up on.
type stuckTail struct {
	*fakeMOCOPods
	sends int
}

func (s stuckTail) StreamExecInPod(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	if cmd[0] == "tail" {
		if _, err := io.WriteString(stdout, binlogContent("x")[:s.sends]); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
	return s.fakeMOCOPods.StreamExecInPod(ctx, namespace, pod, container, cmd, stdin, stdout)
}

func TestMySQLSweepGivesUpOnAPodReadThatStandsStill(t *testing.T) {
	for name, sends := range map[string]int{"never a byte": 0, "some bytes then nothing": 7} {
		t.Run(name, func(t *testing.T) {
			lab := newMySQLShipLab(t)
			lab.adapter.SetPodStreamer(stuckTail{lab.pods, sends})
			lab.adapter.storeStallLimit = 100 * time.Millisecond
			alerts := NewAlertingService(t.TempDir())
			sweep := lab.sweep(t)
			sweep.SetAlerts(alerts, nil)
			for pass := 1; pass <= 3; pass++ {
				if raised := alerts.GetActiveAlerts(); len(raised) != 0 {
					t.Fatalf("alerted before pass %d: %+v", pass, raised)
				}
				sweep.Sweep(context.Background())
				// Each turn ended within the pass, so the next one runs.
				if lab.pods.flushes != pass {
					t.Fatalf("pass %d: %d flushes", pass, lab.pods.flushes)
				}
			}
			if raised := alerts.GetActiveAlerts(); len(raised) != 1 {
				t.Fatalf("alerts %+v", raised)
			}
		})
	}
}

// Failed tries leave nothing in the customer's backup list, and wait longer each time.
func TestMySQLSweepBacksOffABackupThatCannotStart(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.pods.oldest = 5
	lab.cronJob()
	lab.mock.CRDError = errors.New("the api server refused")
	now := at(13, 0)
	sweep := lab.sweep(t)
	sweep.now = func() time.Time { return now }
	tries := func() (n int) {
		for _, call := range lab.mock.Calls {
			if strings.HasPrefix(call, "ApplyCRD:") && strings.Contains(call, "-manual-") {
				n++
			}
		}
		return n
	}
	// The first list without the file only starts the count.
	sweep.Sweep(context.Background())
	lab.now = lab.now.Add(time.Minute)
	for _, step := range []struct {
		wait time.Duration
		want int
	}{{0, 1}, {30 * time.Second, 1}, {time.Minute, 2}, {4 * time.Minute, 2}, {time.Minute, 3},
		{15 * time.Minute, 4}, {29 * time.Minute, 4}, {time.Minute, 5}, {30 * time.Minute, 6}} {
		now = now.Add(step.wait)
		sweep.Sweep(context.Background())
		if got := tries(); got != step.want {
			t.Fatalf("after %s: %d tries, want %d", step.wait, got, step.want)
		}
	}
	for range 4 {
		now = now.Add(31 * time.Minute)
		sweep.Sweep(context.Background())
	}
	records, err := lab.records.ListByProject(context.Background(), lab.source.ProjectID)
	if err != nil || len(records) != 0 {
		t.Fatalf("%d tries left %d entries, %v", tries(), len(records), err)
	}
}

// lose sweeps until a missing file counts as lost: two lists, a pass apart.
func (lab *mysqlShipLab) lose(sweep *MySQLBinlogSweep) {
	sweep.Sweep(context.Background())
	lab.now = lab.now.Add(time.Minute)
	sweep.Sweep(context.Background())
}
