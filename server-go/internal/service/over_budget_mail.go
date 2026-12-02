package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// overBudgetEvery is how often one org is told it hit its budget, however many steps are refused.
const overBudgetEvery = 24 * time.Hour

// OverBudgetAudience says who an org's budget mail goes to: its name and the addresses of its
// owner and admins whose email is verified.
type OverBudgetAudience interface {
	OrgAudience(ctx context.Context, orgID string) (orgName string, recipients []string, err error)
}

// OverBudgetMailConfig is what the mail needs from configuration.
type OverBudgetMailConfig struct {
	From, FromName string
	// SupportEmail is where a customer asks for a bigger plan; it is also the reply-to.
	SupportEmail string
	// StudioURL is the Studio origin the mail points to for what the org uses.
	StudioURL string
}

// OverBudgetMail tells an org's owner and admins that a step was stopped because it did not fit the
// plan budget (EXC-901). The stop is the gate's; this only says so, at most once a day per org, and
// a mail that cannot be sent never changes the answer the customer got.
type OverBudgetMail struct {
	sender   email.Sender
	audience OverBudgetAudience
	throttle OverBudgetThrottle
	cfg      OverBudgetMailConfig
	now      func() time.Time
	// dispatch runs the send; the gate calls the hook under the org lock, so it must not wait on a provider.
	dispatch func(send func())
}

// OverBudgetThrottle remembers, across restarts, when an org was last mailed.
type OverBudgetThrottle interface {
	// Claim takes the org's turn and says whether it was free: no mail within every.
	Claim(ctx context.Context, orgID string, every time.Duration) (bool, error)
	// Release gives the turn back after a mail that could not be sent.
	Release(ctx context.Context, orgID string) error
}

func NewOverBudgetMail(sender email.Sender, audience OverBudgetAudience, throttle OverBudgetThrottle, cfg OverBudgetMailConfig) *OverBudgetMail {
	cfg.StudioURL = strings.TrimRight(cfg.StudioURL, "/")
	return &OverBudgetMail{
		sender: sender, audience: audience, throttle: throttle, cfg: cfg, now: time.Now,
		dispatch: func(send func()) { go send() },
	}
}

// Refused is the plan budget gate's refusal hook.
func (m *OverBudgetMail) Refused(ctx context.Context, orgID string, refusal *planbudget.Refusal) {
	detached := context.WithoutCancel(ctx)
	m.dispatch(func() {
		ctx, cancel := context.WithTimeout(detached, adminMailTimeout)
		defer cancel()
		claimed, err := m.throttle.Claim(ctx, orgID, overBudgetEvery)
		if err != nil {
			log.Printf("WARN: over-budget mail for org %s: %v", orgID, err)
			return
		}
		if !claimed {
			return
		}
		if err := m.tell(ctx, orgID, refusal); err != nil {
			if releaseErr := m.throttle.Release(ctx, orgID); releaseErr != nil {
				log.Printf("WARN: over-budget mail for org %s: %v", orgID, releaseErr)
			}
			log.Printf("WARN: over-budget mail for org %s: %v", orgID, err)
		}
	})
}

func (m *OverBudgetMail) tell(ctx context.Context, orgID string, refusal *planbudget.Refusal) error {
	orgName, recipients, err := m.audience.OrgAudience(ctx, orgID)
	if err != nil {
		return fmt.Errorf("read who to tell: %w", err)
	}
	if len(recipients) == 0 {
		return errors.New("no owner or admin with a verified email")
	}
	body := m.body(orgName, refusal)
	for _, recipient := range recipients {
		msg := email.Message{
			To: []string{recipient}, From: m.cfg.From, FromName: m.cfg.FromName, ReplyTo: m.cfg.SupportEmail,
			Subject: "Your Excalibase plan budget is full", TextBody: body,
			Tags:           map[string]string{"kind": "plan-budget-full"},
			IdempotencyKey: fmt.Sprintf("plan-budget-full/%s/%s/%s", orgID, recipient, m.now().UTC().Format("2006-01-02")),
		}
		if _, err := m.sender.Send(ctx, msg); err != nil {
			return fmt.Errorf("send to one recipient: %w", err)
		}
	}
	return nil
}

func (m *OverBudgetMail) body(orgName string, refusal *planbudget.Refusal) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Hello,\n\nYour organisation %q is at its plan budget, so Excalibase did not start or grow what was just asked for.\n\n", cleanName(orgName))
	b.WriteString("What was stopped\n" + refusal.Error() + "\n\n")
	b.WriteString("Nothing that is running was stopped or changed.\n\n")
	b.WriteString("To make room\nPause or delete a service you no longer need")
	if m.cfg.SupportEmail != "" {
		fmt.Fprintf(&b, ", or write to %s to talk about a bigger plan", m.cfg.SupportEmail)
	}
	b.WriteString(".\n")
	if m.cfg.StudioURL != "" {
		fmt.Fprintf(&b, "What your organisation uses: %s\n", m.cfg.StudioURL)
	}
	b.WriteString("\nWe send this at most once a day for each organisation.\n\nThe Excalibase team\n")
	return b.String()
}
