package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
)

type diskMailSender struct {
	mu   sync.Mutex
	sent []email.Message
	fail error
}

func (s *diskMailSender) Send(_ context.Context, msg email.Message) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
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

type diskLab struct {
	notices *CustomerDiskNotices
	alerts  *AlertingService
	sender  *diskMailSender
	inst    *domain.DatabaseInstance
}

func newDiskLab(t *testing.T, recipients ...string) *diskLab {
	t.Helper()
	lab := &diskLab{alerts: NewAlertingService(t.TempDir()), sender: &diskMailSender{},
		inst: &domain.DatabaseInstance{ProjectID: "p1", ProjectName: "Shop", OrgID: "org"}}
	lab.notices = NewCustomerDiskNotices(lab.alerts, diskAudience{recipients: recipients}, lab.sender,
		DiskNoticeConfig{From: "no-reply@example.test", StudioURL: "https://studio.example.test/"})
	return lab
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
	ctx := context.Background()
	for _, percent := range []float64{50, 79.9} {
		lab.notices.Disk(ctx, lab.inst, percent)
	}
	if len(lab.sender.sent) != 0 || len(lab.open()) != 0 {
		t.Fatalf("told below 80%%: %v %v", lab.subjects(), lab.open())
	}
	for _, percent := range []float64{80, 82, 85, 89.9} {
		lab.notices.Disk(ctx, lab.inst, percent)
	}
	if got := lab.open(); len(got) != 1 || got["disk.usage.80"] != "WARNING" {
		t.Fatalf("open alerts %v, want the 80%% warning", got)
	}
	if len(lab.sender.sent) != 2 || !strings.Contains(lab.sender.sent[0].Subject, "80%") {
		t.Fatalf("mails %v, want one 80%% mail to each of two people", lab.subjects())
	}
	for _, percent := range []float64{90, 95, 99} {
		lab.notices.Disk(ctx, lab.inst, percent)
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
	lab.notices.Disk(context.Background(), lab.inst, 93)
	if len(lab.sender.sent) != 1 || !strings.Contains(lab.sender.sent[0].Subject, "90%") {
		t.Fatalf("mails %v, want a single 90%% mail", lab.subjects())
	}
	if got := lab.open(); len(got) != 2 {
		t.Fatalf("open alerts %v, want both levels shown", got)
	}
}

// A figure hovering around a line must not mail on every crossing: a level closes only five points under it.
func TestCustomerDisk_HysteresisAndANewCrossingMailsAgain(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	ctx := context.Background()
	for _, percent := range []float64{81, 79, 81, 77, 80} {
		lab.notices.Disk(ctx, lab.inst, percent)
	}
	if len(lab.sender.sent) != 1 {
		t.Fatalf("flapping around 80%% sent %d mails, want 1", len(lab.sender.sent))
	}
	lab.notices.Disk(ctx, lab.inst, 70)
	if got := lab.open(); len(got) != 0 {
		t.Fatalf("open alerts %v after the disk fell to 70%%", got)
	}
	lab.notices.Disk(ctx, lab.inst, 84)
	if len(lab.sender.sent) != 2 {
		t.Fatalf("a new crossing sent %d mails in all, want 2", len(lab.sender.sent))
	}
}

func TestCustomerDisk_UploadsFailingIsMailedOnceAndClosesWhenTheyWork(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	ctx := context.Background()
	for range 3 {
		lab.notices.Uploads(ctx, lab.inst, UploadsFailing, true)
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
	if len(lab.sender.sent) != 2 {
		t.Fatalf("a second outage sent %d mails in all, want 2", len(lab.sender.sent))
	}
}

func TestCustomerDisk_AMailThatFailsIsRetriedAndThenNotRepeated(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test", "admin@example.test")
	ctx := context.Background()
	lab.sender.fail = errors.New("provider down")
	lab.notices.Disk(ctx, lab.inst, 85)
	if got := lab.open(); got["disk.usage.80"] == "" {
		t.Fatalf("the Studio warning waits for no mail: %v", got)
	}
	lab.sender.fail = nil
	lab.notices.Disk(ctx, lab.inst, 85)
	lab.notices.Disk(ctx, lab.inst, 85)
	if len(lab.sender.sent) != 2 {
		t.Fatalf("%d mails after the provider came back, want one per person", len(lab.sender.sent))
	}
}

func TestCustomerDisk_NobodyToTellStillWarnsInStudio(t *testing.T) {
	lab := newDiskLab(t)
	lab.notices.Disk(context.Background(), lab.inst, 92)
	if len(lab.sender.sent) != 0 || len(lab.open()) != 2 {
		t.Fatalf("mails %v open %v", lab.subjects(), lab.open())
	}
	lab2 := newDiskLab(t, "a@example.test")
	lab2.notices = NewCustomerDiskNotices(lab2.alerts, nil, nil, DiskNoticeConfig{})
	lab2.notices.Disk(context.Background(), lab2.inst, 92) // no mailer wired: no panic, the warning stands
	if len(lab2.open()) != 2 {
		t.Fatalf("open %v", lab2.open())
	}
}

func TestCustomerDisk_TheMailNamesTheProjectTheDiskAndTheWayOut(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.notices.Disk(context.Background(), lab.inst, 91)
	body := lab.sender.sent[0].TextBody
	for _, want := range []string{"Shop", "91%", "https://studio.example.test/project/p1", "waiting"} {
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
	svc.SetDiskNotices(NewCustomerDiskNotices(alerts, diskAudience{recipients: []string{"owner@example.test"}}, sender, DiskNoticeConfig{}))

	svc.SampleAll(context.Background())
	svc.SampleAll(context.Background())
	if len(sender.sent) != 1 {
		t.Fatalf("%d mails after two samples at 85%%, want one", len(sender.sent))
	}
	if open := alerts.GetActiveAlertsForProject("pg"); len(open) != 1 || open[0].Metric != "disk.usage.80" {
		t.Fatalf("open alerts %+v", open)
	}
}

func TestCustomerDisk_AMySQLDiskNamesItsBinaryLogsNotWAL(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.inst.DBType = domain.MySQL
	lab.notices.Disk(context.Background(), lab.inst, 85)
	if body := lab.sender.sent[0].TextBody; !strings.Contains(body, "binary logs") || strings.Contains(body, "uploaded") {
		t.Fatalf("mail:\n%s", body)
	}
}
