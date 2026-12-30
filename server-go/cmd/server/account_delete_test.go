package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// emptyAccountDeletion knows no account, so the route matrix reaches the handler and gets a plain refusal.
type emptyAccountDeletion struct{}

func (emptyAccountDeletion) Preview(context.Context, string) (*accountdelete.Holdings, error) {
	return nil, accountdelete.ErrNotFound
}

func (emptyAccountDeletion) Request(context.Context, string, bool) (*accountdelete.Outcome, error) {
	return nil, accountdelete.ErrNotFound
}

func (emptyAccountDeletion) StartConfirm(context.Context, *domain.User, bool) error {
	return accountdelete.ErrNotFound
}

func (emptyAccountDeletion) Confirm(context.Context, string, string) (*accountdelete.Outcome, error) {
	return nil, accountdelete.ErrTokenInvalid
}

func (emptyAccountDeletion) Cancel(context.Context, string) (*accountdelete.Cancelled, error) {
	return nil, accountdelete.ErrTokenInvalid
}

func (emptyAccountDeletion) PendingAccount(context.Context, string) (string, error) {
	return "", accountdelete.ErrTokenInvalid
}

func (emptyAccountDeletion) StartDeleteNowConfirm(context.Context, string) error {
	return accountdelete.ErrTokenInvalid
}

func (emptyAccountDeletion) DeleteNowWithPassword(context.Context, string) (*accountdelete.Outcome, error) {
	return nil, accountdelete.ErrTokenInvalid
}

func (emptyAccountDeletion) DeleteNowWithLink(context.Context, string) (*accountdelete.Outcome, error) {
	return nil, accountdelete.ErrTokenInvalid
}

// noStuckAccounts lists no stuck deletion, so the route matrix reaches the list and gets an empty page.
type noStuckAccounts struct{}

func (noStuckAccounts) StuckAccountDeletions(context.Context) ([]adminconsole.StuckAccountBrief, error) {
	return nil, nil
}

func matrixAccountDelete() accountDeleteParts {
	return accountDeleteParts{handler: handler.NewAccountDeleteHandler(emptyAccountDeletion{}), stuckAccounts: noStuckAccounts{}}
}

func (emptyAccountDeletion) HandOverChoice(context.Context, string, string) (*accountdelete.HandOverChoice, error) {
	return &accountdelete.HandOverChoice{}, nil
}

func (emptyAccountDeletion) HandOverStuck(context.Context, string, string, string, string) (*accountdelete.Transfer, error) {
	return &accountdelete.Transfer{}, nil
}

// The deletion keeps a project it began stopping as queued only on the stop's own failure.
func TestScheduleError_MarksOnlyAStopThatFailedPartWay(t *testing.T) {
	stopFailed := fmt.Errorf("%w: backup timed out", service.ErrDeletionStopFailed)
	if err := scheduleError(stopFailed); !errors.Is(err, accountdelete.ErrProjectStopFailed) || !errors.Is(err, service.ErrDeletionStopFailed) {
		t.Fatalf("a failed stop: %v", err)
	}
	if err := scheduleError(service.ErrProjectOperationRunning); errors.Is(err, accountdelete.ErrProjectStopFailed) {
		t.Fatalf("another operation holding the project is not this deletion's stop: %v", err)
	}
	if scheduleError(nil) != nil {
		t.Fatal("success became an error")
	}
}

func TestAccountDeleteLease_OutlastsThePause(t *testing.T) {
	if got := accountDeleteLease(10 * time.Minute); got != accountdelete.DefaultLease {
		t.Fatalf("default pause timeout: lease %v", got)
	}
	if got := accountDeleteLease(30 * time.Minute); got != 2*time.Hour {
		t.Fatalf("a long pause timeout: lease %v, want 4 times it", got)
	}
}

// A project the user's own delete is stopping carries the reason the deletion reads.
func TestPauseReasonDeletion_MatchesTheProjectDelete(t *testing.T) {
	if accountdelete.PauseReasonDeletion != service.PauseReasonDeletion {
		t.Fatalf("%q vs %q", accountdelete.PauseReasonDeletion, service.PauseReasonDeletion)
	}
}

// The account deletion records the due date the project's schedule set, so a cancel restores that date only.
func TestScheduledDue_IsTheDateTheScheduleSet(t *testing.T) {
	due := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	got, err := scheduledDue(&domain.DatabaseInstance{DeletionDueAt: &due}, nil)
	if err != nil || got == nil || !got.Equal(due) {
		t.Fatalf("due %v err %v, want %v", got, err, due)
	}
	stopFailed := fmt.Errorf("%w: backup timed out", service.ErrDeletionStopFailed)
	if got, err := scheduledDue(nil, stopFailed); got != nil || !errors.Is(err, accountdelete.ErrProjectStopFailed) {
		t.Fatalf("a failed stop: due %v err %v", got, err)
	}
	if got, err := scheduledDue(nil, nil); got != nil || err != nil {
		t.Fatalf("a project deleted at once: due %v err %v", got, err)
	}
}
