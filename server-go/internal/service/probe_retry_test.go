package service

import (
	"context"
	"errors"
	"io"
	"syscall"
	"testing"
	"time"
)

var errRefused = errors.Join(errors.New("dial"), syscall.ECONNREFUSED)

func TestRetryWhileUnavailable_WaitsOutADatabaseThatIsNotThereYet(t *testing.T) {
	calls := 0
	err := retryWhileUnavailable(context.Background(), time.Second, time.Millisecond, func() error {
		calls++
		if calls < 3 {
			return errRefused
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Fatalf("err %v after %d calls, want success on the third", err, calls)
	}
}

func TestRetryWhileUnavailable_NeverRetriesAnAnswerThatIsFinal(t *testing.T) {
	calls := 0
	wrong := errors.New("password authentication failed")
	err := retryWhileUnavailable(context.Background(), time.Second, time.Millisecond, func() error {
		calls++
		return wrong
	})
	if !errors.Is(err, wrong) || calls != 1 {
		t.Fatalf("err %v after %d calls, want the first answer, once", err, calls)
	}
}

func TestRetryWhileUnavailable_GivesTheLastErrorWhenTheWindowPasses(t *testing.T) {
	calls := 0
	err := retryWhileUnavailable(context.Background(), 30*time.Millisecond, 5*time.Millisecond, func() error {
		calls++
		return io.ErrUnexpectedEOF
	})
	if !errors.Is(err, io.ErrUnexpectedEOF) || calls < 2 {
		t.Fatalf("err %v after %d calls", err, calls)
	}
}

func TestRetryWhileUnavailable_StopsWhenTheCallerGivesUp(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	err := retryWhileUnavailable(ctx, time.Minute, time.Millisecond, func() error {
		calls++
		cancel()
		return errRefused
	})
	if err == nil || calls != 1 {
		t.Fatalf("err %v after %d calls", err, calls)
	}
}
