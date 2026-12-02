package containerstart

import (
	"context"
	"errors"
	"fmt"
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
