package handler

import (
	"context"
	"log"
	"net/url"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
)

const (
	sshKeysStudioPath = "/account/ssh-keys"
	sshKeyTokenParam  = "token"
)

// SSHKeyMailer mails the account holder when one of their SSH keys is added or
// revoked, so a key added through a stolen session does not go unseen. The
// send is detached from the request: a mail that fails never undoes the change.
type SSHKeyMailer struct {
	sender      email.Sender
	keysURL     string
	productName string
	run         func(func())
}

func NewSSHKeyMailer(sender email.Sender, studioURL, productName string) *SSHKeyMailer {
	return &SSHKeyMailer{sender: sender, keysURL: strings.TrimRight(studioURL, "/") + sshKeysStudioPath,
		productName: productName, run: func(send func()) { go send() }}
}

func (m *SSHKeyMailer) KeyChanged(user *domain.User, key *sshkeys.Key, added bool) {
	if m == nil || !email.Configured(m.sender) || user == nil || user.Email == "" || key == nil {
		return
	}
	data := email.SSHKeyNoticeData{UserEmail: user.Email, KeyName: key.Name, Fingerprint: key.Fingerprint, Algorithm: key.Algorithm,
		Added: added, ExpiresAt: key.ExpiresAt, ProductName: m.productName, KeysURL: m.keysURL}
	userID, keyID := user.ID, key.ID
	m.run(func() {
		ctx, cancel := context.WithTimeout(context.Background(), backgroundMailDeadline)
		defer cancel()
		m.send(ctx, data, userID, keyID)
	})
}

func (m *SSHKeyMailer) send(ctx context.Context, data email.SSHKeyNoticeData, userID, keyID string) {
	msg, err := email.BuildSSHKeyNoticeEmail(data)
	if err != nil {
		log.Printf("ERROR: build ssh key notice for %s: %v", safeLog(keyID), err)
		return
	}
	msg.To = []string{data.UserEmail}
	messageID, err := m.sender.Send(ctx, msg)
	if err != nil {
		log.Printf("ERROR: send ssh key notice for %s: %v", safeLog(keyID), err)
		return
	}
	logEmailSent("ssh_key_notice", data.UserEmail, messageID, userID)
}

// CanConfirmByEmail reports whether a confirmation link can be mailed at all.
func (m *SSHKeyMailer) CanConfirmByEmail() bool {
	return m != nil && email.Configured(m.sender) && strings.HasPrefix(m.keysURL, "http")
}

// SendConfirmation mails the link that activates a key an account with no
// password has proved. It is sent in the request: the caller is told when it
// fails. The token rides in the fragment, which browsers send to no server and
// keep out of Referer headers and access logs; the page reads it and posts it.
func (m *SSHKeyMailer) SendConfirmation(ctx context.Context, user *domain.User, key *sshkeys.Key, token string) error {
	if !m.CanConfirmByEmail() || user == nil || user.Email == "" || key == nil {
		return email.ErrNotConfigured
	}
	msg, err := email.BuildSSHKeyConfirmEmail(email.SSHKeyNoticeData{UserEmail: user.Email, KeyName: key.Name, Fingerprint: key.Fingerprint,
		Algorithm: key.Algorithm, ExpiresAt: key.ExpiresAt, ProductName: m.productName, KeysURL: m.keysURL,
		ConfirmURL: m.keysURL + "/confirm#" + url.Values{sshKeyTokenParam: {token}}.Encode(), ExpiresMin: int(domain.SSHKeyConfirmTTL.Minutes())})
	if err != nil {
		return err
	}
	msg.To = []string{user.Email}
	messageID, err := m.sender.Send(ctx, msg)
	if err != nil {
		return err
	}
	logEmailSent("ssh_key_confirm", user.Email, messageID, user.ID)
	return nil
}

// KeyExpiring mails one expiry reminder. A reminder that fails is logged and
// not sent again: it was already claimed.
func (m *SSHKeyMailer) KeyExpiring(ctx context.Context, reminder sshkeys.ExpiryReminder) {
	if m == nil || !email.Configured(m.sender) || reminder.Email == "" {
		return
	}
	key := reminder.Key
	msg, err := email.BuildSSHKeyExpiryEmail(email.SSHKeyNoticeData{UserEmail: reminder.Email, KeyName: key.Name, Fingerprint: key.Fingerprint,
		Algorithm: key.Algorithm, ExpiresAt: key.ExpiresAt, ProductName: m.productName, KeysURL: m.keysURL, DaysLeft: reminder.DaysLeft})
	if err != nil {
		log.Printf("ERROR: build ssh key expiry reminder for %s: %v", safeLog(key.ID), err)
		return
	}
	msg.To = []string{reminder.Email}
	messageID, err := m.sender.Send(ctx, msg)
	if err != nil {
		log.Printf("ERROR: send ssh key expiry reminder for %s: %v", safeLog(key.ID), err)
		return
	}
	logEmailSent("ssh_key_expiring", reminder.Email, messageID, key.UserID)
}
