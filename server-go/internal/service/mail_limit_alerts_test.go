package service

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type mailAlertChanges struct{ raised, resolved int }

func (c *mailAlertChanges) Notify(_ context.Context, change AlertChange) {
	if change.Raised != nil {
		c.raised++
	}
	if change.Resolved != nil {
		c.resolved++
	}
}

func TestMailLimitAlerts_OneAlertForManyRefusals(t *testing.T) {
	alerts := NewAlertingService(filepath.Join(t.TempDir(), "alerts.json"))
	told := &mailAlertChanges{}
	mail := NewMailLimitAlerts(alerts, told)
	ctx := context.Background()
	for range 5 {
		mail.ProjectLimitReached(ctx, domain.MailLimit{Kind: domain.MailReset, ProjectID: "proj_a", Limit: 100})
	}
	open := alerts.GetActiveAlertsForProject("proj_a")
	if len(open) != 1 || told.raised != 1 || open[0].Metric != "mail.budget.reset" {
		t.Fatalf("open = %+v, told %d", open, told.raised)
	}
	for _, words := range []string{"This project reached", "100 password-reset emails", "Paid plans", "Send email hook"} {
		if !strings.Contains(open[0].Message, words) {
			t.Errorf("message lacks %q: %s", words, open[0].Message)
		}
	}
	mail.ProjectRecovered(ctx, domain.MailReset, "proj_a")
	if len(alerts.GetActiveAlertsForProject("proj_a")) != 0 || told.resolved != 1 {
		t.Fatal("the alert stayed open")
	}
}

func TestMailLimitAlerts_PaidOrganisationLimit(t *testing.T) {
	alerts := NewAlertingService(filepath.Join(t.TempDir(), "alerts.json"))
	NewMailLimitAlerts(alerts, nil).ProjectLimitReached(context.Background(),
		domain.MailLimit{Kind: domain.MailVerify, ProjectID: "proj_p", Limit: 1000, Paid: true, Organisation: true})
	open := alerts.GetActiveAlertsForProject("proj_p")
	if len(open) != 1 || strings.Contains(open[0].Message, "Paid plans") ||
		!strings.Contains(open[0].Message, "This project's organisation reached its limit of 1000 verification emails") {
		t.Fatalf("open = %+v", open)
	}
}

func TestMailLimitAlerts_PlatformLimitTellsTheProjectAndStaff(t *testing.T) {
	alerts := NewAlertingService(filepath.Join(t.TempDir(), "alerts.json"))
	told := &mailAlertChanges{}
	mail := NewMailLimitAlerts(alerts, told)
	ctx := context.Background()
	mail.PlatformLimitReached(ctx, domain.MailLimit{Kind: domain.MailVerify, ProjectID: "proj_a", Limit: 1000})
	mail.PlatformLimitReached(ctx, domain.MailLimit{Kind: domain.MailVerify, ProjectID: "proj_a", Limit: 1000})
	// A mail that still went out under the floor tells staff only.
	mail.PlatformLimitReached(ctx, domain.MailLimit{Kind: domain.MailReset, Limit: 500})
	if len(alerts.GetActiveAlertsForProject("proj_a")) != 1 {
		t.Fatal("the project was not told once")
	}
	open, err := alerts.OpenPlatformMetrics(ctx)
	if err != nil || !open["mail.budget.platform.verify"] || !open["mail.budget.platform.reset"] || told.raised != 3 {
		t.Fatalf("open = %v %v, told %d", open, err, told.raised)
	}
	mail.PlatformRecovered(ctx, domain.MailVerify)
	if open, _ := alerts.OpenPlatformMetrics(ctx); open["mail.budget.platform.verify"] || !open["mail.budget.platform.reset"] {
		t.Fatalf("after one kind recovered: %v", open)
	}
}
