package handler

import (
	"context"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
)

const sshKeysStudioPath = "/account/ssh-keys"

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
