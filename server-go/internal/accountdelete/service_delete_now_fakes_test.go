package accountdelete

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// fakeDeleteNowStore is what the fake store keeps for the delete-now choice: the choice an open confirmation carries.
type fakeDeleteNowStore struct{ confirmNow bool }

// applyDeleteNow makes the request due now, with no cancel link, when it or the confirmation it spends says delete now.
func (f *fakeStore) applyDeleteNow(req *Request) bool {
	deleteNow := req.DeleteNow || req.ConfirmHash != "" && f.confirmNow
	if deleteNow {
		req.DeleteNow, req.DueAt, req.CancelHash = true, req.Now, ""
	}
	return deleteNow
}

// fakeDeleteNowProjects are the projects deleted now, and the error that answers for them when set.
type fakeDeleteNowProjects struct {
	deleted   []string
	deleteErr error
}

// fakeDeleteNowMail is the token of the second mailed link.
type fakeDeleteNowMail struct{ nowTok string }

func (f *fakeStore) SaveDeletionConfirm(_ context.Context, _, hash string, _ time.Time, deleteNow bool) error {
	f.confirm = hash
	f.confirmNow = deleteNow
	return nil
}

// PendingAccount, SaveExpediteConfirm and ExpediteDeletion answer as the real store does for the one pending
// deletion the fake holds: a token that is not its own is ErrTokenInvalid.
func (f *fakeStore) PendingAccount(_ context.Context, cancelHash string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pending == nil || f.pending.CancelHash == "" || f.pending.CancelHash != cancelHash || !f.pending.DueAt.After(f.dbNow) {
		return "", ErrTokenInvalid
	}
	return f.pending.UserID, nil
}

func (f *fakeStore) SaveExpediteConfirm(ctx context.Context, cancelHash, confirmHash string, _ time.Time) (string, error) {
	if _, err := f.PendingAccount(ctx, cancelHash); err != nil {
		return "", err
	}
	f.confirm = confirmHash
	return testEmail, nil
}

func (f *fakeStore) ExpediteDeletion(_ context.Context, key ExpediteKey) (*Expedited, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	byPassword := key.CancelHash != "" && f.pending != nil && f.pending.CancelHash == key.CancelHash
	byLink := key.ConfirmHash != "" && f.confirm == key.ConfirmHash
	if f.pending == nil || !f.pending.DueAt.After(f.dbNow) || f.pending.DeleteNow || !byPassword && !byLink {
		return nil, ErrTokenInvalid
	}
	if f.busy {
		return nil, ErrBusy
	}
	projects := []string{}
	for _, p := range f.holdings.Projects {
		projects = append(projects, p.ID)
	}
	f.pending.DeleteNow, f.pending.DueAt, f.pending.CancelHash, f.confirm = true, f.dbNow, "", ""
	return &Expedited{UserID: f.pending.UserID, Email: testEmail, Projects: projects}, nil
}

func (p *fakeProjects) DeleteProjectNow(_ context.Context, id string) error {
	if p.deleteErr != nil {
		return p.deleteErr
	}
	p.deleted = append(p.deleted, id)
	p.status[id] = string(domain.StatusDeleting)
	return nil
}

func (n *fakeNotifier) DeletionNowConfirm(_ context.Context, _, token string) error {
	n.nowTok = token
	return nil
}

func (f *fakeStore) OwnsProject(context.Context, string, string) (bool, error) { return true, nil }
