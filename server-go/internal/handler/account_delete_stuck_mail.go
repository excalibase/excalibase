package handler

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/email"
)

var _ accountdelete.StuckNotifier = (*AccountDeletionMailer)(nil)

// DeletionStuck mails the holder of a delete-now that could not finish within a day (EXC-1127). It is sent in
// the sweep, not off a request, and a failure is returned: the sweep gives its claim back and tries again.
func (m *AccountDeletionMailer) DeletionStuck(ctx context.Context, address string, notice accountdelete.StuckNotice) error {
	if !m.CanMail() {
		return email.ErrNotConfigured
	}
	msg, err := email.BuildAccountDeletionStuckEmail(email.AccountDeletionData{UserEmail: address, ProductName: m.productName,
		StuckProjects: notice.Projects, StuckOrgs: notice.Orgs})
	if err != nil {
		return err
	}
	msg.To = []string{address}
	messageID, err := m.sender.Send(ctx, msg)
	if err != nil {
		return err
	}
	logEmailSent("account_delete_stuck", address, messageID, "")
	return nil
}
