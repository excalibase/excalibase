package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/email"
)

// SuspensionMailConfig is what the mail needs from configuration.
type SuspensionMailConfig struct {
	From, FromName string
	// SupportEmail is where an appeal is sent and the mail's reply-to.
	SupportEmail string
	// PolicyURL is the Acceptable Use Policy page; each rule is an anchor on it.
	PolicyURL string
	// BackupsKept says whether backup storage is configured, asked at send
	// time: only then do a closed org's database backups exist to be kept
	// (RetainedBackupPeriod). Nil means no.
	BackupsKept func() bool
}

// SuspensionMail tells an account holder their account was suspended, which
// rule it broke and how to appeal (EXC-841). It is not the crash-loop mail:
// an app that kept crashing is not abuse and has its own message.
type SuspensionMail struct {
	sender email.Sender
	cfg    SuspensionMailConfig
}

func NewSuspensionMail(sender email.Sender, cfg SuspensionMailConfig) *SuspensionMail {
	cfg.PolicyURL = strings.TrimRight(cfg.PolicyURL, "/")
	return &SuspensionMail{sender: sender, cfg: cfg}
}

// suspensionRules is the plain-words rule each reason code names. The anchor
// on the policy page is the code itself.
var suspensionRules = map[adminconsole.ReasonCode]struct{ subject, rule string }{
	adminconsole.ReasonProxyVPN: {
		"Your Excalibase account was suspended: proxy or VPN service",
		"Running any proxy, VPN, tunnel or traffic relay, public or private, is not allowed on Excalibase.",
	},
	adminconsole.ReasonCryptoMining: {
		"Your Excalibase account was suspended: cryptocurrency mining",
		"Cryptocurrency mining is not allowed on Excalibase.",
	},
	adminconsole.ReasonSpamOrPhishing: {
		"Your Excalibase account was suspended: spam or phishing",
		"Sending spam, or running phishing or scam pages, is not allowed on Excalibase.",
	},
	adminconsole.ReasonDisposableEmail: {
		"Your Excalibase account was suspended: temporary email address",
		"Accounts created with a temporary or disposable email address are not allowed on Excalibase.",
	},
	adminconsole.ReasonOther: {
		"Your Excalibase account was suspended",
		"We found use of your account that breaks our Acceptable Use Policy.",
	},
}

// Suspended mails the account holder; the failure is the caller's to log and count.
func (m *SuspensionMail) Suspended(ctx context.Context, notice adminconsole.SuspensionNotice) error {
	if notice.Email == "" {
		return errors.New("the account has no email address")
	}
	if notice.OrgClosed {
		return m.send(ctx, notice, "Your Excalibase organisation was closed", m.closureBody(), "org-closed")
	}
	rule, known := suspensionRules[notice.Code]
	if !known {
		rule = suspensionRules[adminconsole.ReasonOther]
		notice.Code = adminconsole.ReasonOther
	}
	return m.send(ctx, notice, rule.subject, m.body(rule.rule, notice), "account-suspended")
}

func (m *SuspensionMail) send(ctx context.Context, notice adminconsole.SuspensionNotice, subject, body, kind string) error {
	ctx, cancel := context.WithTimeout(ctx, adminMailTimeout)
	defer cancel()
	msg := email.Message{
		To: []string{notice.Email}, From: m.cfg.From, FromName: m.cfg.FromName, ReplyTo: m.cfg.SupportEmail,
		Subject: subject, TextBody: body,
		Tags: map[string]string{"kind": kind, "reason": string(notice.Code)},
	}
	if _, err := m.sender.Send(ctx, msg); err != nil {
		return fmt.Errorf("send suspension mail: %w", err)
	}
	return nil
}

// mailSignOff ends every mail these types send.
const mailSignOff = "\nThe Excalibase team\n"

// SuspendedDataKeptDays is how long the mail promises a suspended account's
// data stays untouched. Nothing deletes it by itself when the days pass: the
// promise is a floor, and the mail says so rather than naming a deletion date.
const SuspendedDataKeptDays = 30

// supportTicketAsk is the sentence every mail ends its help section with.
const supportTicketAsk = "Send us a support ticket that explains what your apps do. "

// supportContact names where the ticket goes: a reply, or the support address.
func (m *SuspensionMail) supportContact() string {
	if m.cfg.SupportEmail != "" {
		return "Reply to this email or write to " + m.cfg.SupportEmail + "."
	}
	return "Reply to this email."
}

// closureBody is the mail for an organisation closed for a policy breach. A
// revoke deletes the projects at once, with no grace period. Their backups are
// kept RetainedBackupPeriod before being purged, if a backup target exists.
func (m *SuspensionMail) closureBody() string {
	days := int(RetainedBackupPeriod.Hours() / 24)
	backups := m.cfg.BackupsKept != nil && m.cfg.BackupsKept()
	var b strings.Builder
	b.WriteString("Hello,\n\nWhat we did\nWe closed your Excalibase organisation and deactivated your account.\n")
	b.WriteString("\nWhy\nUse of your account broke our Acceptable Use Policy.\n")
	if m.cfg.PolicyURL != "" {
		fmt.Fprintf(&b, "The policy is here: %s\n", m.cfg.PolicyURL)
	}
	b.WriteString("\nYour data\nThe organisation's projects, apps, databases and files are being deleted now. ")
	if backups {
		fmt.Fprintf(&b, "Backups of the databases are kept for %d days after that, then permanently removed.\n", days)
	} else {
		b.WriteString("No backups of the databases exist, so the data cannot be recovered.\n")
	}
	b.WriteString("\nIf you think this is a mistake\n" + supportTicketAsk)
	if backups {
		fmt.Fprintf(&b, "Write to %s within those %d days, so a backup can still be restored if we find the decision was wrong.\n", m.supportAddress(), days)
	} else {
		b.WriteString(m.supportContact() + " We will review the decision.\n")
	}
	b.WriteString(mailSignOff)
	return b.String()
}

func (m *SuspensionMail) supportAddress() string {
	if m.cfg.SupportEmail != "" {
		return m.cfg.SupportEmail
	}
	return "us by replying to this email"
}

func (m *SuspensionMail) body(rule string, notice adminconsole.SuspensionNotice) string {
	var b strings.Builder
	b.WriteString("Hello,\n\nWhat we did\nWe suspended your Excalibase account, so you cannot sign in for now.\n")
	if len(notice.Projects) == 0 {
		b.WriteString("Your account is deactivated. No apps were running, so none were stopped.\n")
	} else {
		b.WriteString("We stopped these apps:\n")
	}
	for _, project := range notice.Projects {
		fmt.Fprintf(&b, "- Project %q: %s\n", cleanName(project.Name), quotedList(project.Apps))
	}
	b.WriteString("\nWhy\n" + rule + "\n")
	if m.cfg.PolicyURL != "" {
		fmt.Fprintf(&b, "The rule is in our Acceptable Use Policy: %s#%s\n", m.cfg.PolicyURL, notice.Code)
	}
	b.WriteString("\nYour data\n" + yourData(notice))
	b.WriteString("\nHow to get unblocked\n" + supportTicketAsk + m.supportContact())
	b.WriteString(" Tell us what your apps do. If the use is legitimate, we review it and unblock your account.\n")
	b.WriteString(mailSignOff)
	return b.String()
}

// yourData says what happens to the data. Somebody who asked for the deletion is promised no more than it allows
// (EXC-1134): a delete-now goes on, and a waiting one is held no longer than the day it names.
func yourData(notice adminconsole.SuspensionNotice) string {
	switch {
	case notice.DeletingNow:
		return "You asked us to delete your account now, so the account, its projects and their backups are being deleted. The suspension does not stop that.\n"
	case notice.DeletionOn != nil:
		return fmt.Sprintf("You asked us to delete this account. While it is suspended your databases, files and backups are kept, but no later than %s, "+
			"20 days after your request: then the account and its data are permanently deleted, suspended or not. If you want to keep them, contact us before that day.\n"+
			"The cancel link we mailed you cannot be used to keep the account while it is suspended. It still lets you delete it now.\n",
			notice.DeletionOn.UTC().Format("2 January 2006"))
	}
	return fmt.Sprintf("Your databases, files and backups are kept untouched for at least %d days while your account is suspended. "+
		"The suspension does not delete anything by itself, but we may close the account and delete its data after that, so please contact us within %d days.\n",
		SuspendedDataKeptDays, SuspendedDataKeptDays)
}

func quotedList(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = fmt.Sprintf("%q", cleanName(name))
	}
	return strings.Join(quoted, ", ")
}

const maxNameLength = 100

// cleanName drops control characters and line separators from a name a user
// typed, so it cannot start a line of its own in the mail, and caps its length.
func cleanName(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, name)
	if runes := []rune(cleaned); len(runes) > maxNameLength {
		cleaned = string(runes[:maxNameLength]) + "..."
	}
	return cleaned
}
