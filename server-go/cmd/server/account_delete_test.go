package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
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
