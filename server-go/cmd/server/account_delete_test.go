package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
)

// emptyAccountDeletion knows no account, so the route matrix reaches the handler and gets a plain refusal.
type emptyAccountDeletion struct{}

func (emptyAccountDeletion) Preview(context.Context, string) (*accountdelete.Holdings, error) {
	return nil, accountdelete.ErrNotFound
}

func (emptyAccountDeletion) Request(context.Context, string) (*accountdelete.Outcome, error) {
	return nil, accountdelete.ErrNotFound
}

func (emptyAccountDeletion) StartConfirm(context.Context, *domain.User) error {
	return accountdelete.ErrNotFound
}

func (emptyAccountDeletion) Confirm(context.Context, string, string) (*accountdelete.Outcome, error) {
	return nil, accountdelete.ErrTokenInvalid
}

func (emptyAccountDeletion) Cancel(context.Context, string) (*accountdelete.Cancelled, error) {
	return nil, accountdelete.ErrTokenInvalid
}

func matrixAccountDelete() accountDeleteParts {
	return accountDeleteParts{handler: handler.NewAccountDeleteHandler(emptyAccountDeletion{})}
}
