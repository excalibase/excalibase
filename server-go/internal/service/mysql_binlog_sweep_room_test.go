package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func newRoomSweep(t *testing.T) (*MySQLBinlogSweep, *mysqlShipLab, *purgePods, *AlertingService) {
	t.Helper()
	lab, pods := newPurgeLab(t)
	lab.cronJob()
	store := emptyInstanceStore(t)
	if err := store.Create(lab.source); err != nil {
		t.Fatal(err)
	}
	alerts := NewAlertingService(t.TempDir())
	sweep := NewMySQLBinlogSweep(lab.adapter, store, NewLeadership(AlwaysLeader{}))
	sweep.SetAlerts(alerts, nil)
	sweep.now = func() time.Time { return lab.now }
	return sweep, lab, pods, alerts
}

func manualJobs(lab *mysqlShipLab) (n int) {
	for key, obj := range lab.mock.CRDs {
		if obj.GetKind() == "Job" && strings.Contains(key, "-manual-") {
			n++
		}
	}
	return n
}

// A database never backed up has nothing its logs can be uploaded after, so they would pile up
// until the first nightly run: the sweep takes that first backup at once.
func TestMySQLSweepTakesTheFirstBackupOnce(t *testing.T) {
	sweep, lab, _, _ := newRoomSweep(t)
	unstructured.RemoveNestedField(lab.mock.CRDs[sourceClusterKey].Object, "status", "backup")
	sweep.Sweep(context.Background())
	lab.now = lab.now.Add(time.Minute)
	sweep.Sweep(context.Background())
	if got := manualJobs(lab); got != 1 {
		t.Fatalf("%d first backups started, want 1", got)
	}
}

func TestMySQLSweepPurgesADatabaseWithBackupsOff(t *testing.T) {
	sweep, lab, pods, _ := newRoomSweep(t)
	off := false
	lab.source.BackupEnabled = &off
	if err := sweep.instances.Update(lab.source); err != nil {
		t.Fatal(err)
	}
	sweep.Sweep(context.Background())
	if len(pods.purged) == 0 || manualJobs(lab) != 0 {
		t.Fatalf("purged %v, backups started %d", pods.purged, manualJobs(lab))
	}
}

// A copy that is gone stops the purge. Staff hear of it long before the disk fills.
func TestMySQLSweepTellsStaffWhenLogsCannotBeRemoved(t *testing.T) {
	sweep, lab, pods, alerts := newRoomSweep(t)
	pods.down = "2"
	open := func() int { return len(alerts.GetActiveAlertsForProject("")) }
	for range 3 {
		sweep.Sweep(context.Background())
		if open() != 0 {
			t.Fatal("staff were told within three minutes")
		}
		lab.now = lab.now.Add(time.Minute)
	}
	sweep.Sweep(context.Background())
	if open() != 1 {
		t.Fatalf("%d alerts after three minutes without a purge", open())
	}
	pods.down = ""
	lab.now = lab.now.Add(time.Minute)
	sweep.Sweep(context.Background())
	if open() != 0 {
		t.Fatal("the alert stayed after the purge worked again")
	}
}

// A copy that answers but has stopped applying holds the files too: the size tells.
func TestMySQLSweepTellsStaffWhenLogsPileUp(t *testing.T) {
	sweep, lab, pods, alerts := newRoomSweep(t)
	pods.fileBytes = 400 << 20
	pods.executed["2"] = 1
	for range 4 {
		sweep.Sweep(context.Background())
		lab.now = lab.now.Add(time.Minute)
	}
	if len(alerts.GetActiveAlertsForProject("")) != 1 {
		t.Fatal("2GiB of logs that cannot go, and staff were not told")
	}
}

// After an outage a nearly full database is held before anything is uploaded or removed, on the
// first look: the upload alone takes minutes, and writes would fill what is left.
func TestMySQLSweepHoldsANearlyFullDatabaseBeforeItShips(t *testing.T) {
	sweep, lab, _, _ := newRoomSweep(t)
	var order []string
	sweep.SetHolder(holderFunc(func(context.Context, *domain.DatabaseInstance) error {
		order = append(order, "hold")
		if lab.pods.flushes != lab.flushesBefore {
			order = append(order, "after-ship")
		}
		return nil
	}))
	lab.pods.gtid = serverA + ":1-200"
	lab.flushesBefore = lab.pods.flushes
	sweep.Sweep(context.Background())
	if strings.Join(order, ",") != "hold" || lab.pods.flushes == lab.flushesBefore {
		t.Fatalf("order %v, flushes %d", order, lab.pods.flushes)
	}
}

type holderFunc func(context.Context, *domain.DatabaseInstance) error

func (f holderFunc) Check(ctx context.Context, inst *domain.DatabaseInstance) error {
	return f(ctx, inst)
}
