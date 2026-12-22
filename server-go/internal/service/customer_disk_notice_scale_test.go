package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const diskTestOwner = "owner@example.test"

// countingAlertStore counts the reads and writes the notices make against the alerts table.
type countingAlertStore struct {
	*fakeAlertStore
	mu       sync.Mutex
	perReads int
	saves    int
	readErr  error
}

func newCountingAlertStore() *countingAlertStore {
	return &countingAlertStore{fakeAlertStore: newFakeAlertStore()}
}

func (c *countingAlertStore) GetActiveAlertsForProject(ctx context.Context, projectID string) ([]domain.Alert, error) {
	c.mu.Lock()
	c.perReads++
	err := c.readErr
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return c.fakeAlertStore.GetActiveAlertsForProject(ctx, projectID)
}

func (c *countingAlertStore) SaveAlert(ctx context.Context, a *domain.Alert) error {
	c.mu.Lock()
	c.saves++
	c.mu.Unlock()
	return c.fakeAlertStore.SaveAlert(ctx, a)
}

func (c *countingAlertStore) counts() (reads, saves int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.perReads, c.saves
}

func storeBackedLab(t *testing.T, recipients ...string) (*diskLab, *countingAlertStore) {
	lab := newDiskLab(t, recipients...)
	store := newCountingAlertStore()
	lab.alerts.SetStore(store)
	return lab, store
}

// Item 3: one read of a project's open alerts serves both levels, whatever the figure.
func TestDisk_ReadsOpenAlertsOncePerProject(t *testing.T) {
	for _, percent := range []float64{50, 77, 85, 92} {
		lab, store := storeBackedLab(t, diskTestOwner)
		lab.notices.Disk(context.Background(), lab.inst, percent)
		if reads, _ := store.counts(); reads != 1 {
			t.Errorf("at %.0f%% the project's open alerts were read %d times, want once", percent, reads)
		}
	}
	lab, store := storeBackedLab(t, diskTestOwner)
	lab.notices.Disk(context.Background(), lab.inst, 85)
	lab.notices.Disk(context.Background(), lab.inst, 77) // inside the closing band of the open 80% alert
	if reads, _ := store.counts(); reads != 2 {
		t.Errorf("two readings made %d reads, want one each", reads)
	}
	if got := lab.open(); got[diskWarnMetric] == "" {
		t.Errorf("a figure in the closing band closed the alert: %v", got)
	}
}

// A table that cannot be read says nothing about what is open: it must not raise a second alert.
func TestDisk_AnAlertTableThatCannotBeReadChangesNothing(t *testing.T) {
	lab, store := storeBackedLab(t, diskTestOwner)
	lab.notices.Disk(context.Background(), lab.inst, 85)
	_, before := store.counts()
	store.mu.Lock()
	store.readErr = errors.New("database down")
	store.mu.Unlock()
	lab.notices.Disk(context.Background(), lab.inst, 95)
	lab.notices.Disk(context.Background(), lab.inst, 10)
	if _, after := store.counts(); after != before {
		t.Fatalf("%d alert writes while the table was unreadable, want none", after-before)
	}
}

// The pass has a time limit: once it is up, no further read is made.
func TestDisk_APassThatIsOutOfTimeReadsNothing(t *testing.T) {
	lab, store := storeBackedLab(t, diskTestOwner)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	lab.notices.Disk(ctx, lab.inst, 95)
	if reads, saves := store.counts(); reads != 0 || saves != 0 {
		t.Fatalf("reads %d saves %d after the pass time was up, want none", reads, saves)
	}
}

// Item 2: two leaders at once mail once. The first holds the claim while its send is under way.
func TestFlush_TwoLeadersMailOnce(t *testing.T) {
	lab := newDiskLab(t, diskTestOwner)
	lab.notices.Disk(context.Background(), lab.inst, 85)
	other := lab.newNotices()
	lab.sender.entered = make(chan struct{}, 4)
	lab.sender.block = make(chan struct{})

	firstDone := make(chan struct{})
	go func() { lab.notices.Flush(context.Background()); close(firstDone) }()
	<-lab.sender.entered // the first leader is inside Send, holding its claim

	secondDone := make(chan struct{})
	go func() { other.Flush(context.Background()); close(secondDone) }()
	select {
	case <-secondDone:
	case <-time.After(300 * time.Millisecond):
	}
	close(lab.sender.block)
	<-firstDone
	<-secondDone
	if got := len(lab.sender.sent); got != 1 {
		t.Fatalf("%d mails from two leaders, want one", got)
	}
}

// Item 2, the guard: a send that fails gives its claim back, or the owner is never told.
func TestFlush_AFailedSendFreesItsClaim(t *testing.T) {
	lab := newDiskLab(t, diskTestOwner)
	lab.sender.fail = errors.New("provider down")
	lab.pass(85)
	if got := lab.log.claimCount(); got != 0 {
		t.Fatalf("%d claims held after a failed send, want none", got)
	}
	lab.sender.fail = nil
	lab.clock = lab.clock.Add(2 * time.Minute)
	other := lab.newNotices() // the other leader takes over
	other.Flush(context.Background())
	if len(lab.sender.sent) != 1 {
		t.Fatalf("%d mails once the provider is back, want the one that failed", len(lab.sender.sent))
	}
}

// Losing a claim is not settling: if the holder's send fails, the notice must still go out.
func TestFlush_ALostClaimLeavesTheNoticeOpenForTheNextPass(t *testing.T) {
	lab := newDiskLab(t, diskTestOwner)
	lab.notices.Disk(context.Background(), lab.inst, 85)
	id := lab.alerts.GetActiveAlertsForProject("p1")[0].ID
	if won, _ := lab.log.Claim(context.Background(), id, diskTestOwner); !won {
		t.Fatal("setup: the other leader's claim")
	}
	lab.notices.Flush(context.Background())
	if len(lab.sender.sent) != 0 || lab.log.sent[id] {
		t.Fatalf("with the claim held elsewhere: mails %d, settled %v", len(lab.sender.sent), lab.log.sent[id])
	}
	_ = lab.log.Release(context.Background(), id, diskTestOwner) // the holder's send failed
	lab.clock = lab.clock.Add(10 * time.Minute)
	lab.notices.Flush(context.Background())
	if len(lab.sender.sent) != 1 {
		t.Fatalf("%d mails after the holder gave the claim back, want 1", len(lab.sender.sent))
	}
}

// A claim whose release failed is still ours: the retry must not mistake it for another leader's.
func TestFlush_AClaimWeStillHoldIsNotALostClaim(t *testing.T) {
	lab := newDiskLab(t, diskTestOwner)
	lab.sender.fail = errors.New("provider down")
	lab.log.releaseFails = true
	lab.pass(85)
	lab.sender.fail = nil
	lab.clock = lab.clock.Add(time.Hour)
	lab.notices.Flush(context.Background())
	if len(lab.sender.sent) != 1 {
		t.Fatalf("%d mails after the provider came back, want 1", len(lab.sender.sent))
	}
}

// Item 5: an alert still open after a day is mailed late, worded as still the case; a closed one is not.
func TestFlush_AnOpenNoticeOlderThanADayIsMailedAndSaysItIsStill(t *testing.T) {
	lab := newDiskLab(t, diskTestOwner)
	lab.alerts.AddAlert(domain.Alert{ID: "disk.usage.80-p1-1", ProjectID: "p1", Metric: diskWarnMetric, Severity: diskWarningSeverity,
		Message: "old", Timestamp: &domain.FlexTime{Time: lab.clock.Add(-30 * time.Hour)}})
	lab.notices.Flush(context.Background())
	if len(lab.sender.sent) != 1 {
		t.Fatalf("%d mails for a notice still open after 30 hours, want 1", len(lab.sender.sent))
	}
	if body := lab.sender.sent[0].TextBody; !strings.Contains(body, "still") {
		t.Errorf("a late mail does not say the problem is still there:\n%s", body)
	}
	fresh := newDiskLab(t, diskTestOwner)
	fresh.pass(85)
	if body := fresh.sender.sent[0].TextBody; strings.Contains(body, "still") {
		t.Errorf("a fresh mail says it is still the case:\n%s", body)
	}
}

func TestFlush_ANoticeClosedBeforeItWasMailedIsNotMailed(t *testing.T) {
	lab := newDiskLab(t, diskTestOwner)
	lab.alerts.AddAlert(domain.Alert{ID: "disk.usage.80-p1-1", ProjectID: "p1", Metric: diskWarnMetric, Severity: diskWarningSeverity,
		Message: "old", Timestamp: &domain.FlexTime{Time: lab.clock.Add(-30 * time.Hour)}})
	lab.alerts.Track("p1", diskWarnMetric, false, nil)
	lab.notices.Flush(context.Background())
	if len(lab.sender.sent) != 0 {
		t.Fatalf("mailed a notice that had already closed: %v", lab.subjects())
	}
}

// Item 4: the mail log is pruned from the mail pass, once an hour, not by every record.
func TestFlush_PrunesTheMailLogOncePerHour(t *testing.T) {
	lab := newDiskLab(t, diskTestOwner)
	for range 5 {
		lab.pass(85)
	}
	if lab.log.prunes != 1 {
		t.Fatalf("%d prunes within the hour, want 1", lab.log.prunes)
	}
	lab.clock = lab.clock.Add(61 * time.Minute)
	lab.notices.Flush(context.Background())
	if lab.log.prunes != 2 {
		t.Fatalf("%d prunes after an hour, want 2", lab.log.prunes)
	}
}

// Item 6: a disk warning of a project that is gone or paused is closed; one of a live project, or one whose
// record cannot be read, stays.
func TestReconcile_ClosesDiskAlertsOfDeletedProjects(t *testing.T) {
	lab := newDiskLab(t, diskTestOwner)
	paused := &domain.DatabaseInstance{ProjectID: "paused", OrgID: "org", Namespace: "ns-paused", Status: string(domain.StatusPaused)}
	if err := lab.instances.Create(paused); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p1", "paused", "gone"} {
		lab.alerts.AddAlert(domain.Alert{ID: "disk.usage.80-" + id, ProjectID: id, Metric: diskWarnMetric, Severity: diskWarningSeverity,
			Timestamp: &domain.FlexTime{Time: lab.clock}})
	}
	lab.alerts.AddAlert(domain.Alert{ID: "uploads.failing-gone", ProjectID: "gone", Metric: "uploads.failing", Severity: "CRITICAL",
		Timestamp: &domain.FlexTime{Time: lab.clock}})
	lab.notices.ReconcileDisk(context.Background())
	open := map[string]bool{}
	for _, alert := range lab.alerts.GetActiveAlerts() {
		open[alert.ID] = true
	}
	if !open["disk.usage.80-p1"] || open["disk.usage.80-paused"] || open["disk.usage.80-gone"] {
		t.Fatalf("open after reconcile: %v", open)
	}
	if !open["uploads.failing-gone"] {
		t.Fatalf("the disk reconcile closed an uploads alert, which has its own: %v", open)
	}
}

type failingFind struct {
	storage.InstanceStore
}

func (failingFind) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	return nil, errors.New("database down")
}

func TestReconcile_AProjectRecordThatCannotBeReadKeepsItsDiskAlert(t *testing.T) {
	lab := newDiskLab(t, diskTestOwner)
	lab.notices.Disk(context.Background(), lab.inst, 85)
	lab.notices.instances = failingFind{InstanceStore: lab.instances}
	lab.notices.ReconcileDisk(context.Background())
	if got := lab.open(); got[diskWarnMetric] == "" {
		t.Fatalf("an unreadable project record closed its alert: %v", got)
	}
}
