package handler

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
)

func newTestSSHKeyMailer(sender email.Sender) *SSHKeyMailer {
	mailer := NewSSHKeyMailer(sender, "https://studio.example.test/", "Excalibase")
	mailer.run = func(send func()) { send() }
	return mailer
}

func noticeKey() *sshkeys.Key {
	expires := time.Date(2027, 12, 7, 10, 0, 0, 0, time.UTC)
	return &sshkeys.Key{ID: sshKeyTestID, Name: "laptop", Algorithm: "ssh-ed25519", Fingerprint: "SHA256:abc", PublicKey: "AAAAsecretblob", ExpiresAt: &expires}
}

func TestSSHKeyMailer_TellsTheAccountAboutAnAddAndARevoke(t *testing.T) {
	for _, added := range []bool{true, false} {
		sender := &recordingSender{}
		newTestSSHKeyMailer(sender).KeyChanged(&domain.User{ID: "user-1", Email: "dev@example.test"}, noticeKey(), added)
		if len(sender.sent) != 1 {
			t.Fatalf("added=%v: sent %d mails", added, len(sender.sent))
		}
		msg := sender.sent[0]
		wantSubject := map[bool]string{true: "added", false: "revoked"}[added]
		if len(msg.To) != 1 || msg.To[0] != "dev@example.test" || !strings.Contains(msg.Subject, wantSubject) {
			t.Fatalf("added=%v: to %v, subject %q", added, msg.To, msg.Subject)
		}
		if !strings.Contains(msg.TextBody, "SHA256:abc") || !strings.Contains(msg.TextBody, "https://studio.example.test/account/ssh-keys") {
			t.Fatalf("body:\n%s", msg.TextBody)
		}
		if strings.Contains(msg.TextBody+msg.HTMLBody, "AAAAsecretblob") {
			t.Fatal("key material in the mail")
		}
	}
}

func TestSSHKeyMailer_SendsNothingItCannotAddress(t *testing.T) {
	sender := &recordingSender{}
	mailer := newTestSSHKeyMailer(sender)
	mailer.KeyChanged(&domain.User{ID: "user-1"}, noticeKey(), true)
	mailer.KeyChanged(nil, noticeKey(), true)
	mailer.KeyChanged(&domain.User{ID: "user-1", Email: "dev@example.test"}, nil, true)
	if len(sender.sent) != 0 {
		t.Fatalf("sent %d mails", len(sender.sent))
	}
}

func TestSSHKeyMailer_AFailedOrUnconfiguredSendIsNotFatal(t *testing.T) {
	user := &domain.User{ID: "user-1", Email: "dev@example.test"}
	newTestSSHKeyMailer(&recordingSender{err: errors.New("smtp down")}).KeyChanged(user, noticeKey(), true)
	newTestSSHKeyMailer(email.NewNoopSender()).KeyChanged(user, noticeKey(), false)
	newTestSSHKeyMailer(nil).KeyChanged(user, noticeKey(), false)
	var none *SSHKeyMailer
	none.KeyChanged(user, noticeKey(), true)
}

func TestSSHKeyMailer_MailsTheConfirmationLinkToTheAccount(t *testing.T) {
	sender := &recordingSender{}
	mailer := newTestSSHKeyMailer(sender)
	if !mailer.CanConfirmByEmail() {
		t.Fatal("a configured mailer cannot confirm by email")
	}
	user := &domain.User{ID: "user-1", Email: "dev@example.test"}
	if err := mailer.SendConfirmation(context.Background(), user, noticeKey(), "tok+en/1"); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 || len(sender.sent[0].To) != 1 || sender.sent[0].To[0] != "dev@example.test" {
		t.Fatalf("sent = %+v", sender.sent)
	}
	body := sender.sent[0].TextBody
	if !strings.Contains(body, "https://studio.example.test/account/ssh-keys/confirm#token=tok%2Ben%2F1") || strings.Contains(body, "?token=") || !strings.Contains(body, "SHA256:abc") || strings.Contains(body, "AAAAsecretblob") {
		t.Fatalf("body:\n%s", body)
	}
}

func TestSSHKeyMailer_AConfirmationThatCannotBeSentIsAnError(t *testing.T) {
	user := &domain.User{ID: "user-1", Email: "dev@example.test"}
	if err := newTestSSHKeyMailer(&recordingSender{err: errors.New("smtp down")}).SendConfirmation(context.Background(), user, noticeKey(), "t"); err == nil {
		t.Fatal("a failed send was reported as sent")
	}
	for name, mailer := range map[string]*SSHKeyMailer{"noop sender": newTestSSHKeyMailer(email.NewNoopSender()), "no sender": newTestSSHKeyMailer(nil),
		"no studio url": NewSSHKeyMailer(&recordingSender{}, "", "Excalibase"), "nil": nil} {
		if mailer.CanConfirmByEmail() {
			t.Errorf("%s: says it can mail a link", name)
		}
		if err := mailer.SendConfirmation(context.Background(), user, noticeKey(), "t"); err == nil {
			t.Errorf("%s: sent", name)
		}
	}
	if err := newTestSSHKeyMailer(&recordingSender{}).SendConfirmation(context.Background(), &domain.User{ID: "user-1"}, noticeKey(), "t"); err == nil {
		t.Fatal("sent with no address")
	}
}

func TestSSHKeyMailer_MailsAnExpiryReminder(t *testing.T) {
	sender := &recordingSender{}
	key := noticeKey()
	newTestSSHKeyMailer(sender).KeyExpiring(context.Background(), sshkeys.ExpiryReminder{Email: "dev@example.test", DaysLeft: 3, Key: *key})
	if len(sender.sent) != 1 || sender.sent[0].To[0] != "dev@example.test" || !strings.Contains(sender.sent[0].Subject, "3 days") ||
		!strings.Contains(sender.sent[0].TextBody, "SHA256:abc") {
		t.Fatalf("sent = %+v", sender.sent)
	}
	newTestSSHKeyMailer(&recordingSender{err: errors.New("smtp down")}).KeyExpiring(context.Background(), sshkeys.ExpiryReminder{Email: "dev@example.test", DaysLeft: 3, Key: *key})
	newTestSSHKeyMailer(sender).KeyExpiring(context.Background(), sshkeys.ExpiryReminder{DaysLeft: 3, Key: *key})
	if len(sender.sent) != 1 {
		t.Fatalf("a reminder with no address was sent: %d", len(sender.sent))
	}
}
