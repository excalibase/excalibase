package storage

import (
	"context"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

var (
	// ErrStudioMFAEnrolled refuses starting an enrolment on an account that already has a factor.
	ErrStudioMFAEnrolled = errors.New("two-step sign-in is already on")
	// ErrStudioMFANotPending is returned when there is no half-finished enrolment to confirm.
	ErrStudioMFANotPending = errors.New("no two-step enrolment is waiting to be confirmed")
	// ErrStudioMFAChallengeInvalid is returned for an interim token that is unknown, spent, expired or out of attempts.
	ErrStudioMFAChallengeInvalid = errors.New("sign-in step is invalid or has expired")
)

// StudioMFAStore keeps Studio accounts' second sign-in step (EXC-14). The
// secret lives in the vault; this holds the state around it.
type StudioMFAStore interface {
	// StudioMFA returns the account's factor row, nil when it has none.
	StudioMFA(ctx context.Context, userID string) (*domain.StudioMFA, error)
	// BeginStudioMFA starts or restarts an enrolment; an enrolled account gets ErrStudioMFAEnrolled.
	BeginStudioMFA(ctx context.Context, userID string) error
	// ConfirmStudioMFA turns a pending enrolment on, remembering the step of the confirming code and
	// replacing the recovery codes with the given hashes. No pending row gives ErrStudioMFANotPending.
	ConfirmStudioMFA(ctx context.Context, userID string, step int64, recoveryHashes []string, now time.Time) error
	// RemoveStudioMFA deletes the factor, its recovery codes and open challenges; absent is not an error.
	RemoveStudioMFA(ctx context.Context, userID string) error
	// UseStudioMFAStep records a matched step; false when it is not later than the last one used.
	UseStudioMFAStep(ctx context.Context, userID string, step int64) (bool, error)
	// UseStudioRecoveryCode spends one unused code; false when the hash matches none.
	UseStudioRecoveryCode(ctx context.Context, userID, hash string, now time.Time) (bool, error)
	// RecordStudioMFAFailure counts a wrong code and, at maxFailures, locks the factor for lockFor.
	RecordStudioMFAFailure(ctx context.Context, userID string, now time.Time, maxFailures int, lockFor time.Duration) (*domain.StudioMFA, error)
	// ClearStudioMFAFailures zeroes the count after a right code.
	ClearStudioMFAFailures(ctx context.Context, userID string) error

	// CreateStudioMFAChallenge stores the hash of an interim token.
	CreateStudioMFAChallenge(ctx context.Context, tokenHash, userID string, expiresAt time.Time) error
	// StudioMFAChallengeUser names the account a live challenge belongs to.
	StudioMFAChallengeUser(ctx context.Context, tokenHash string, now time.Time) (string, error)
	// FailStudioMFAChallenge counts a wrong code against the token and spends it at maxAttempts.
	FailStudioMFAChallenge(ctx context.Context, tokenHash string, maxAttempts int) error
	// ConsumeStudioMFAChallenge spends a live token exactly once, answering its account.
	ConsumeStudioMFAChallenge(ctx context.Context, tokenHash string, now time.Time) (string, error)
}
