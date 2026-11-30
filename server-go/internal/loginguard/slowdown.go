package loginguard

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

// Slowdown makes guessing at one account cost time, and bounds it. Every
// attempt counts as a failure from the moment it begins, so attempts in flight
// together are counted together; a correct password clears the count. After a
// number of free failures inside a window each further attempt waits longer,
// up to a cap, and past a hard failure cap the account refuses attempts until
// the window passes. The wait never refuses a correct password; the hard cap is
// set high enough that spreading it over many addresses is expensive, and the
// Guard's per-address limit is what stops a single address.
//
// Identities of real accounts and names that match no account are counted under
// separate keys, so a flood of junk names never touches a real account's count.
// Counts expire with their window, and the table that holds them is swept by the
// leading replica.
type Slowdown struct {
	counter  ratelimit.Counter
	free     int
	step     time.Duration
	maxDelay time.Duration
	hardCap  int
	window   time.Duration
}

const (
	accountKeyPrefix = "slowdown|account|"
	unknownKeyPrefix = "slowdown|unknown|"
)

// NewSlowdown panics on values that make no sense, like New does.
func NewSlowdown(counter ratelimit.Counter, free int, step, maxDelay time.Duration, hardCap int, window time.Duration) *Slowdown {
	if counter == nil || free < 0 || step <= 0 || maxDelay < step || hardCap <= free || window <= 0 {
		panic(fmt.Sprintf("loginguard: slowdown counter %v free %d step %s cap %s hard cap %d window %s are invalid", counter, free, step, maxDelay, hardCap, window))
	}
	return &Slowdown{counter: counter, free: free, step: step, maxDelay: maxDelay, hardCap: hardCap, window: window}
}

func slowdownKey(identity string, known bool) string {
	if known {
		return accountKeyPrefix + normalise(identity)
	}
	return unknownKeyPrefix + normalise(identity)
}

// Begin counts an attempt at the identity and says how long it waits before its
// password is checked; res.Allowed is false when the account is over its failure
// cap. known says the identity is a real account. When the count cannot be read the
// attempt is refused with the error. Keep res to hand to Refund.
func (s *Slowdown) Begin(ctx context.Context, identity string, known bool) (delay time.Duration, res ratelimit.Result, err error) {
	res, err = s.counter.Take(ctx, slowdownKey(identity, known), s.hardCap, s.window)
	if err != nil {
		return 0, ratelimit.Result{}, err
	}
	if !res.Allowed {
		return 0, res, nil
	}
	if prior := res.Hits - 1; prior > s.free {
		delay = min(s.maxDelay, time.Duration(prior-s.free)*s.step)
	}
	return delay, res, nil
}

// Succeeded clears the identity's count after a correct password.
func (s *Slowdown) Succeeded(ctx context.Context, identity string) error {
	return s.counter.Clear(ctx, slowdownKey(identity, true), slowdownKey(identity, false))
}

// Refund gives back an attempt Begin counted when its password was never
// checked (refused for load). known must match the Begin call.
func (s *Slowdown) Refund(ctx context.Context, identity string, known bool, attempt ratelimit.Result) error {
	return s.counter.Refund(ctx, slowdownKey(identity, known), attempt.WindowStart)
}
