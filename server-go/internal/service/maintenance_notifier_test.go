package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
)

func maintenanceNotifier(sender email.Sender, users map[string]*domain.User) *MaintenanceEmail {
	return NewMaintenanceEmail(MaintenanceEmailConfig{
		Users: &fakeUserStore{users: users}, Sender: sender, ProductName: "Excalibase", DashboardURL: "https://app.example.com",
	})
}

func finishedRun(status, errText string) domain.MaintenanceUpdate {
	at := time.Date(2026, 11, 29, 2, 40, 0, 0, time.UTC)
	return domain.MaintenanceUpdate{ID: "mu-1", ProjectID: "proj_1", Major: "17", Status: status, Error: errText,
		FromImage: "registry.example/pg:17@sha256:aaaaaaaaaaaaaaaaaaaa", ToImage: "registry.example/pg:17@sha256:bbbbbbbbbbbbbbbbbbbb", FinishedAt: &at}
}

func TestMaintenanceEmail_TellsTheOwnerWhatChanged(t *testing.T) {
	sender := &captureSender{}
	notifier := maintenanceNotifier(sender, map[string]*domain.User{"u1": {ID: "u1", Email: "owner@example.com"}})

	if err := notifier.NotifyMaintenance(context.Background(), idleInstance(), finishedRun(domain.MaintenanceCompleted, "")); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 || sender.sent[0].To[0] != "owner@example.com" {
		t.Fatalf("sent = %+v", sender.sent)
	}
	msg := sender.sent[0]
	for _, want := range []string{"Shop API", "17", "aaaaaaaaaaaa", "bbbbbbbbbbbb"} {
		if !strings.Contains(msg.Subject+msg.TextBody+msg.HTMLBody, want) {
			t.Errorf("message does not mention %q: %s", want, msg.Subject)
		}
	}
}

func TestMaintenanceEmail_ARollbackSaysWhyInFixedWording(t *testing.T) {
	sender := &captureSender{}
	notifier := maintenanceNotifier(sender, map[string]*domain.User{"u1": {ID: "u1", Email: "owner@example.com"}})
	run := finishedRun(domain.MaintenanceRolledBack, maintenanceRolledBackPublic)
	if err := notifier.NotifyMaintenance(context.Background(), idleInstance(), run); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sender.sent[0].TextBody+sender.sent[0].HTMLBody, "previous image was put back") {
		t.Fatal("the owner is not told the update was rolled back")
	}
}

func TestMaintenanceEmail_NoChannelOrNoOwnerEmailIsReported(t *testing.T) {
	if err := maintenanceNotifier(nil, nil).NotifyMaintenance(context.Background(), idleInstance(), finishedRun(domain.MaintenanceCompleted, "")); !errors.Is(err, email.ErrNotConfigured) {
		t.Fatalf("no sender: %v", err)
	}
	noEmail := maintenanceNotifier(&captureSender{}, map[string]*domain.User{"u1": {ID: "u1"}})
	if err := noEmail.NotifyMaintenance(context.Background(), idleInstance(), finishedRun(domain.MaintenanceCompleted, "")); err == nil {
		t.Fatal("an owner without an address was reported as mailed")
	}
}
