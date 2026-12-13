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
	// BanInForce reports a ban on network that has not ended at now.
	BanInForce(ctx context.Context, network netip.Prefix, now time.Time) (bool, error)
	// AgedUsers counts the distinct users who logged in from network within
	// the rules' ExemptWithin with a key at least ExemptKeyAge old.
	AgedUsers(ctx context.Context, network netip.Prefix, now time.Time, rules domain.SSHEdgeBanRules) (int64, error)
	// ActiveUsers counts the distinct users who logged in within the last within.
	ActiveUsers(ctx context.Context, now time.Time, within time.Duration) (int64, error)
	// PlaceEdgeBan bans network unless a ban is already in force, doubling the
	// last one while it is kept; it reports whether a ban was placed.
	PlaceEdgeBan(ctx context.Context, network netip.Prefix, note string, now time.Time, rules domain.SSHEdgeBanRules) (bool, error)
}

// FailureGuard turns reported failed logins into bans. judgeWithin bounds the
// judging, never the counting.
type FailureGuard interface {
	Observe(ctx context.Context, events []AuthEvent, judgeWithin time.Duration) (EdgeResult, error)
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

// Observe counts the failed logins in events under ctx, then judges, within
// judgeWithin, every network whose window sum reached the threshold. Any other
// outcome counts nothing. A read that fails stops the observation and bans
// nothing more.
func (g *EdgeGuard) Observe(ctx context.Context, events []AuthEvent, judgeWithin time.Duration) (EdgeResult, error) {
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
	judgeCtx, cancel := context.WithTimeout(ctx, judgeWithin)
	defer cancel()
	judging := &observation{now: now, result: &result}
	for network, sum := range sums {
		if sum < int64(g.rules.Threshold) {
			continue
		}
		if err := g.judge(judgeCtx, network, sum, judging); err != nil {
			return result, err
		}
	}
	return result, nil
}

// observation is one Observe's shared state: the platform-wide user count is
// read at most once, and only when some address could be guarded.
type observation struct {
	now         time.Time
	result      *EdgeResult
	activeUsers *int64
}

// judge reads only what the decision needs, cheapest first: the never-ban
// list costs nothing, a ban already in force one key lookup, and the
// network's own logins an index range.
func (g *EdgeGuard) judge(ctx context.Context, network netip.Prefix, failures int64, judging *observation) error {
	if g.rules.NeverBans(network) {
		judging.result.Skipped[domain.SSHEdgeSkipNeverBan]++
		return nil
	}
	banned, err := g.store.BanInForce(ctx, network, judging.now)
	if err != nil {
		return fmt.Errorf("ssh edge guard: read ban: %w", err)
	}
	if banned {
		judging.result.Skipped[domain.SSHEdgeSkipInForce]++
		return nil
	}
	facts, err := g.facts(ctx, network, failures, judging)
	if err != nil {
		return err
	}
	if skip := g.rules.Judge(network, facts); skip != domain.SSHEdgeBan {
		judging.result.Skipped[skip]++
		return nil
	}
	note := fmt.Sprintf("%d failed logins in %s", failures, g.rules.Window)
	placed, err := g.store.PlaceEdgeBan(ctx, network, note, judging.now, g.rules)
	if err != nil {
		return fmt.Errorf("ssh edge guard: place ban: %w", err)
	}
	if placed {
		judging.result.Placed++
	}
	return nil
}

func (g *EdgeGuard) facts(ctx context.Context, network netip.Prefix, failures int64, judging *observation) (domain.SSHEdgeFacts, error) {
	aged, err := g.store.AgedUsers(ctx, network, judging.now, g.rules)
	if err != nil {
		return domain.SSHEdgeFacts{}, fmt.Errorf("ssh edge guard: login facts: %w", err)
	}
	facts := domain.SSHEdgeFacts{Failures: failures, AgedUsers: aged}
	if !g.rules.GuardNeedsActiveUsers(aged) {
		return facts, nil
	}
	if judging.activeUsers == nil {
		active, err := g.store.ActiveUsers(ctx, judging.now, g.rules.ExemptWithin)
		if err != nil {
			return domain.SSHEdgeFacts{}, fmt.Errorf("ssh edge guard: active users: %w", err)
		}
		judging.activeUsers = &active
	}
	facts.ActiveUsers = *judging.activeUsers
	return facts, nil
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
