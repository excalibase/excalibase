package egresscap

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/excalibase/provisioning-poc/internal/email"
)

const mailTimeout = 15 * time.Second

// Emails finds the address of a project's owner.
type Emails interface {
	OwnerEmail(ctx context.Context, ownerID string) (string, error)
}

// MailConfig is what the mail needs from configuration.
type MailConfig struct {
	From, FromName, SupportEmail string
}

// MailNotifier tells a project's owner that the allowance is used up.
type MailNotifier struct {
	sender email.Sender
	emails Emails
	cfg    MailConfig
}

func NewMailNotifier(sender email.Sender, emails Emails, cfg MailConfig) *MailNotifier {
	return &MailNotifier{sender: sender, emails: emails, cfg: cfg}
}

// OverCap mails the owner. An error means the owner was not told and the caller tries again.
func (m *MailNotifier) OverCap(ctx context.Context, notice Notice) error {
	address, err := m.emails.OwnerEmail(ctx, notice.OwnerID)
	if err != nil {
		return fmt.Errorf("find the owner's address: %w", err)
	}
	if strings.TrimSpace(address) == "" {
		return errors.New("the owner has no email address")
	}
	ctx, cancel := context.WithTimeout(ctx, mailTimeout)
	defer cancel()
	name := cleanName(notice.ProjectName)
	msg := email.Message{
		To: []string{address}, From: m.cfg.From, FromName: m.cfg.FromName, ReplyTo: m.cfg.SupportEmail,
		Subject:  fmt.Sprintf("Your project %q used its monthly data allowance", name),
		TextBody: m.body(name, notice),
		Tags:     map[string]string{"kind": "egress-cap"},
	}
	if _, err := m.sender.Send(ctx, msg); err != nil {
		return fmt.Errorf("send egress cap mail: %w", err)
	}
	return nil
}

func (m *MailNotifier) body(name string, notice Notice) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Hello,\n\nThe apps in your project %q have sent %s of data to the internet this month. The monthly allowance of your plan is %s.\n\n",
		name, humanBytes(notice.TxBytes), humanBytes(notice.CapBytes))
	fmt.Fprintf(&b, "What we did\nTo protect the platform we slowed the outbound traffic of those apps to %s. Nothing was stopped or deleted, and your databases are not affected.\n\n",
		humanRate(notice.ThrottleBps))
	fmt.Fprintf(&b, "When it ends\nThe allowance starts again on %s and the apps go back to their normal speed then. Upgrading your plan lifts the limit sooner.\n\n",
		notice.ResetsAt.UTC().Format("2 January 2006"))
	b.WriteString("If you think this is a mistake\n")
	if m.cfg.SupportEmail != "" {
		fmt.Fprintf(&b, "Reply to this email or write to %s and tell us what the apps do.\n", m.cfg.SupportEmail)
	} else {
		b.WriteString("Reply to this email and tell us what the apps do.\n")
	}
	b.WriteString("\nThe Excalibase team\n")
	return b.String()
}

// cleanName drops control characters, so a project name cannot add a header line to the mail.
func cleanName(name string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
}

type unit struct {
	size float64
	name string
}

var (
	byteUnits = []unit{{1e12, "TB"}, {1e9, "GB"}, {1e6, "MB"}, {1e3, "kB"}, {1, "B"}}
	rateUnits = []unit{{1e6, "Mbit/s"}, {1e3, "kbit/s"}, {1, "bit/s"}}
)

// scaled writes a value in the largest unit it reaches, with at most two decimals.
func scaled(value int64, units []unit) string {
	v := float64(value)
	chosen := units[len(units)-1]
	for _, u := range units {
		if v >= u.size {
			chosen = u
			break
		}
	}
	return strconv.FormatFloat(math.Round(v/chosen.size*100)/100, 'f', -1, 64) + " " + chosen.name
}

func humanBytes(n int64) string  { return scaled(n, byteUnits) }
func humanRate(bps int64) string { return scaled(bps, rateUnits) }
