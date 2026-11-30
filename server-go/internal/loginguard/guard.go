// Package loginguard bounds password guesses per account, independent of the
// address they come from, so rotating IPs does not buy more guesses. Its counts
// live in a ratelimit.Counter, which in production is shared by every replica.
package loginguard

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

// Guard allows `limit` sign-in attempts per identity in a fixed window that
// starts at the first attempt. A success clears the identity's count.
type Guard struct {
	counter ratelimit.Counter
	limit   int
	window  time.Duration
}

const guardKeyPrefix = "loginguard|"

// New panics on a non-positive limit or window: a guard that allows nothing
// or forgets nothing is a wiring mistake, not a policy.
func New(counter ratelimit.Counter, limit int, window time.Duration) *Guard {
	if counter == nil || limit < 1 || window <= 0 {
		panic(fmt.Sprintf("loginguard: counter %v, limit %d and window %s must be set and positive", counter, limit, window))
	}
	return &Guard{counter: counter, limit: limit, window: window}
}

// Attempt counts a sign-in attempt; res.Allowed says whether it may proceed. It is
// counted before the password is checked, so concurrent guesses cannot all
// pass before the first failure lands. When the count cannot be read the
// attempt is refused and the error says why: a guard that cannot count must
// not let guesses through. Keep res to hand to Refund.
func (g *Guard) Attempt(ctx context.Context, identity string) (ratelimit.Result, error) {
	res, err := g.counter.Take(ctx, guardKeyPrefix+normalise(identity), g.limit, g.window)
	if err != nil {
		return ratelimit.Result{}, err
	}
	return res, nil
}

// Succeeded clears the identity's count after a correct password.
func (g *Guard) Succeeded(ctx context.Context, identity string) error {
	return g.counter.Clear(ctx, guardKeyPrefix+normalise(identity))
}

// Refund gives back an attempt whose password was never checked (the check
// was refused for load), so a flood cannot lock an account by crowding it out.
// attempt is what Attempt returned; a refund after the window moved on is ignored.
func (g *Guard) Refund(ctx context.Context, identity string, attempt ratelimit.Result) error {
	return g.counter.Refund(ctx, guardKeyPrefix+normalise(identity), attempt.WindowStart)
}

func normalise(identity string) string {
	return strings.ToLower(strings.TrimSpace(identity))
}
