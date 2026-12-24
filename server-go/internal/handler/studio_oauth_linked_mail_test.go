package handler

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const testSupportAddress = "support@example.test"

// linkedMailHarness is the sign-in harness with a mailer that sends inline, and
// one existing account with the provider's address.
func linkedMailHarness(t *testing.T) (*oauthHarness, *recordingSender) {
	t.Helper()
	h := newOAuthHarness(t, false)
	verifiedUser(t, h)
	sender := &recordingSender{}
	mailer := NewStudioAccountMailer(sender, testStudioURL, "Excalibase")
	mailer.run = func(send func()) { send() }
	h.oauth.SetLinkedSignInMail(mailer, testSupportAddress)
	return h, sender
}

func signsIn(t *testing.T, h *oauthHarness) {
	t.Helper()
	w := h.callback("st4te")
	if sessionCookie(w) == nil {
		t.Fatalf("no session, redirected to %s", redirectedTo(t, w))
	}
}

func TestLinkingAProviderToAnAccountMailsItOnce(t *testing.T) {
	h, sender := linkedMailHarness(t)

	signsIn(t, h)
	if len(sender.sent) != 1 {
		t.Fatalf("%d mails on the sign-in that linked, want 1", len(sender.sent))
	}
	msg := sender.sent[0]
	if len(msg.To) != 1 || msg.To[0] != "dev@example.com" {
		t.Fatalf("mailed %v", msg.To)
	}
	for _, want := range []string{"GitHub", "UTC", testSupportAddress, "not you"} {
		if !strings.Contains(msg.TextBody, want) || !strings.Contains(msg.HTMLBody, want) {
			t.Errorf("mail does not say %q:\n%s", want, msg.TextBody)
		}
	}

	signsIn(t, h)
	if len(sender.sent) != 1 {
		t.Fatalf("%d mails after a second sign-in, want 1", len(sender.sent))
	}
}

func TestANewAccountFromAProviderGetsNoLinkedMail(t *testing.T) {
	h, sender := linkedMailHarness(t)
	h.signIn.identity.Email = "someone.new@example.com"

	signsIn(t, h)
	if len(sender.sent) != 0 {
		t.Fatalf("mailed %q for a new account", sender.sent[0].Subject)
	}
}

func TestAFailingLinkedMailDoesNotBreakTheSignIn(t *testing.T) {
	h, sender := linkedMailHarness(t)
	sender.err = errors.New("provider down")

	signsIn(t, h)
}

func TestALinkThatFailsMailsNothing(t *testing.T) {
	h, sender := linkedMailHarness(t)
	h.identities.linkErr = errors.New("db error")

	w := h.callback("st4te")
	if sessionCookie(w) != nil {
		t.Fatal("signed in although the link failed")
	}
	if len(sender.sent) != 0 {
		t.Fatal("mailed about a link that was not made")
	}
}

// verifiedUser seeds an account of the provider's address, proven, not yet linked.
func verifiedUser(t *testing.T, h *oauthHarness) {
	t.Helper()
	at := time.Now()
	h.users.users["u-dev"] = &domain.User{ID: "u-dev", Username: "dev", Email: "dev@example.com", Active: true,
		Kind: domain.UserKindHuman, PasswordHash: "x", EmailVerifiedAt: &at}
	h.links.users["u-dev"] = "dev@example.com"
}

func TestTheLinkedMailSaysWhenTheOldPasswordWasRemoved(t *testing.T) {
	for name, confirmed := range map[string]bool{"confirmed": true, "never confirmed": false} {
		h, sender := linkedMailHarness(t)
		if !confirmed {
			h.users.users["u-dev"].EmailVerifiedAt = nil
		}
		signsIn(t, h)
		if len(sender.sent) != 1 {
			t.Fatalf("%s: %d mails", name, len(sender.sent))
		}
		msg := sender.sent[0]
		for _, body := range []string{msg.TextBody, msg.HTMLBody} {
			if got := strings.Contains(body, "old password was removed"); got == confirmed {
				t.Errorf("%s: says the password was removed = %v", name, got)
			}
			if strings.Contains(body, "we can remove") {
				t.Errorf("%s: promises a removal the product has no action for", name)
			}
		}
	}
}
