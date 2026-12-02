package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/abusetriage"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// triageMailer mails the platform admins at once when the triage agent judges a review likely abuse with
// high confidence (EXC-756), through the platform's own mailer. The mail names the signal and the family
// from fixed word lists and links the console; it never carries a name, an id, an address or a value.
type triageMailer struct {
	admins    service.AdminEmailLister
	sender    email.Sender
	from      string
	fromName  string
	studioURL string
}

// triageMailerOf is nil when the store keeps no users or no mailer is configured.
func triageMailerOf(cfg config.AppConfig, store any, sender email.Sender) *triageMailer {
	users, ok := store.(storage.UserStore)
	if !ok || !email.Configured(sender) {
		return nil
	}
	return &triageMailer{admins: service.PlatformAdminEmails{Users: users}, sender: sender, from: cfg.EmailFromAddress, fromName: cfg.EmailFromName, studioURL: cfg.StudioURL}
}

var knownSignals = map[string]bool{
	behaviour.SignalSustainedEgress: true, behaviour.SignalRelaySymmetry: true, behaviour.SignalRelayDay: true,
	behaviour.SignalVolumeDaily: true, behaviour.SignalCodeInEnv: true, behaviour.SignalMonthlyEgressCap: true,
}

func (m *triageMailer) HighSeverity(ctx context.Context, finding abusetriage.Finding) error {
	to, err := m.admins.PlatformAdminEmails(ctx)
	if err != nil {
		return fmt.Errorf("read admin addresses: %w", err)
	}
	if len(to) == 0 {
		return errors.New("no verified platform admin address to mail")
	}
	signal, family := word(finding.Signal, knownSignals), word(finding.Family, abusetriage.Families())
	text := fmt.Sprintf("The triage agent judged a behaviour review likely abuse with high confidence.\n\nSignal: %s\nFamily: %s\n\nOpen the admin console to read it and decide: %s/admin\n\nThe agent only suggests; nothing was stopped or changed.\n",
		signal, family, strings.TrimRight(m.studioURL, "/"))
	_, err = m.sender.Send(ctx, email.Message{
		To: to, From: m.from, FromName: m.fromName, Subject: "Likely abuse found by the triage agent",
		TextBody: text, HTMLBody: "<pre>" + html.EscapeString(text) + "</pre>",
		Tags:           map[string]string{"template": "triage_high_severity"},
		IdempotencyKey: fmt.Sprintf("triage-high-%d", finding.ReportID),
	})
	if err != nil {
		return fmt.Errorf("send triage mail: %w", err)
	}
	return nil
}

// word is the text when it is one of the known words, else "unknown": free text never reaches the mail.
func word(text string, known map[string]bool) string {
	if known[text] {
		return text
	}
	return "unknown"
}
