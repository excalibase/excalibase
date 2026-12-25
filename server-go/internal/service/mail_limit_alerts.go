package service

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	mailLimitMetric         = "mail.budget."
	platformMailLimitMetric = "mail.budget.platform."
)

// mailKindNames are the kinds as a message names them.
var mailKindNames = map[string]string{domain.MailVerify: "verification", domain.MailReset: "password-reset"}

// MailLimitAlerts records that a daily limit on verification or
// password-reset mail is reached: one open alert per project and kind, shown on
// its Alerts page, and one for each platform limit. Staff are told when an
// alert opens, not for each refused mail.
type MailLimitAlerts struct {
	alerts   *AlertingService
	notifier AlertNotifier
}

// NewMailLimitAlerts wires MailLimitAlerts; a nil notifier only records.
func NewMailLimitAlerts(alerts *AlertingService, notifier AlertNotifier) *MailLimitAlerts {
	return &MailLimitAlerts{alerts: alerts, notifier: notifier}
}

func (m *MailLimitAlerts) track(ctx context.Context, projectID, metric, message string) {
	change := m.alerts.Track(projectID, metric, message != "", func() domain.Alert {
		return domain.Alert{
			ID:       fmt.Sprintf(diskAlertIDFormat, metric, projectID, m.alerts.now().Unix()/60),
			Severity: alertSeverityWarning,
			Message:  message,
		}
	})
	if m.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		m.notifier.Notify(ctx, change)
	}
}

// ProjectLimitReached tells the project its limit is used up.
func (m *MailLimitAlerts) ProjectLimitReached(ctx context.Context, limit domain.MailLimit) {
	whose := "This project"
	if limit.Organisation {
		whose = "This project's organisation"
	}
	kind := mailKindNames[limit.Kind]
	message := fmt.Sprintf("%s reached its limit of %d %s emails in 24 hours, so new ones are not being sent. "+
		"Sending resumes as earlier emails become more than 24 hours old; your users can then ask again. "+
		"To send these emails with your own provider instead, turn on the Send email hook in the project's auth settings.",
		whose, limit.Limit, kind)
	if !limit.Paid {
		message += " Paid plans have a higher limit."
	}
	m.track(ctx, limit.ProjectID, mailLimitMetric+limit.Kind, message)
}

// PlatformLimitReached tells staff a shared limit is used up, and the project,
// when one is named, why its mail was not sent.
func (m *MailLimitAlerts) PlatformLimitReached(ctx context.Context, limit domain.MailLimit) {
	kind := mailKindNames[limit.Kind]
	if limit.ProjectID != "" {
		m.track(ctx, limit.ProjectID, mailLimitMetric+limit.Kind, fmt.Sprintf(
			"Excalibase's shared daily limit of %s emails is reached, so new ones from this project are not being sent for now. "+
				"Our team has been told.", kind))
	}
	m.track(ctx, "", platformMailLimitMetric+limit.Kind, fmt.Sprintf(
		"The shared daily limit of %d project %s emails is reached.", limit.Limit, kind))
}

// ProjectRecovered closes the project's alert.
func (m *MailLimitAlerts) ProjectRecovered(ctx context.Context, kind, projectID string) {
	m.track(ctx, projectID, mailLimitMetric+kind, "")
}

// PlatformRecovered closes the platform's alert.
func (m *MailLimitAlerts) PlatformRecovered(ctx context.Context, kind string) {
	m.track(ctx, "", platformMailLimitMetric+kind, "")
}
