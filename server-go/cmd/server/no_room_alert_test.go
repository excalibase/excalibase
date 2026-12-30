package main

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/service"
)

type heardAlerts struct {
	mu     sync.Mutex
	raised []domain.Alert
}

func (h *heardAlerts) Notify(_ context.Context, change service.AlertChange) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if change.Raised != nil {
		h.raised = append(h.raised, *change.Raised)
	}
}

func (h *heardAlerts) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.raised)
}

const askedCopies = "3 copies of a database on the standard plan"

// EXC-1376: staff hear once of a size there is no room for, however often it is asked for.
func TestAHundredRefusalsRaiseOneAlert(t *testing.T) {
	alerts, mail := service.NewAlertingService(t.TempDir()), &heardAlerts{}
	report := newNoRoomAlerts(alerts, mail)
	var wait sync.WaitGroup
	for range 100 {
		wait.Add(1)
		go func() { defer wait.Done(); report.change(askedCopies, true) }()
	}
	wait.Wait()
	report.change(askedCopies, true)

	open := alerts.GetActiveAlerts()
	if len(open) != 1 || mail.count() != 1 || open[0].ProjectID != "" || open[0].Severity != severityCritical {
		t.Fatalf("open %+v, mails %d", open, mail.count())
	}
	if !strings.Contains(open[0].Message, askedCopies) {
		t.Errorf("message %q does not say what was asked for", open[0].Message)
	}
}

func TestTheNoRoomAlertClosesWhenTheSameAskIsAdmitted(t *testing.T) {
	alerts, mail := service.NewAlertingService(t.TempDir()), &heardAlerts{}
	report := newNoRoomAlerts(alerts, mail)
	now := time.Now()
	report.now = func() time.Time { return now }
	report.change(askedCopies, true)

	report.change("a new database on the free plan", false)
	if len(alerts.GetActiveAlerts()) != 1 {
		t.Fatal("another size closed the alert")
	}
	report.change(askedCopies, false)
	if open := alerts.GetActiveAlerts(); len(open) != 0 {
		t.Fatalf("still open %+v", open)
	}
	// Refused again straight away: the refusal stands, so the alert is open again.
	now = now.Add(time.Second)
	report.change(askedCopies, true)
	if mail.count() != 2 || len(alerts.GetActiveAlerts()) != 1 {
		t.Fatalf("mails %d, open %+v", mail.count(), alerts.GetActiveAlerts())
	}
}

type brokenAlertStore struct{ block chan struct{} }

func (b brokenAlertStore) wait() error {
	if b.block != nil {
		<-b.block
	}
	return errors.New("the alert table is down")
}
func (b brokenAlertStore) SaveAlert(context.Context, *domain.Alert) error { return b.wait() }
func (b brokenAlertStore) GetActiveAlerts(context.Context) ([]domain.Alert, error) {
	return nil, b.wait()
}
func (b brokenAlertStore) GetActiveAlertsForProject(context.Context, string) ([]domain.Alert, error) {
	return nil, b.wait()
}
func (b brokenAlertStore) GetAlertHistory(context.Context, int) ([]domain.Alert, error) {
	return nil, b.wait()
}

func TestTheNoRoomAlertStillMailsOnceWhenTheTableCannotBeUsed(t *testing.T) {
	alerts, mail := service.NewAlertingService(t.TempDir()), &heardAlerts{}
	alerts.SetStore(brokenAlertStore{})
	report := newNoRoomAlerts(alerts, mail)
	for range 100 {
		report.change(askedCopies, true)
	}
	report.change(askedCopies, false)
	if mail.count() != 1 {
		t.Fatalf("%d mails, want 1", mail.count())
	}
}

func TestAHungNoRoomReportDoesNotHoldTheRefusal(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	block := make(chan struct{})
	defer close(block)
	alerts.SetStore(brokenAlertStore{block: block})
	report := newNoRoomAlerts(alerts, nil)
	done := make(chan struct{})
	go func() {
		report.report(askedCopies, true)
		report.report(askedCopies, true)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the refusal waited for the alert")
	}
}

func TestTheServerReportsNoRoom(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), "\twatchNoRoom(provSvc, alertSvc, ") {
		t.Error("main.go no longer alerts staff when there is no room")
	}
}

func TestARestartRaisesNoSecondNoRoomAlert(t *testing.T) {
	alerts, mail := service.NewAlertingService(t.TempDir()), &heardAlerts{}
	newNoRoomAlerts(alerts, mail).change(askedCopies, true)
	newNoRoomAlerts(alerts, mail).change(askedCopies, true)
	if mail.count() != 1 || len(alerts.GetActiveAlerts()) != 1 {
		t.Fatalf("mails %d, open %+v", mail.count(), alerts.GetActiveAlerts())
	}
}

type countedSender struct{ sent int }

func (s *countedSender) Send(context.Context, email.Message) (string, error) {
	s.sent++
	return "", nil
}

type roomAdmins struct{}

func (roomAdmins) PlatformAdminEmails(context.Context) ([]string, error) {
	return []string{"a@example.test"}, nil
}

// Refused, admitted before the mail leaves, refused again: staff see the alert and get one mail.
func TestARefusalAfterAnAdmissionIsStillHeard(t *testing.T) {
	alerts, sender := service.NewAlertingService(t.TempDir()), &countedSender{}
	var flush []func()
	mail := service.NewAdminAlertMail(service.AdminAlertMailConfig{Admins: roomAdmins{}, Sender: sender, From: "x@example.test",
		Batch: alertMailBatch, Schedule: func(_ time.Duration, f func()) { flush = append(flush, f) }, OpenAlerts: alerts.OpenAlertKeys})
	report := newNoRoomAlerts(alerts, mail)
	report.change(askedCopies, true)
	report.change(askedCopies, false)
	report.change(askedCopies, true)
	for _, f := range flush {
		f()
	}
	if len(alerts.GetActiveAlerts()) != 1 || sender.sent != 1 {
		t.Errorf("open %d, mails %d", len(alerts.GetActiveAlerts()), sender.sent)
	}
}

// hungSave reads fine; its save waits until released.
type hungSave struct{ brokenAlertStore }

func (hungSave) GetActiveAlerts(context.Context) ([]domain.Alert, error) { return nil, nil }

func TestAHungSaveDoesNotPileUp(t *testing.T) {
	alerts, block := service.NewAlertingService(t.TempDir()), make(chan struct{})
	defer close(block)
	alerts.SetStore(hungSave{brokenAlertStore{block: block}})
	report := newNoRoomAlerts(alerts, nil)
	before := runtime.NumGoroutine()
	for range 500 {
		report.report(askedCopies, true)
		report.report("a new database on the free plan", false)
	}
	time.Sleep(300 * time.Millisecond)
	if grown := runtime.NumGoroutine() - before; grown > 50 {
		t.Errorf("%d goroutines wait for one hung save", grown)
	}
}

// What is reported while the reporter is busy is not lost, and the last word on a size wins.
func TestReportsMadeWhileBusyAreAllHandled(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	report := newNoRoomAlerts(alerts, nil)
	report.mu.Lock() // the worker waits inside its first report
	report.report("first", true)
	report.report("second", false)
	report.report("second", true)
	report.report("third", true)
	report.report("third", false)
	report.mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for len(alerts.GetActiveAlerts()) != 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	open := map[string]bool{}
	for _, alert := range alerts.GetActiveAlerts() {
		open[alert.Metric] = true
	}
	if len(open) != 2 || !open[noRoomMetric+"first"] || !open[noRoomMetric+"second"] {
		t.Errorf("open %v", open)
	}
}

// oneReadStore answers the first read with an open alert; every later read and every save hang until ctx ends.
type oneReadStore struct {
	brokenAlertStore
	open    []domain.Alert
	reads   atomic.Int32
	limited atomic.Int32
}

func (s *oneReadStore) read() ([]domain.Alert, error) {
	if s.reads.Add(1) == 1 {
		return s.open, nil
	}
	return nil, s.wait()
}
func (s *oneReadStore) GetActiveAlerts(context.Context) ([]domain.Alert, error) { return s.read() }
func (s *oneReadStore) GetActiveAlertsForProject(context.Context, string) ([]domain.Alert, error) {
	return s.read()
}
func (s *oneReadStore) SaveAlert(ctx context.Context, _ *domain.Alert) error {
	if _, ok := ctx.Deadline(); ok {
		s.limited.Add(1)
	}
	return nil
}

// Closing the alert must not read the table a second time, without a limit: later refusals wait behind it.
func TestAnAdmissionClosesTheAlertWithOneReadAndALimitedSave(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	store := &oneReadStore{brokenAlertStore: brokenAlertStore{block: block},
		open: []domain.Alert{{ID: "a1", Metric: noRoomMetric + askedCopies}}}
	alerts := service.NewAlertingService(t.TempDir())
	alerts.SetStore(store)
	done := make(chan struct{})
	go func() {
		newNoRoomAlerts(alerts, nil).change(askedCopies, false)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the admission waits for a second read")
	}
	if store.limited.Load() != 1 {
		t.Errorf("saves with a limit: %d, want 1", store.limited.Load())
	}
}
