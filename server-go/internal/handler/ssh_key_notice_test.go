package handler

import (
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
