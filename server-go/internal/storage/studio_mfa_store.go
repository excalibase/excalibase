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
	// ErrStudioMFANotEnrolled is returned when a change needs the second step on and the account has it off.
	ErrStudioMFANotEnrolled = errors.New("two-step sign-in is not on")
	// ErrStudioMFAChallengeInvalid is returned for an interim token that is unknown, spent, expired or out of attempts.
	ErrStudioMFAChallengeInvalid = errors.New("sign-in step is invalid or has expired")
	// ErrStudioMFALocked is returned when too many wrong codes have the factor shut; the code is not checked.
	ErrStudioMFALocked = errors.New("second step is locked")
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
	// ReplaceStudioRecoveryCodes swaps all of an enrolled account's recovery codes for the given hashes in
	// one transaction (EXC-990). An account without the second step on gets ErrStudioMFANotEnrolled.
	ReplaceStudioRecoveryCodes(ctx context.Context, userID string, recoveryHashes []string) error
	// StudioRecoveryCodesLeft counts the account's unused recovery codes.
	StudioRecoveryCodesLeft(ctx context.Context, userID string) (int, error)
	// RemoveStudioMFA deletes the factor, its recovery codes and open challenges; absent is not an error.
	RemoveStudioMFA(ctx context.Context, userID string) error
	// UseStudioMFAStep records a matched step; false when it is not later than the last one used.
	UseStudioMFAStep(ctx context.Context, userID string, step int64) (bool, error)
	// UseStudioRecoveryCode spends one unused code; false when the hash matches none.
	UseStudioRecoveryCode(ctx context.Context, userID, hash string, now time.Time) (bool, error)
	// ReserveStudioMFAAttempt counts a guess BEFORE the code is checked, in one statement, so parallel
	// guesses cannot all pass a lock check first: only maxFailures calls succeed between two right codes.
	// The call that reaches the limit still checks its code and locks the factor for lockFor behind it.
	// A locked factor gives ErrStudioMFALocked; an account with no factor row gives (nil, nil).
	ReserveStudioMFAAttempt(ctx context.Context, userID string, now time.Time, maxFailures int, lockFor time.Duration) (*domain.StudioMFA, error)
	// ClearStudioMFAFailures zeroes the count after a right code.
	ClearStudioMFAFailures(ctx context.Context, userID string) error

	// CreateStudioMFAChallenge stores the hash of an interim token.
	CreateStudioMFAChallenge(ctx context.Context, tokenHash, userID string, expiresAt time.Time) error
	// StudioMFAChallengeUser names the account a live challenge belongs to.
	StudioMFAChallengeUser(ctx context.Context, tokenHash string, now time.Time) (string, error)
	// ReserveStudioMFAChallengeAttempt counts a guess against a live token before the code is checked, in
	// one statement; the token refuses once maxAttempts are used. It answers the token's account.
	ReserveStudioMFAChallengeAttempt(ctx context.Context, tokenHash string, now time.Time, maxAttempts int) (string, error)
	// ConsumeStudioMFAChallenge spends a live token exactly once, answering its account.
	ConsumeStudioMFAChallenge(ctx context.Context, tokenHash string, now time.Time) (string, error)
}
