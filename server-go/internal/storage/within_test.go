package storage

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWithin_AnswersWhenTheReadIgnoresItsDeadline(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	_, err := Within(context.Background(), 20*time.Millisecond, func(context.Context) (int, error) {
		<-release
		return 1, nil
	})
	if !IsUnavailable(err) {
		t.Fatalf("got %v, want an unavailable read", err)
	}
}

func TestWithin_PassesTheReadsAnswerThrough(t *testing.T) {
	failed := errors.New("no rows of that kind")
	got, err := Within(context.Background(), time.Second, func(context.Context) (int, error) { return 7, failed })
	if got != 7 || !errors.Is(err, failed) {
		t.Fatalf("got %d, %v", got, err)
	}
}

func TestWithin_APanicIsAnErrorNotACrash(t *testing.T) {
	_, err := Within(context.Background(), time.Second, func(context.Context) (int, error) { panic("boom") })
	if err == nil {
		t.Fatal("want an error")
	}
}
