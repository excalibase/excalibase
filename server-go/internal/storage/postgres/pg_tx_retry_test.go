package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lib/pq"
)

var quickRetry = txRetry{attempts: 4, backoff: time.Millisecond}

func TestRetryConflicts_RunsAgainAfterADeadlockOrASerializationFailure(t *testing.T) {
	for _, code := range []string{"40P01", "40001"} {
		t.Run(code, func(t *testing.T) {
			runs := 0
			got, err := retryConflicts(context.Background(), quickRetry, func() (string, error) {
				runs++
				if runs < 3 {
					return "", fmt.Errorf("revoke keys: %w", &pq.Error{Code: pq.ErrorCode(code)})
				}
				return "done", nil
			})
			if err != nil || got != "done" || runs != 3 {
				t.Fatalf("got %q, %v after %d runs; want done after 3", got, err, runs)
			}
		})
	}
}

func TestRetryConflicts_GivesUpAfterTheLastAttempt(t *testing.T) {
	runs := 0
	conflict := &pq.Error{Code: "40P01"}
	_, err := retryConflicts(context.Background(), quickRetry, func() (int, error) {
		runs++
		return 0, conflict
	})
	if !errors.Is(err, conflict) || runs != quickRetry.attempts {
		t.Fatalf("got %v after %d runs; want the deadlock after %d", err, runs, quickRetry.attempts)
	}
}

func TestRetryConflicts_DoesNotRetryOtherErrors(t *testing.T) {
	for name, failure := range map[string]error{
		"unique violation": &pq.Error{Code: "23505"},
		"plain error":      errors.New("deadlock detected, but not from Postgres"),
	} {
		t.Run(name, func(t *testing.T) {
			runs := 0
			_, err := retryConflicts(context.Background(), quickRetry, func() (int, error) {
				runs++
				return 0, failure
			})
			if !errors.Is(err, failure) || runs != 1 {
				t.Fatalf("got %v after %d runs; want the error after 1", err, runs)
			}
		})
	}
}

func TestRetryConflicts_StopsWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	runs := 0
	_, err := retryConflicts(ctx, txRetry{attempts: 5, backoff: time.Hour}, func() (int, error) {
		runs++
		cancel()
		return 0, &pq.Error{Code: "40001"}
	})
	if !errors.Is(err, context.Canceled) || runs != 1 {
		t.Fatalf("got %v after %d runs; want the cancellation after 1", err, runs)
	}
}

func TestRetryConflicts_WaitsLongerEachTimeWithinABound(t *testing.T) {
	retry := txRetry{attempts: 5, backoff: 10 * time.Millisecond}
	for attempt := 1; attempt < retry.attempts; attempt++ {
		base := retry.backoff << (attempt - 1)
		for range 50 {
			wait := retry.wait(attempt)
			if wait < base || wait > 2*base {
				t.Fatalf("attempt %d waits %v; want between %v and %v", attempt, wait, base, 2*base)
			}
		}
	}
}
