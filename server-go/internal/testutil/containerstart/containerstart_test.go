package containerstart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
)

const portBindMessage = "driver failed programming external connectivity on endpoint loki: Error starting userland proxy: listen tcp4 0.0.0.0:32771: bind: address already in use"

func TestIsPortBindError(t *testing.T) {
	cases := map[string]struct {
		err  error
		want bool
	}{
		"docker's bind failure":     {errors.New(portBindMessage), true},
		"wrapped by testcontainers": {fmt.Errorf("create container: %w", errors.New(portBindMessage)), true},
		"image pull":                {errors.New("pull access denied"), false},
		"readiness timeout":         {errors.New("context deadline exceeded"), false},
		"no error":                  {nil, false},
	}
	for name, tc := range cases {
		if got := IsPortBindError(tc.err); got != tc.want {
			t.Errorf("%s: IsPortBindError = %v, want %v", name, got, tc.want)
		}
	}
}

func TestStartRetriesOnlyThePortBindFailureAndStopsAfterThreeTries(t *testing.T) {
	ctx := context.Background()
	t.Run("a bind failure then success", func(t *testing.T) {
		tries, terminated := 0, 0
		got, err := Start(ctx, func() (string, error) {
			tries++
			if tries < 3 {
				return "half-made", errors.New(portBindMessage)
			}
			return "ready", nil
		}, func(context.Context, string) { terminated++ })
		if err != nil || got != "ready" || tries != 3 || terminated != 2 {
			t.Errorf("got %q %v after %d tries, %d terminated", got, err, tries, terminated)
		}
	})
	t.Run("a bind failure every time gives up after three tries", func(t *testing.T) {
		tries := 0
		_, err := Start(ctx, func() (string, error) { tries++; return "", errors.New(portBindMessage) }, func(context.Context, string) {})
		if err == nil || tries != MaxTries {
			t.Errorf("err %v after %d tries, want a failure after %d", err, tries, MaxTries)
		}
	})
	t.Run("any other failure is not retried", func(t *testing.T) {
		tries := 0
		_, err := Start(ctx, func() (string, error) { tries++; return "", errors.New("pull access denied") }, func(context.Context, string) {})
		if err == nil || tries != 1 {
			t.Errorf("err %v after %d tries, want one", err, tries)
		}
	})
}

// k3s now and then shuts itself down while starting (its cloud controller asks for a right not yet granted).
const startupExitMessage = "run k3s: generic container: start container: started hook: wait until ready: container exited with code 0"

func TestStartTriesAgainWhenTheContainerExitedBeforeItWasReady(t *testing.T) {
	tries := 0
	got, err := Start(context.Background(), func() (string, error) {
		tries++
		if tries == 1 {
			return "half-made", errors.New(startupExitMessage)
		}
		return "ready", nil
	}, func(context.Context, string) {})
	if err != nil || got != "ready" || tries != 2 {
		t.Errorf("got %q %v after %d tries", got, err, tries)
	}
}

func TestEveryRetryIsLogged(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	_, _ = Start(context.Background(), func() (string, error) { return "", errors.New(startupExitMessage) }, func(context.Context, string) {})
	if got := strings.Count(logged.String(), "trying again"); got != MaxTries-1 {
		t.Errorf("%d retries logged, want %d: %s", got, MaxTries-1, logged.String())
	}
}
