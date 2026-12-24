package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type diskMailSender struct {
	mu       sync.Mutex
	sent     []email.Message
	fail     error
	attempts int
	block    chan struct{}
	// entered, when set, is told each time a send starts, before it waits on block.
	entered chan struct{}
}

func (s *diskMailSender) Send(ctx context.Context, msg email.Message) (string, error) {
	if s.entered != nil {
		s.entered <- struct{}{}
	}
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts++
	if s.fail != nil {
		return "", s.fail
	}
	s.sent = append(s.sent, msg)
	return "id", nil
}

type diskAudience struct {
	recipients []string
	err        error
}

func (a diskAudience) OrgAudience(context.Context, string) (string, []string, error) {
	return "Acme", a.recipients, a.err
}

// memDiskMailLog stands in for the platform database's table of notices already sent and claimed.
type memDiskMailLog struct {
	mu           sync.Mutex
	sent         map[string]bool
	claims       map[string]bool
	fail         bool
	releaseFails bool
	prunes       int
	claimed      int
}

func newMemDiskMailLog() *memDiskMailLog {
	return &memDiskMailLog{sent: map[string]bool{}, claims: map[string]bool{}}
}

func (l *memDiskMailLog) Sent(_ context.Context, ids []string) (map[string]bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail {
		return nil, errors.New("database down")
	}
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = l.sent[id]
	}
	return out, nil
}

func (l *memDiskMailLog) MarkSent(_ context.Context, id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail {
		return errors.New("database down")
	}
	l.sent[id] = true
	return nil
}

func (l *memDiskMailLog) Claim(_ context.Context, id, recipient string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail {
		return false, errors.New("database down")
	}
	key := id + "/" + recipient
	if l.claims[key] {
		return false, nil
	}
	l.claims[key] = true
	l.claimed++
	return true, nil
}

func (l *memDiskMailLog) Release(_ context.Context, id, recipient string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.releaseFails {
		return errors.New("database down")
	}
	delete(l.claims, id+"/"+recipient)
	return nil
}

func (l *memDiskMailLog) Prune(context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prunes++
	return nil
}

func (l *memDiskMailLog) claimCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.claims)
}

type diskLab struct {
	notices   *CustomerDiskNotices
	alerts    *AlertingService
	sender    *diskMailSender
	inst      *domain.DatabaseInstance
	instances storage.InstanceStore
	log       *memDiskMailLog
	audience  diskAudience
	clock     time.Time
}

func newDiskLab(t *testing.T, recipients ...string) *diskLab {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lab := &diskLab{alerts: NewAlertingService(t.TempDir()), sender: &diskMailSender{}, instances: store, log: newMemDiskMailLog(),
		audience: diskAudience{recipients: recipients}, clock: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC),
		inst: &domain.DatabaseInstance{ProjectID: "p1", ProjectName: "Shop", OrgID: "org", Namespace: "ns-p1"}}
	if err := store.Create(lab.inst); err != nil {
		t.Fatal(err)
	}
	lab.notices = lab.newNotices()
	return lab
}

// newNotices is a process over the same database: the alerts and the sent log outlive it.
func (l *diskLab) newNotices() *CustomerDiskNotices { return l.newNoticesOver(l.log) }

// newNoticesOver is the same process over another mail log, such as a real database's.
func (l *diskLab) newNoticesOver(mailLog DiskMailLog) *CustomerDiskNotices {
	n := NewCustomerDiskNotices(l.alerts, l.instances, l.audience, l.sender, mailLog,
		DiskNoticeConfig{From: "no-reply@example.test", StudioURL: "https://studio.example.test/"})
	n.now = func() time.Time { return l.clock }
	return n
}

// pass is one tick of the metrics loop: the reading, then the mail pass.
func (l *diskLab) pass(percent float64) {
	l.notices.Disk(context.Background(), l.inst, percent)
	l.notices.Flush(context.Background())
}

func (l *diskLab) open() map[string]string {
	open := map[string]string{}
	for _, alert := range l.alerts.GetActiveAlertsForProject("p1") {
		open[alert.Metric] = alert.Severity
	}
	return open
}

func (l *diskLab) subjects() []string {
	var out []string
	for _, msg := range l.sender.sent {
		out = append(out, msg.Subject)
	}
	return out
}

// EXC-1060: each level is told once per crossing, to every owner and admin, and shown in Studio.
func TestCustomerDisk_EachLevelIsMailedOncePerCrossing(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test", "admin@example.test")
	for _, percent := range []float64{50, 79.9} {
		lab.pass(percent)
	}
	if len(lab.sender.sent) != 0 || len(lab.open()) != 0 {
		t.Fatalf("told below 80%%: %v %v", lab.subjects(), lab.open())
	}
	for _, percent := range []float64{80, 82, 85, 89.9} {
		lab.pass(percent)
	}
	if got := lab.open(); len(got) != 1 || got["disk.usage.80"] != "WARNING" {
		t.Fatalf("open alerts %v, want the 80%% warning", got)
	}
	if len(lab.sender.sent) != 2 || !strings.Contains(lab.sender.sent[0].Subject, "80%") {
		t.Fatalf("mails %v, want one 80%% mail to each of two people", lab.subjects())
	}
	for _, percent := range []float64{90, 95, 99} {
		lab.pass(percent)
	}
	if got := lab.open(); got["disk.usage.90"] != "CRITICAL" || got["disk.usage.80"] == "" {
		t.Fatalf("open alerts %v, want both levels", got)
	}
	if len(lab.sender.sent) != 4 || !strings.Contains(lab.sender.sent[2].Subject, "90%") {
		t.Fatalf("mails %v, want one more mail each at 90%%", lab.subjects())
	}
}

func TestCustomerDisk_AJumpPastBothLevelsIsOneMailAtTheHigherLevel(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.pass(93)
	if len(lab.sender.sent) != 1 || !strings.Contains(lab.sender.sent[0].Subject, "90%") {
		t.Fatalf("mails %v, want a single 90%% mail", lab.subjects())
	}
	if got := lab.open(); len(got) != 2 {
		t.Fatalf("open alerts %v, want both levels shown", got)
	}
	lab.pass(93)
	if len(lab.sender.sent) != 1 {
		t.Fatalf("the skipped 80%% notice was mailed later: %v", lab.subjects())
	}
}

// A figure hovering around a line must not mail on every crossing: a level closes only five points under it.
func TestCustomerDisk_HysteresisAndANewCrossingMailsAgain(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	for _, percent := range []float64{81, 79, 81, 77, 80} {
		lab.pass(percent)
	}
	if len(lab.sender.sent) != 1 {
		t.Fatalf("flapping around 80%% sent %d mails, want 1", len(lab.sender.sent))
	}
	lab.pass(70)
	if got := lab.open(); len(got) != 0 {
		t.Fatalf("open alerts %v after the disk fell to 70%%", got)
	}
	lab.pass(84)
	if len(lab.sender.sent) != 2 {
		t.Fatalf("a new crossing sent %d mails in all, want 2", len(lab.sender.sent))
	}
}

func TestCustomerDisk_UploadsFailingIsMailedOnceAndClosesWhenTheyWork(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	ctx := context.Background()
	for range 3 {
		lab.notices.Uploads(ctx, lab.inst, UploadsFailing, true)
		lab.notices.Flush(ctx)
	}
	if got := lab.open(); got["uploads.failing"] != "CRITICAL" {
		t.Fatalf("open alerts %v", got)
	}
	if len(lab.sender.sent) != 1 || !strings.Contains(lab.sender.sent[0].TextBody, "Shop") {
		t.Fatalf("mails %v, want one naming the project", lab.subjects())
	}
	lab.notices.Uploads(ctx, lab.inst, UploadsFailing, false)
	if got := lab.open(); len(got) != 0 {
		t.Fatalf("still open: %v", got)
	}
	lab.notices.Uploads(ctx, lab.inst, UploadsFailing, true)
	lab.notices.Flush(ctx)
	if len(lab.sender.sent) != 2 {
		t.Fatalf("a second outage sent %d mails in all, want 2", len(lab.sender.sent))
	}
}

// The retry is by time, not by how often the loop calls: a short outage of the mailer cannot use up the attempts.
func TestCustomerDisk_ARetryWaitsAndSurvivesAMailerOutageOfHours(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test", "admin@example.test")
	ctx := context.Background()
	lab.sender.fail = errors.New("provider down")
	lab.pass(85)
	for range 50 { // fifty calls in the same minute: one attempt only
		lab.notices.Disk(ctx, lab.inst, 85)
		lab.notices.Flush(ctx)
	}
	if got := lab.sender.attempts; got > 2 {
		t.Fatalf("%d send attempts within one minute, want at most one per recipient", got)
	}
	for range 20 { // four hours of passes, each a minute apart... and the provider returns after
		lab.clock = lab.clock.Add(12 * time.Minute)
		lab.notices.Flush(ctx)
	}
	lab.sender.fail = nil
	lab.clock = lab.clock.Add(31 * time.Minute)
	lab.notices.Flush(ctx)
	if len(lab.sender.sent) != 2 {
		t.Fatalf("%d mails after the provider came back, want one per person", len(lab.sender.sent))
	}
	lab.clock = lab.clock.Add(time.Hour)
	lab.notices.Flush(ctx)
	if len(lab.sender.sent) != 2 {
		t.Fatalf("repeated: %d", len(lab.sender.sent))
	}
}

// A queued mail must survive the process that queued it: the new leader sends what was not sent, and
// does not send what was.
func TestCustomerDisk_AMailNotSentIsSentByTheNextProcessAndASentOneIsNot(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	ctx := context.Background()
	lab.sender.fail = errors.New("provider down")
	lab.pass(85)
	lab.sender.fail = nil
	lab.notices = lab.newNotices() // a restart or a new leader
	lab.clock = lab.clock.Add(time.Minute)
	lab.pass(85)
	if len(lab.sender.sent) != 1 {
		t.Fatalf("%d mails after the restart, want the unsent one", len(lab.sender.sent))
	}
	lab.notices = lab.newNotices()
	lab.clock = lab.clock.Add(time.Hour)
	lab.notices.Flush(ctx)
	lab.pass(85)
	if len(lab.sender.sent) != 1 {
		t.Fatalf("%d mails after a second restart, want the same one", len(lab.sender.sent))
	}
}

func TestCustomerDisk_AMailLogThatCannotBeReadSendsNothingAndLosesNothing(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.log.fail = true
	lab.pass(85)
	if len(lab.sender.sent) != 0 {
		t.Fatalf("mailed without knowing what was already sent: %v", lab.subjects())
	}
	lab.log.fail = false
	lab.clock = lab.clock.Add(time.Minute)
	lab.notices.Flush(context.Background())
	if len(lab.sender.sent) != 1 {
		t.Fatalf("%d mails once the log is readable, want 1", len(lab.sender.sent))
	}
}

// A mailer that never answers must not hold the metrics loop: the mail pass runs on its own.
func TestCustomerDisk_AStuckMailerDoesNotHoldTheLoop(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	release := make(chan struct{})
	defer close(release)
	lab.sender.block = release
	lab.notices.Disk(context.Background(), lab.inst, 85)
	done := make(chan struct{})
	go func() {
		lab.notices.FlushAsync(context.Background())
		lab.notices.FlushAsync(context.Background()) // one in flight at a time
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the loop waited on the mailer")
	}
}

// An upload warning closes when the check says the project is no longer failing, and also when the project
// is gone or the check could not look: only a project still failing, or one it could not read, stays.
func TestCustomerDisk_ReconcileClosesWhatNoLongerFailsAndKeepsWhatCouldNotBeRead(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	ctx := context.Background()
	gone := &domain.DatabaseInstance{ProjectID: "gone", OrgID: "org", Namespace: "ns-gone"}
	lab.notices.Uploads(ctx, lab.inst, UploadsFailing, true)
	lab.notices.Uploads(ctx, gone, UploadsFailing, true) // this project is not in the store
	if err := lab.instances.Create(gone); err != nil {
		t.Fatal(err)
	}
	if err := lab.instances.Delete("gone"); err != nil {
		t.Fatal(err)
	}

	lab.notices.Reconcile(ctx, UploadsFailing, map[string]bool{"ns-p1": true})
	if got := lab.open(); got["uploads.failing"] == "" {
		t.Fatalf("a project still failing was closed: %v", got)
	}
	if got := lab.alerts.GetActiveAlertsForProject("gone"); len(got) != 0 {
		t.Fatalf("the deleted project's warning stays: %+v", got)
	}
	lab.notices.Reconcile(ctx, UploadsFailing, map[string]bool{})
	if got := lab.open(); len(got) != 0 {
		t.Fatalf("a project not failing any more stays shown: %v", got)
	}
	lab.notices.Uploads(ctx, lab.inst, UploadsWaiting, true)
	lab.notices.Reconcile(ctx, UploadsFailing, map[string]bool{})
	if got := lab.open(); got["uploads.waiting"] == "" {
		t.Fatalf("reconciling one kind closed the other: %v", got)
	}
}

func TestCustomerDisk_NobodyToTellStillWarnsInStudio(t *testing.T) {
	lab := newDiskLab(t)
	lab.pass(92)
	if len(lab.sender.sent) != 0 || len(lab.open()) != 2 {
		t.Fatalf("mails %v open %v", lab.subjects(), lab.open())
	}
	lab2 := newDiskLab(t, "a@example.test")
	lab2.notices = NewCustomerDiskNotices(lab2.alerts, lab2.instances, nil, nil, nil, DiskNoticeConfig{})
	lab2.pass(92) // no mailer wired: no panic, the warning stands
	if len(lab2.open()) != 2 {
		t.Fatalf("open %v", lab2.open())
	}
}

func TestCustomerDisk_TheMailNamesTheProjectTheDiskAndTheWayOut(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.pass(91)
	body := lab.sender.sent[0].TextBody
	for _, want := range []string{"Shop", "over 90%", "https://studio.example.test/project/p1", "waiting"} {
		if !strings.Contains(body, want) {
			t.Errorf("mail lacks %q:\n%s", want, body)
		}
	}
	if lab.sender.sent[0].IdempotencyKey == "" || lab.sender.sent[0].From != "no-reply@example.test" {
		t.Errorf("mail %+v", lab.sender.sent[0])
	}
}

// EXC-1060: the metrics loop hands every reading of a running database's disk to the notices, so the
// customer is told at 80% with no new loop or reader: the figure is the one Studio's Disk card shows.
func TestSampleAllTellsTheCustomerWhenTheirDiskFillsUp(t *testing.T) {
	inst := &domain.DatabaseInstance{ProjectID: "pg", OrgID: "org", ProjectName: "Shop", Namespace: "org-pg", Status: "ACTIVE",
		DBType: domain.PostgreSQL, Tier: domain.Free, DeploymentMode: domain.ModeK8s, DatabaseName: "app"}
	used := "8912896" // 8.5 GiB of 10
	svc, _ := newDiskMetricsService(t, inst, func(_ string, cmd []string) (string, error) {
		if cmd[0] == "df" {
			return dfOutput("10485760", used), nil
		}
		return diskTestExporter, nil
	}, "pg-postgres-1")
	alerts := NewAlertingService(t.TempDir())
	alerts.SetStore(newFakeAlertStore())
	svc.SetHistory(&fakeMetricsHistory{}, alerts)
	sender := &diskMailSender{}
	svc.SetDiskNotices(NewCustomerDiskNotices(alerts, svc.store, diskAudience{recipients: []string{"owner@example.test"}}, sender, newMemDiskMailLog(), DiskNoticeConfig{}))

	svc.SampleAll(context.Background())
	svc.SampleAll(context.Background())
	// The mail pass runs beside the loop, so it is waited for.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		sender.mu.Lock()
		sent := len(sender.sent)
		sender.mu.Unlock()
		if sent > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if len(sender.sent) != 1 {
		t.Fatalf("%d mails after two samples at 85%%, want one", len(sender.sent))
	}
	if open := alerts.GetActiveAlertsForProject("pg"); len(open) != 1 || open[0].Metric != "disk.usage.80" {
		t.Fatalf("open alerts %+v", open)
	}
}

func TestCustomerDisk_AMySQLDiskNamesItsChangeLogsNotWAL(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.inst.DBType = domain.MySQL
	if err := lab.instances.Update(lab.inst); err != nil {
		t.Fatal(err)
	}
	lab.pass(85)
	if body := lab.sender.sent[0].TextBody; !strings.Contains(body, "change logs") || strings.Contains(body, "uploaded") {
		t.Fatalf("mail:\n%s", body)
	}
}

// EXC-1146: an alert named for 80% never says another figure: the reading may be 81%, the line the customer knows is 80%.
func TestCustomerDisk_TheMessageNamesTheLineNotTheReading(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.pass(81)
	open := lab.alerts.GetActiveAlertsForProject("p1")
	if len(open) != 1 || !strings.Contains(open[0].Message, "over 80% full") || strings.Contains(open[0].Message, "81") {
		t.Fatalf("alert %+v, want it to say over 80%% and not 81", open)
	}
	body := lab.sender.sent[0].TextBody
	if !strings.Contains(body, "over 80% full") || strings.Contains(body, "81%") {
		t.Fatalf("mail says:\n%s", body)
	}
}
