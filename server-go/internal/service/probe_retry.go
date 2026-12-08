package service

import (
	"context"
	"time"
)

// Defaults for how long a probe waits for a database that is not answering yet, and how often it asks again.
const (
	probeSettleWindow   = 20 * time.Second
	probeSettleInterval = 2 * time.Second
)

// retryWhileUnavailable runs attempt until it succeeds, fails in a way that says something about the database
// (a wrong password, a missing role: final, returned at once) or the window passes. Only a database that is not
// there to answer, as probeUnavailable reads it, is asked again: a recovered or restarted database needs a moment
// after it reports ready, and one refused connection must not undo a whole restore.
func retryWhileUnavailable(ctx context.Context, window, interval time.Duration, attempt func() error) error {
	deadline := time.Now().Add(window)
	for {
		err := attempt()
		if err == nil || !probeUnavailable(err) || time.Now().Add(interval).After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(interval):
		}
	}
}
