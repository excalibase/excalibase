package handler

import (
	"context"
	"log"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/emailhash"
)

const (
	accountDeleteCancelPath  = "/account/delete/cancel"
	accountDeleteConfirmPath = "/account/delete/confirm"
	accountDeleteNowPath     = "/account/delete/now"
)

// AccountDeletionMailer sends the mails of an account's deletion and of an
// org's ownership transfer. Links carry their token in the fragment, which
// browsers send to no server and keep out of Referer headers and access logs.
// Notices are sent off the request: a mail that fails never undoes the change.
type AccountDeletionMailer struct {
	sender      email.Sender
	studioURL   string
	productName string
	run         func(func())
}

func NewAccountDeletionMailer(sender email.Sender, studioURL, productName string) *AccountDeletionMailer {
	return &AccountDeletionMailer{sender: sender, studioURL: strings.TrimRight(studioURL, "/"), productName: productName,
		run: func(send func()) { go send() }}
}

// CanMail reports whether links can be mailed at all: a deletion is refused when its cancel link cannot be.
func (m *AccountDeletionMailer) CanMail() bool {
	return m != nil && email.Configured(m.sender) && strings.HasPrefix(m.studioURL, "http")
}

func (m *AccountDeletionMailer) link(path, token string) string {
	return m.studioURL + path + "#" + url.Values{sshKeyTokenParam: {token}}.Encode()
}

// confirmLink marks a delete-now, so the page it opens says what the person is about to do.
func (m *AccountDeletionMailer) confirmLink(token string, deleteNow bool) string {
	values := url.Values{sshKeyTokenParam: {token}}
	if deleteNow {
		values.Set("now", "1")
	}
	return m.studioURL + accountDeleteConfirmPath + "#" + values.Encode()
}

// DeletionRequested mails the cancel link.
func (m *AccountDeletionMailer) DeletionRequested(_ context.Context, address string, dueAt time.Time, cancelToken string) {
	data := email.AccountDeletionData{UserEmail: address, ProductName: m.productName, DueAt: dueAt, CancelURL: m.link(accountDeleteCancelPath, cancelToken)}
	m.later("account_delete_requested", address, func() (email.Message, error) { return email.BuildAccountDeletionRequestedEmail(data) })
}

// CancelLinkRenewed mails that same notice with a new link, in the caller, so the caller knows it went (EXC-1134).
func (m *AccountDeletionMailer) CancelLinkRenewed(ctx context.Context, address string, dueAt time.Time, cancelToken string) error {
	if !m.CanMail() {
		return email.ErrNotConfigured
	}
	msg, err := email.BuildAccountDeletionRequestedEmail(email.AccountDeletionData{UserEmail: address, ProductName: m.productName, DueAt: dueAt, CancelURL: m.link(accountDeleteCancelPath, cancelToken)})
	if err != nil {
		return err
	}
	msg.To = []string{address}
	messageID, err := m.sender.Send(ctx, msg)
	if err != nil {
		return err
	}
	logEmailSent("account_delete_requested", address, messageID, "")
	return nil
}

// DeletionConfirm mails the link an account with no password confirms with, in the request.
func (m *AccountDeletionMailer) DeletionConfirm(ctx context.Context, address, token string, deleteNow bool) error {
	if !m.CanMail() {
		return email.ErrNotConfigured
	}
	msg, err := email.BuildAccountDeletionConfirmEmail(email.AccountDeletionData{UserEmail: address, ProductName: m.productName,
		ConfirmURL: m.confirmLink(token, deleteNow), DeleteNow: deleteNow, ExpiresMin: int(accountdelete.ConfirmWindow.Minutes())})
	if err != nil {
		return err
	}
	msg.To = []string{address}
	messageID, err := m.sender.Send(ctx, msg)
	if err != nil {
		return err
	}
	logEmailSent("account_delete_confirm", address, messageID, "")
	return nil
}

// DeletionNowConfirm mails an account with no password the link that deletes it now during its grace period.
func (m *AccountDeletionMailer) DeletionNowConfirm(ctx context.Context, address, token string) error {
	if !m.CanMail() {
		return email.ErrNotConfigured
	}
	msg, err := email.BuildAccountDeleteNowConfirmEmail(email.AccountDeletionData{UserEmail: address, ProductName: m.productName,
		ConfirmURL: m.link(accountDeleteNowPath, token), ExpiresMin: int(accountdelete.ConfirmWindow.Minutes())})
	if err != nil {
		return err
	}
	msg.To = []string{address}
	messageID, err := m.sender.Send(ctx, msg)
	if err != nil {
		return err
	}
	logEmailSent("account_delete_now_confirm", address, messageID, "")
	return nil
}

// AccountDeleted mails the final notice.
func (m *AccountDeletionMailer) AccountDeleted(_ context.Context, address string) {
	data := email.AccountDeletionData{UserEmail: address, ProductName: m.productName}
	m.later("account_deleted", address, func() (email.Message, error) { return email.BuildAccountDeletedEmail(data) })
}

// TeamKeysRevoked tells each other owner of an org which of its keys a member's deletion revoked.
func (m *AccountDeletionMailer) TeamKeysRevoked(_ context.Context, owners []string, orgName, memberEmail string, keys []accountdelete.Key) {
	labels := make([]string, 0, len(keys))
	for _, key := range keys {
		labels = append(labels, keyLabel(key))
	}
	for _, owner := range owners {
		data := email.AccountDeletionData{UserEmail: owner, ProductName: m.productName, OrgName: orgName, MemberEmail: memberEmail, Keys: labels}
		m.later("account_delete_team_keys", owner, func() (email.Message, error) { return email.BuildTeamKeysRevokedEmail(data) })
	}
}

// OwnershipTransferred mails both sides of a transfer.
func (m *AccountDeletionMailer) OwnershipTransferred(transfer *accountdelete.Transfer) {
	for _, recipient := range []string{transfer.FromEmail, transfer.ToEmail} {
		// A deletion stuck long enough has its address hashed: nobody is behind it.
		if emailhash.IsHashed(recipient) {
			continue
		}
		data := email.AccountDeletionData{UserEmail: recipient, ProductName: m.productName, OrgName: transfer.OrgName, MemberEmail: transfer.ToEmail}
		m.later("org_ownership_transferred", recipient, func() (email.Message, error) { return email.BuildOwnershipTransferredEmail(data) })
	}
}

func keyLabel(key accountdelete.Key) string {
	kind := map[string]string{accountdelete.KeyS3: "S3 key", accountdelete.KeySiteDeploy: "site deploy token",
		accountdelete.KeyServiceAccount: "service account key"}[key.Kind]
	return kind + " " + strconv.Quote(key.Name)
}

// later builds and sends one mail off the request; a failure is logged.
func (m *AccountDeletionMailer) later(template, address string, build func() (email.Message, error)) {
	if !m.CanMail() || address == "" {
		return
	}
	m.run(func() {
		ctx, cancel := context.WithTimeout(context.Background(), backgroundMailDeadline)
		defer cancel()
		msg, err := build()
		if err != nil {
			log.Printf("ERROR: build %s mail: %v", template, err)
			return
		}
		msg.To = []string{address}
		messageID, err := m.sender.Send(ctx, msg)
		if err != nil {
			log.Printf("ERROR: send %s mail: %v", template, err)
			return
		}
		logEmailSent(template, address, messageID, "")
	})
}
