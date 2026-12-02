package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/abusetriage"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// triageMailSender is the only sender these tests use: nothing here reaches a provider.
type triageMailSender struct {
	sent []email.Message
	err  error
}

func (s *triageMailSender) Send(_ context.Context, msg email.Message) (string, error) {
	s.sent = append(s.sent, msg)
	return "id", s.err
}

type fixedAdmins struct {
	addresses []string
	err       error
}

func (a fixedAdmins) PlatformAdminEmails(context.Context) ([]string, error) {
	return a.addresses, a.err
}

func newTriageMailer(sender email.Sender, admins fixedAdmins) *triageMailer {
	return &triageMailer{admins: admins, sender: sender, from: "noreply@example.test", fromName: "Excalibase", studioURL: "https://studio.example.test"}
}

func TestTriageMail_GoesToEveryAdminWithNoValuesInIt(t *testing.T) {
	sender := &triageMailSender{}
	mailer := newTriageMailer(sender, fixedAdmins{addresses: []string{"owner@example.test", "second@example.test"}})
	if err := mailer.HighSeverity(context.Background(), abusetriage.Finding{ReviewID: 4242, ReportID: 99, Signal: "relay_symmetry", Family: "vless-ws"}); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 || len(sender.sent[0].To) != 2 {
		t.Fatalf("sent %+v", sender.sent)
	}
	msg := sender.sent[0]
	body := msg.Subject + msg.TextBody + msg.HTMLBody
	for _, want := range []string{"relay_symmetry", "vless-ws", "https://studio.example.test"} {
		if !strings.Contains(body, want) {
			t.Errorf("the mail lacks %q", want)
		}
	}
	for _, forbidden := range []string{"4242", "owner@example.test", "second@example.test"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("the mail carries %q", forbidden)
		}
	}
	if msg.IdempotencyKey != "triage-high-99" {
		t.Errorf("one key per report, so a re-triage of the same review is not swallowed: %q", msg.IdempotencyKey)
	}
}

func TestTriageMail_RefusesWhatItCannotSendSafely(t *testing.T) {
	finding := abusetriage.Finding{ReviewID: 1, Signal: "relay_symmetry", Family: "vless-ws"}
	if err := newTriageMailer(&triageMailSender{}, fixedAdmins{}).HighSeverity(context.Background(), finding); err == nil {
		t.Error("no admin address is an error, never a silent drop")
	}
	if err := newTriageMailer(&triageMailSender{}, fixedAdmins{err: errors.New("db down")}).HighSeverity(context.Background(), finding); err == nil {
		t.Error("an unreadable admin list is an error")
	}
	failing := &triageMailSender{err: errors.New("provider down")}
	if err := newTriageMailer(failing, fixedAdmins{addresses: []string{"a@example.test"}}).HighSeverity(context.Background(), finding); err == nil {
		t.Error("a failed send is an error")
	}
}

func TestTriageMail_ASignalOrFamilyOutsideTheKnownWordsIsNotPutInTheMail(t *testing.T) {
	sender := &triageMailSender{}
	mailer := newTriageMailer(sender, fixedAdmins{addresses: []string{"a@example.test"}})
	finding := abusetriage.Finding{ReviewID: 1, Signal: "<b>x</b> secret-value", Family: "owner@example.test"}
	if err := mailer.HighSeverity(context.Background(), finding); err != nil {
		t.Fatal(err)
	}
	body := sender.sent[0].Subject + sender.sent[0].TextBody + sender.sent[0].HTMLBody
	if strings.Contains(body, "secret-value") || strings.Contains(body, "owner@example.test") || strings.Contains(body, "<b>") {
		t.Fatalf("free text reached the mail: %s", body)
	}
}

func TestNewAbuseTriageMailer_NeedsAConfiguredSenderAndUsers(t *testing.T) {
	if triageMailerOf(config.AppConfig{}, struct{}{}, &triageMailSender{}) != nil {
		t.Error("a store without users mails nothing")
	}
	if triageMailerOf(config.AppConfig{}, (*pgstore.Store)(nil), email.NewNoopSender()) != nil {
		t.Error("an unconfigured sender mails nothing")
	}
	if triageMailerOf(config.AppConfig{}, (*pgstore.Store)(nil), &triageMailSender{}) == nil {
		t.Error("users and a configured sender mail")
	}
}
