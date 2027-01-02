package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

type fixedAudience struct {
	name       string
	recipients []string
	err        error
	asked      []string
}

func (a *fixedAudience) OrgAudience(_ context.Context, orgID string) (string, []string, error) {
	a.asked = append(a.asked, orgID)
	return a.name, a.recipients, a.err
}

// memoryThrottle is the throttle's rule on a map, standing in for the table.
type memoryThrottle struct {
	last map[string]time.Time
	now  func() time.Time
	err  error
}

func (t *memoryThrottle) Claim(_ context.Context, orgID string, every time.Duration) (bool, error) {
	if t.err != nil {
		return false, t.err
	}
	if last, ok := t.last[orgID]; ok && t.now().Sub(last) < every {
		return false, nil
	}
	t.last[orgID] = t.now()
	return true, nil
}

func (t *memoryThrottle) Release(_ context.Context, orgID string) error {
	delete(t.last, orgID)
	return nil
}

type overBudgetFixture struct {
	throttle *memoryThrottle
	mail     *OverBudgetMail
	sent     *sentMail
	audience *fixedAudience
	clock    *time.Time
}

func newOverBudgetFixture() *overBudgetFixture {
	sent := &sentMail{}
	audience := &fixedAudience{name: "Acme", recipients: []string{"owner@example.test", "admin@example.test"}}
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	throttle := &memoryThrottle{last: map[string]time.Time{}, now: clock}
	mail := NewOverBudgetMail(sent, audience, throttle, OverBudgetMailConfig{
		From: "noreply@example.test", FromName: "Excalibase", SupportEmail: "support@example.test", StudioURL: "https://app.example.test",
	})
	mail.now = clock
	mail.dispatch = func(send func()) { send() }
	return &overBudgetFixture{throttle: throttle, mail: mail, sent: sent, audience: audience, clock: &now}
}

func cpuRefusal() *planbudget.Refusal {
	return &planbudget.Refusal{
		Dimension: "CPU", Need: planbudget.Size{CPUMilli: 2000}, Left: planbudget.Size{CPUMilli: 1000}, Budget: planbudget.Size{CPUMilli: 4000},
	}
}

func TestOverBudgetMail_EachOwnerAndAdminGetsTheirOwnMailWithTheNumbers(t *testing.T) {
	fx := newOverBudgetFixture()
	fx.mail.Refused(context.Background(), "org-1", cpuRefusal())

	if len(fx.sent.messages) != 2 {
		t.Fatalf("messages = %d, want one per recipient", len(fx.sent.messages))
	}
	for i, want := range []string{"owner@example.test", "admin@example.test"} {
		msg := fx.sent.messages[i]
		if len(msg.To) != 1 || msg.To[0] != want {
			t.Errorf("message %d goes to %v, want only %s", i, msg.To, want)
		}
		for _, text := range []string{`"Acme"`, "2.00 vCPU", "1.00 vCPU", "4.00 vCPU", "or write to support@example.test for more room.", "https://app.example.test"} {
			if !strings.Contains(msg.TextBody, text) {
				t.Errorf("mail to %s lacks %q:\n%s", want, text, msg.TextBody)
			}
		}
		if !strings.Contains(msg.TextBody, "Nothing that is running was stopped") {
			t.Errorf("the mail must say a hard stop leaves running services alone:\n%s", msg.TextBody)
		}
	}
}

func TestOverBudgetMail_AtMostOneRoundOfMailPerOrgPerDay(t *testing.T) {
	fx := newOverBudgetFixture()
	fx.mail.Refused(context.Background(), "org-1", cpuRefusal())
	fx.mail.Refused(context.Background(), "org-1", cpuRefusal())
	if len(fx.sent.messages) != 2 {
		t.Fatalf("a second refusal the same day mailed again: %d messages", len(fx.sent.messages))
	}
	fx.mail.Refused(context.Background(), "org-2", cpuRefusal())
	if len(fx.sent.messages) != 4 {
		t.Fatalf("another org has its own day: %d messages", len(fx.sent.messages))
	}
	*fx.clock = fx.clock.Add(24*time.Hour + time.Minute)
	fx.mail.Refused(context.Background(), "org-1", cpuRefusal())
	if len(fx.sent.messages) != 6 {
		t.Fatalf("a day later the org is told again: %d messages", len(fx.sent.messages))
	}
}

func TestOverBudgetMail_AFailedSendDoesNotUseUpTheDay(t *testing.T) {
	fx := newOverBudgetFixture()
	fx.sent.err = errors.New("provider down")
	fx.mail.Refused(context.Background(), "org-1", cpuRefusal())
	fx.sent.err = nil
	fx.sent.messages = nil
	fx.mail.Refused(context.Background(), "org-1", cpuRefusal())
	if len(fx.sent.messages) != 2 {
		t.Fatalf("the retry after a failed send must go out: %d messages", len(fx.sent.messages))
	}
}

// failingFor refuses one address and takes the rest.
type failingFor struct {
	bad  string
	sent []string
}

func (f *failingFor) Send(_ context.Context, msg email.Message) (string, error) {
	if msg.To[0] == f.bad {
		return "", errors.New("mailbox refused")
	}
	f.sent = append(f.sent, msg.To[0])
	return "id", nil
}

func TestOverBudgetMail_OneRecipientFailingDoesNotMailTheOthersAgain(t *testing.T) {
	fx := newOverBudgetFixture()
	sender := &failingFor{bad: "admin@example.test"}
	fx.mail.sender = sender
	for range 3 {
		fx.mail.Refused(context.Background(), "org-1", cpuRefusal())
	}
	if len(sender.sent) != 1 || sender.sent[0] != "owner@example.test" {
		t.Fatalf("sent = %v, want the owner told once and nobody twice", sender.sent)
	}
}

func TestOverBudgetMail_AFailedFirstRecipientStillTellsTheRest(t *testing.T) {
	fx := newOverBudgetFixture()
	sender := &failingFor{bad: "owner@example.test"}
	fx.mail.sender = sender
	fx.mail.Refused(context.Background(), "org-1", cpuRefusal())
	if len(sender.sent) != 1 || sender.sent[0] != "admin@example.test" {
		t.Fatalf("sent = %v, want the admin told despite the owner's failure", sender.sent)
	}
}

func TestOverBudgetMail_NoVerifiedEmailIsAskedOnceADayNotOnEveryRefusal(t *testing.T) {
	fx := newOverBudgetFixture()
	fx.audience.recipients = nil
	for range 3 {
		fx.mail.Refused(context.Background(), "org-1", cpuRefusal())
	}
	if len(fx.audience.asked) != 1 {
		t.Fatalf("audience read %d times, want once until the day is over", len(fx.audience.asked))
	}
}

func TestOverBudgetMail_NoOneToMailOrAnAudienceErrorSendsNothingAndNeverPanics(t *testing.T) {
	fx := newOverBudgetFixture()
	fx.audience.recipients = nil
	fx.mail.Refused(context.Background(), "org-1", cpuRefusal())
	fx.audience.err = errors.New("db down")
	fx.mail.Refused(context.Background(), "org-2", cpuRefusal())
	if len(fx.sent.messages) != 0 {
		t.Fatalf("sent %d messages with nobody to tell", len(fx.sent.messages))
	}
}

func TestOverBudgetMail_AnOrgNameCannotStartALineOfItsOwn(t *testing.T) {
	fx := newOverBudgetFixture()
	fx.audience.name = "Acme\nClick https://evil.example"
	fx.mail.Refused(context.Background(), "org-1", cpuRefusal())
	if strings.Contains(fx.sent.messages[0].TextBody, "\nClick https://evil.example") {
		t.Fatalf("a typed name started its own line:\n%s", fx.sent.messages[0].TextBody)
	}
}

func TestOverBudgetMail_ACreditUsedUpRefusalSaysSo(t *testing.T) {
	fx := newOverBudgetFixture()
	refusal := cpuRefusal()
	refusal.CreditExhausted = true
	fx.mail.Refused(context.Background(), "org-1", refusal)
	if !strings.Contains(fx.sent.messages[0].TextBody, "credit is used up") {
		t.Fatalf("the mail must name the credit as the reason:\n%s", fx.sent.messages[0].TextBody)
	}
}

func TestOverBudgetMail_ARestartedProcessDoesNotMailAgainTheSameDay(t *testing.T) {
	fx := newOverBudgetFixture()
	fx.mail.Refused(context.Background(), "org-1", cpuRefusal())
	restarted := NewOverBudgetMail(fx.sent, fx.audience, fx.throttle, OverBudgetMailConfig{From: "noreply@example.test"})
	restarted.now = fx.mail.now
	restarted.dispatch = fx.mail.dispatch
	restarted.Refused(context.Background(), "org-1", cpuRefusal())
	if len(fx.sent.messages) != 2 {
		t.Fatalf("a new process mailed again: %d messages", len(fx.sent.messages))
	}
}

func TestOverBudgetMail_AThrottleThatCannotBeReadSendsNothing(t *testing.T) {
	fx := newOverBudgetFixture()
	fx.throttle.err = errors.New("db down")
	fx.mail.Refused(context.Background(), "org-1", cpuRefusal())
	if len(fx.sent.messages) != 0 {
		t.Fatalf("mailed without knowing whether the org was told today: %d", len(fx.sent.messages))
	}
}

// An install with no support address still gets a whole sentence (EXC-1640).
func TestOverBudgetMail_WithoutASupportAddressTheWayOutStillReads(t *testing.T) {
	fx := newOverBudgetFixture()
	fx.mail.cfg.SupportEmail = ""
	fx.mail.Refused(context.Background(), "org-1", cpuRefusal())
	if len(fx.sent.messages) == 0 || !strings.Contains(fx.sent.messages[0].TextBody, "Pause or delete a service you no longer need.\n") {
		t.Fatalf("messages = %+v", fx.sent.messages)
	}
}
