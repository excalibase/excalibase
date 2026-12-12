package storage

import (
	"context"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

var (
	// ErrStudioEmailChangeInvalid is a confirm or undo link that is unknown, spent, expired,
	// asked for by another account, or no longer matches the account's address.
	ErrStudioEmailChangeInvalid = errors.New("the link is invalid or has expired")
	// ErrStudioEmailTaken is a confirm or undo whose address another account now holds.
	ErrStudioEmailTaken = errors.New("that address is no longer available")
	// ErrStudioEmailChangeTooSoon is a new change while the last one can still be undone from the old address.
	ErrStudioEmailChangeTooSoon = errors.New("the address changed recently; it can change again once the undo window ends")
)

// StudioEmailChangeStore keeps Studio accounts' changes of address (EXC-988).
// Only hashes of the links are stored.
type StudioEmailChangeStore interface {
	// CreateStudioEmailChange files a change and drops any the account had not confirmed: one open change per account.
	// While a confirmed change can still be undone it files nothing and answers ErrStudioEmailChangeTooSoon.
	CreateStudioEmailChange(ctx context.Context, change *domain.StudioEmailChange, tokenHash string) error
	// PendingStudioEmailChange returns the account's open, unexpired change, nil when there is none.
	PendingStudioEmailChange(ctx context.Context, userID string, now time.Time) (*domain.StudioEmailChange, error)
	// CancelStudioEmailChange drops the account's unconfirmed changes and says whether there was one.
	CancelStudioEmailChange(ctx context.Context, userID string) (bool, error)
	// ConfirmStudioEmailChange spends the link of userID's own change and moves the account to the
	// new address in one transaction, spending the account's open reset and verification links.
	ConfirmStudioEmailChange(ctx context.Context, userID, tokenHash, revertHash string, now time.Time) (*domain.StudioEmailChange, error)
	// RevertStudioEmailChange spends an undo link and moves the account back, setting passwordHash,
	// while the account still holds the address the change set. In the same commit it moves the account's
	// credential generation on and takes every credential in the registry (pg_user_credentials.go); the SDK
	// keys it returns are revoked in excalibase-auth by the caller.
	RevertStudioEmailChange(ctx context.Context, revertHash, passwordHash string, now time.Time) (*domain.StudioEmailRevert, error)
	// UndoneStudioEmailChange returns a page of the access changes the account's last undo recorded instead of
	// rolling back, with their total and count by kind; nil when no undo ended within domain.StudioUndoReviewTTL before now.
	UndoneStudioEmailChange(ctx context.Context, userID string, now time.Time, page domain.UndoReviewPage) (*domain.StudioEmailUndoReview, error)
}

// SDKKeyLedgerStore keeps who made each SDK key; excalibase-auth mints the keys and keeps no maker.
type SDKKeyLedgerStore interface {
	// RecordSDKKeyMade files the maker of a key, refused once the maker's credential generation
	// moved on since the request read it.
	RecordSDKKeyMade(ctx context.Context, made domain.SDKKeyMade) error
	SDKKeyRevokeLedger
}

// SDKKeyRevokeLedger keeps the SDK keys an undo took until excalibase-auth revokes them.
type SDKKeyRevokeLedger interface {
	// ClaimSDKKeyRevokes leases up to limit keys whose revoke is due at now to the caller.
	ClaimSDKKeyRevokes(ctx context.Context, now time.Time, limit int) ([]domain.SDKKeyMade, error)
	// DelaySDKKeyRevoke puts off the next try of a revoke that failed at now, with a bounded backoff.
	DelaySDKKeyRevoke(ctx context.Context, made domain.SDKKeyMade, now time.Time) error
	// ForgetRevokedSDKKey drops the record of a key excalibase-auth has revoked.
	ForgetRevokedSDKKey(ctx context.Context, made domain.SDKKeyMade) error
}
