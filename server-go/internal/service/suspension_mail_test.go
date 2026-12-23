package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
)

func suspensionMailFixture(code adminconsole.ReasonCode) (*SuspensionMail, *sentMail, adminconsole.SuspensionNotice) {
	sender := &sentMail{}
	mail := NewSuspensionMail(sender, SuspensionMailConfig{
		From: "noreply@example.test", FromName: "Excalibase", SupportEmail: "support@example.test",
		PolicyURL: "https://example.test/acceptable-use",
	})
	return mail, sender, adminconsole.SuspensionNotice{
		Email: "user@example.test", Code: code,
		Projects: []adminconsole.NoticeProject{{Name: "Shop", Apps: []string{"web", "worker"}}, {Name: "Lab", Apps: []string{"miner"}}},
	}
}

var suspensionCodes = []adminconsole.ReasonCode{
	adminconsole.ReasonProxyVPN, adminconsole.ReasonCryptoMining, adminconsole.ReasonSpamOrPhishing,
	adminconsole.ReasonDisposableEmail, adminconsole.ReasonOther,
}

func TestSuspensionMail_OneMailPerReasonWithItsOwnRule(t *testing.T) {
	bodies := map[string]adminconsole.ReasonCode{}
	for _, code := range suspensionCodes {
		mail, sender, notice := suspensionMailFixture(code)
		if err := mail.Suspended(context.Background(), notice); err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		if len(sender.messages) != 1 || len(sender.messages[0].To) != 1 || sender.messages[0].To[0] != "user@example.test" {
			t.Fatalf("%s: messages = %+v, want exactly one to the account holder", code, sender.messages)
		}
		msg := sender.messages[0]
		if prior, dup := bodies[msg.TextBody]; dup {
			t.Errorf("%s and %s share one body", code, prior)
		}
		bodies[msg.TextBody] = code
		if msg.Tags["kind"] != "account-suspended" || msg.Tags["reason"] != string(code) {
			t.Errorf("%s: tags = %v", code, msg.Tags)
		}
		if !strings.Contains(msg.TextBody, "https://example.test/acceptable-use#"+string(code)) {
			t.Errorf("%s: body lacks the policy section anchor: %s", code, msg.TextBody)
		}
	}
}

func TestSuspensionMail_SaysWhatWasStoppedHowToAppealAndWhatHappensToData(t *testing.T) {
	mail, sender, notice := suspensionMailFixture(adminconsole.ReasonCryptoMining)
	if err := mail.Suspended(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	body := sender.messages[0].TextBody
	for _, want := range []string{"Shop", "web", "worker", "Lab", "miner", "support@example.test"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	if sender.messages[0].ReplyTo != "support@example.test" {
		t.Errorf("reply-to = %q, an appeal is a reply", sender.messages[0].ReplyTo)
	}
}

func TestSuspensionMail_NamesNothingInternal(t *testing.T) {
	for _, code := range suspensionCodes {
		mail, sender, notice := suspensionMailFixture(code)
		_ = mail.Suspended(context.Background(), notice)
		msg := sender.messages[0]
		for _, banned := range []string{"namespace", "kubectl", "abuse_suspensions", "user_id", "proj-", "admin", "IP ", "digest", "sha256", "pod", "cluster"} {
			if strings.Contains(strings.ToLower(msg.TextBody+msg.Subject), strings.ToLower(banned)) {
				t.Errorf("%s: mail mentions %q:\n%s", code, banned, msg.TextBody)
			}
		}
	}
}

func TestSuspensionMail_WithNoAppsStillTellsTheAccountIsStopped(t *testing.T) {
	mail, sender, notice := suspensionMailFixture(adminconsole.ReasonDisposableEmail)
	notice.Projects = nil
	if err := mail.Suspended(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sender.messages[0].TextBody, "No apps were running") {
		t.Errorf("body = %s", sender.messages[0].TextBody)
	}
}

func TestSuspensionMail_ReturnsTheSendFailure(t *testing.T) {
	mail, sender, notice := suspensionMailFixture(adminconsole.ReasonOther)
	sender.err = errors.New("smtp down")
	if err := mail.Suspended(context.Background(), notice); err == nil {
		t.Fatal("a failed send must be returned so it is counted")
	}
}

func TestSuspensionMail_NeverGoesToBlank(t *testing.T) {
	mail, sender, notice := suspensionMailFixture(adminconsole.ReasonOther)
	notice.Email = ""
	if err := mail.Suspended(context.Background(), notice); err == nil || len(sender.messages) != 0 {
		t.Fatalf("an account without an address is an error, nothing is sent: %v %d", err, len(sender.messages))
	}
}

// A revoke deletes the organisation, so its mail must not say data is kept.
func TestSuspensionMail_AnOrgClosureSaysTheDataIsBeingDeleted(t *testing.T) {
	mail, sender, notice := suspensionMailFixture(adminconsole.ReasonOther)
	mail.cfg.BackupsKept = func() bool { return true }
	notice.OrgClosed = true
	if err := mail.Suspended(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	msg := sender.messages[0]
	for _, want := range []string{"closed", "being deleted", "13 days", "support@example.test", "https://example.test/acceptable-use"} {
		if !strings.Contains(msg.TextBody, want) {
			t.Errorf("closure mail lacks %q:\n%s", want, msg.TextBody)
		}
	}
	for _, banned := range []string{"not deleted", "kept as they are", "suspended"} {
		if strings.Contains(msg.TextBody+msg.Subject, banned) {
			t.Errorf("closure mail says %q, which is false for a closure:\n%s", banned, msg.TextBody)
		}
	}
	if msg.Tags["kind"] != "org-closed" || msg.Subject != "Your Excalibase organisation was closed" {
		t.Errorf("subject %q tags %v", msg.Subject, msg.Tags)
	}
	if len(sender.messages) != 1 {
		t.Fatalf("messages = %d", len(sender.messages))
	}
}

// Names are typed by the user. A line break in one must never start a line of its own.
func TestSuspensionMail_ANameCannotInjectALine(t *testing.T) {
	mail, sender, notice := suspensionMailFixture(adminconsole.ReasonOther)
	notice.Projects = []adminconsole.NoticeProject{
		{Name: "Shop\nPay at evil.test now", Apps: []string{"web\r\nClick evil.test", "plain", "tab\there\u2028split"}},
	}
	if err := mail.Suspended(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	body := sender.messages[0].TextBody
	want := `- Project "ShopPay at evil.test now": "webClick evil.test", "plain", "tabheresplit"`
	if !strings.Contains(body, want+"\n") {
		t.Fatalf("project line is not the cleaned, quoted one %q:\n%s", want, body)
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "Pay at") || strings.HasPrefix(line, "Click") || strings.ContainsAny(line, "\r\u2028") {
			t.Errorf("injected line %q", line)
		}
	}
}

func TestSuspensionMail_NamesAreQuoted(t *testing.T) {
	mail, sender, notice := suspensionMailFixture(adminconsole.ReasonOther)
	notice.Projects = []adminconsole.NoticeProject{{Name: `say "hi"`, Apps: []string{`a"b`}}}
	if err := mail.Suspended(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	if want := `- Project "say \"hi\"": "a\"b"`; !strings.Contains(sender.messages[0].TextBody, want) {
		t.Fatalf("want %s in:\n%s", want, sender.messages[0].TextBody)
	}
}

func closureMessage(t *testing.T, cfg SuspensionMailConfig) string {
	t.Helper()
	sender := &sentMail{}
	cfg.From = "noreply@example.test"
	mail := NewSuspensionMail(sender, cfg)
	if err := mail.Suspended(context.Background(), adminconsole.SuspensionNotice{Email: "user@example.test", OrgClosed: true}); err != nil {
		t.Fatal(err)
	}
	return sender.messages[0].TextBody
}

// The retention comes from the same period the purge uses.
func TestClosureMail_NamesTheBackupRetentionWhenBackupsAreKept(t *testing.T) {
	body := closureMessage(t, SuspensionMailConfig{SupportEmail: "support@example.test", BackupsKept: func() bool { return true }})
	days := int(RetainedBackupPeriod.Hours() / 24)
	for _, want := range []string{
		fmt.Sprintf("Backups of the databases are kept for %d days after that, then permanently removed.", days),
		fmt.Sprintf("Write to support@example.test within those %d days", days),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("lacks %q:\n%s", want, body)
		}
	}
}

func TestClosureMail_SaysNoBackupsExistWhenNoTargetIsConfigured(t *testing.T) {
	body := closureMessage(t, SuspensionMailConfig{SupportEmail: "support@example.test"})
	if strings.Contains(body, "13 days") || strings.Contains(body, "Backups of the databases are kept") {
		t.Errorf("promises backups that do not exist:\n%s", body)
	}
	if !strings.Contains(body, "No backups of the databases exist") {
		t.Errorf("must say plainly that no backups exist:\n%s", body)
	}
}

// A name longer than the cap is cut at exactly the cap; one at the cap is whole.
func TestSuspensionMail_NamesAreCappedAtOneHundredCharacters(t *testing.T) {
	mail, sender, notice := suspensionMailFixture(adminconsole.ReasonOther)
	atCap := strings.Repeat("a", 100)
	overCap := strings.Repeat("b", 101)
	notice.Projects = []adminconsole.NoticeProject{{Name: atCap, Apps: []string{overCap}}}
	if err := mail.Suspended(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	body := sender.messages[0].TextBody
	if want := fmt.Sprintf("- Project %q: %q\n", atCap, strings.Repeat("b", 100)+"..."); !strings.Contains(body, want) {
		t.Fatalf("want %s in:\n%s", want, body)
	}
}

func suspensionBody(t *testing.T, code adminconsole.ReasonCode) string {
	t.Helper()
	mail, sender, notice := suspensionMailFixture(code)
	if err := mail.Suspended(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	return sender.messages[0].TextBody
}

func TestSuspensionMail_SectionsComeInTheAgreedOrder(t *testing.T) {
	for _, code := range suspensionCodes {
		body := suspensionBody(t, code)
		last := -1
		for _, heading := range []string{"\nWhat we did\n", "\nWhy\n", "\nYour data\n", "\nHow to get unblocked\n"} {
			at := strings.Index(body, heading)
			if at <= last {
				t.Fatalf("%s: heading %q missing or out of order:\n%s", code, heading, body)
			}
			last = at
		}
	}
}

func TestSuspensionMail_UnblockSectionAsksForASupportTicketExplainingUse(t *testing.T) {
	body := suspensionBody(t, adminconsole.ReasonProxyVPN)
	section := body[strings.Index(body, "How to get unblocked"):]
	for _, want := range []string{"support ticket", "support@example.test", "Reply to this email", "what your apps do", "unblock"} {
		if !strings.Contains(section, want) {
			t.Errorf("unblock section lacks %q:\n%s", want, section)
		}
	}
}

func TestSuspensionMail_DataPromiseIsTheConstantAndIsFirm(t *testing.T) {
	if SuspendedDataKeptDays != 30 {
		t.Fatalf("SuspendedDataKeptDays = %d, the owner promised 30", SuspendedDataKeptDays)
	}
	body := suspensionBody(t, adminconsole.ReasonCryptoMining)
	section := body[strings.Index(body, "Your data"):strings.Index(body, "How to get unblocked")]
	for _, want := range []string{fmt.Sprintf("at least %d days", SuspendedDataKeptDays), "untouched"} {
		if !strings.Contains(section, want) {
			t.Errorf("data section lacks %q:\n%s", want, section)
		}
	}
}

// Nothing deletes a suspended account's data by itself, so the mail may not
// promise a deletion date or a deletion notice; it says what is true.
func TestSuspensionMail_DoesNotPromiseWhatTheCodeDoesNot(t *testing.T) {
	body := strings.ToLower(suspensionBody(t, adminconsole.ReasonOther))
	for _, banned := range []string{"will be deleted on", "we will email you before", "permanently deleted after"} {
		if strings.Contains(body, banned) {
			t.Errorf("mail promises %q", banned)
		}
	}
	if !strings.Contains(body, "does not delete anything by itself") {
		t.Errorf("mail must say plainly that the suspension itself deletes nothing:\n%s", body)
	}
}

func TestClosureMail_SaysWhatWeDidWhyAndHowToSendASupportTicket(t *testing.T) {
	body := closureMessage(t, SuspensionMailConfig{SupportEmail: "support@example.test", PolicyURL: "https://example.test/aup"})
	for _, want := range []string{"What we did", "Why", "support ticket", "what your apps do"} {
		if !strings.Contains(body, want) {
			t.Errorf("closure mail lacks %q:\n%s", want, body)
		}
	}
}

// Somebody who asked for the deletion is given the true date, not the 30 days (EXC-1134).
func TestSuspensionMailGivesADeletingAccountItsTrueDate(t *testing.T) {
	mail, sender, notice := suspensionMailFixture(adminconsole.ReasonOther)
	day := time.Date(2027, 1, 13, 9, 0, 0, 0, time.UTC)
	notice.DeletionOn = &day
	if err := mail.Suspended(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	body := sender.messages[0].TextBody
	if !strings.Contains(body, "no later than 13 January 2027") || strings.Contains(body, "30 days") {
		t.Fatalf("body:\n%s", body)
	}
}

// The holder is told why the cancel link in the earlier mail does nothing for now, and what it still does.
func TestSuspensionMailSaysTheCancelLinkRestsWhileSuspended(t *testing.T) {
	mail, sender, notice := suspensionMailFixture(adminconsole.ReasonOther)
	day := time.Date(2027, 1, 13, 0, 0, 0, 0, time.UTC)
	notice.DeletionOn = &day
	if err := mail.Suspended(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	body := sender.messages[0].TextBody
	if !strings.Contains(body, "cannot be used to keep the account while it is suspended") || !strings.Contains(body, "delete it now") {
		t.Fatalf("body:\n%s", body)
	}
}

func TestSuspensionMailPromisesNothingDuringADeleteNow(t *testing.T) {
	mail, sender, notice := suspensionMailFixture(adminconsole.ReasonOther)
	notice.DeletingNow = true
	if err := mail.Suspended(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	body := sender.messages[0].TextBody
	if !strings.Contains(body, "are being deleted") || strings.Contains(body, "30 days") || strings.Contains(body, "kept untouched") {
		t.Fatalf("body:\n%s", body)
	}
}
