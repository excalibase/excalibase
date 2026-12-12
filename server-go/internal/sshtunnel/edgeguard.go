package sshtunnel

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EdgeStore keeps the failure counts and the bans of the bastion's shared port.
type EdgeStore interface {
	// AddFailures adds each network's failures to the current minute and
	// returns each one's sum over the window, every replica's reports included.
	AddFailures(ctx context.Context, failures map[netip.Prefix]int64, at time.Time, window time.Duration) (map[netip.Prefix]int64, error)
	// LoginFacts reads the recent logins a network is judged on; Failures is left zero.
	LoginFacts(ctx context.Context, network netip.Prefix, now time.Time, rules domain.SSHEdgeBanRules) (domain.SSHEdgeFacts, error)
	// PlaceEdgeBan bans network unless a ban is already in force, doubling the
	// last one while it is kept; it reports whether a ban was placed.
	PlaceEdgeBan(ctx context.Context, network netip.Prefix, note string, now time.Time, rules domain.SSHEdgeBanRules) (bool, error)
}

// FailureGuard turns reported failed logins into bans.
type FailureGuard interface {
	Observe(ctx context.Context, events []AuthEvent) (EdgeResult, error)
}

// EdgeResult says what one observation did.
type EdgeResult struct {
	Placed  int
	Skipped map[domain.SSHEdgeSkip]int
}

// EdgeGuard bans a source address from the bastion's port when its failed
// logins cross the rules' threshold. Bans are decided here, on the control
// plane, from the counts of every replica; the bastion only reports and pulls.
type EdgeGuard struct {
	store EdgeStore
	rules domain.SSHEdgeBanRules
	now   func() time.Time
}

var errNoEdgeStore = errors.New("ssh edge guard: a store is required")

// NewEdgeGuard refuses a missing store or rules that cannot ban sanely.
func NewEdgeGuard(store EdgeStore, rules domain.SSHEdgeBanRules) (*EdgeGuard, error) {
	if store == nil {
		return nil, errNoEdgeStore
	}
	if err := rules.Validate(); err != nil {
		return nil, err
	}
	return &EdgeGuard{store: store, rules: rules, now: time.Now}, nil
}

// Observe counts the failed logins in events and judges every network whose
// window sum reached the threshold. Any other outcome counts nothing. A read
// that fails stops the observation and bans nothing more.
func (g *EdgeGuard) Observe(ctx context.Context, events []AuthEvent) (EdgeResult, error) {
	result := EdgeResult{Skipped: map[domain.SSHEdgeSkip]int{}}
	failures := failuresByNetwork(events)
	if len(failures) == 0 {
		return result, nil
	}
	now := g.now()
	sums, err := g.store.AddFailures(ctx, failures, now, g.rules.Window)
	if err != nil {
		return result, fmt.Errorf("ssh edge guard: count failures: %w", err)
	}
	for network, sum := range sums {
		if sum < int64(g.rules.Threshold) {
			continue
		}
		if err := g.judge(ctx, network, sum, now, &result); err != nil {
			return result, err
		}
	}
	return result, nil
}

func (g *EdgeGuard) judge(ctx context.Context, network netip.Prefix, failures int64, now time.Time, result *EdgeResult) error {
	facts, err := g.store.LoginFacts(ctx, network, now, g.rules)
	if err != nil {
		return fmt.Errorf("ssh edge guard: login facts: %w", err)
	}
	facts.Failures = failures
	if skip := g.rules.Judge(network, facts); skip != domain.SSHEdgeBan {
		result.Skipped[skip]++
		return nil
	}
	note := fmt.Sprintf("%d failed logins in %s", failures, g.rules.Window)
	placed, err := g.store.PlaceEdgeBan(ctx, network, note, now, g.rules)
	if err != nil {
		return fmt.Errorf("ssh edge guard: place ban: %w", err)
	}
	if placed {
		result.Placed++
	}
	return nil
}

// failuresByNetwork sums the failed logins per network; an address that does
// not parse was refused by the report's checks already and is left out.
func failuresByNetwork(events []AuthEvent) map[netip.Prefix]int64 {
	failures := map[netip.Prefix]int64{}
	for _, event := range events {
		if event.Outcome != OutcomeAuthFailed {
			continue
		}
		network, err := domain.SSHEdgeNetwork(event.ClientIP)
		if err != nil {
			continue
		}
		failures[network] += int64(event.Count)
	}
	return failures
}
