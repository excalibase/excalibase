package accountdelete

import "context"

// The delete-now choice during the grace period (EXC-1111c). The account is switched off then, so the holder
// comes in with the mailed cancel token: the holder's password and second step are checked first (by the
// handler), and an account with no password confirms through a second mailed link instead.

// PendingAccount names the account whose pending deletion the cancel token belongs to; ErrTokenInvalid for
// every token that is unknown, spent, expired or past its grace.
func (s *Service) PendingAccount(ctx context.Context, cancelToken string) (string, error) {
	if cancelToken == "" {
		return "", ErrTokenInvalid
	}
	return s.deps.Store.PendingAccount(ctx, HashToken(cancelToken))
}

// StartDeleteNowConfirm mails the account's address the second link an account with no password deletes now with.
func (s *Service) StartDeleteNowConfirm(ctx context.Context, cancelToken string) error {
	if cancelToken == "" {
		return ErrTokenInvalid
	}
	if !s.canMail() {
		return ErrMailUnavailable
	}
	token, hash, err := mintToken()
	if err != nil {
		return err
	}
	address, err := s.deps.Store.SaveExpediteConfirm(ctx, HashToken(cancelToken), hash, s.now().UTC().Add(ConfirmWindow))
	if err != nil {
		return err
	}
	return s.deps.Notifier.DeletionNowConfirm(ctx, address, token)
}

// DeleteNowWithPassword deletes an account whose password was just checked, during its grace period.
func (s *Service) DeleteNowWithPassword(ctx context.Context, cancelToken string) (*Outcome, error) {
	if cancelToken == "" {
		return nil, ErrTokenInvalid
	}
	return s.expedite(ctx, ExpediteKey{CancelHash: HashToken(cancelToken)})
}

// DeleteNowWithLink deletes an account with no password with the token of the second mailed link.
func (s *Service) DeleteNowWithLink(ctx context.Context, confirmToken string) (*Outcome, error) {
	if confirmToken == "" {
		return nil, ErrTokenInvalid
	}
	return s.expedite(ctx, ExpediteKey{ConfirmHash: HashToken(confirmToken)})
}

func (s *Service) expedite(ctx context.Context, key ExpediteKey) (*Outcome, error) {
	done, err := s.deps.Store.ExpediteDeletion(ctx, key)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	s.audit(ctx, AuditDeleteNow, done.UserID, done.UserID, map[string]any{"projects": done.Projects, "duringGrace": true})
	detached := context.WithoutCancel(ctx)
	s.background(func() {
		s.schedule(detached, done.UserID, done.Projects, true)
		s.purgeAfterDeleteNow(detached, done.UserID)
	})
	return &Outcome{DueAt: now, DeleteNow: true}, nil
}
