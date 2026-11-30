package freelimits

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

var table = config.FreeLimitsConfig{
	Free:     config.PlanLimits{EgressBitsPerSecond: 1_000_000, DenyWebSocket: true},
	Standard: config.PlanLimits{EgressBitsPerSecond: 8_000_000},
}

type plans struct {
	tier domain.TierType
	err  error
}

func (p plans) ProjectPlanTier(context.Context, string) (domain.TierType, error) {
	return p.tier, p.err
}

func on() features.Flags  { return features.NewStatic(features.FreeLimits) }
func off() features.Flags { return features.NewStatic() }

func TestFlagOffNoAppIsLimited(t *testing.T) {
	r := New(off(), table, plans{tier: domain.Free})
	if got := r.ForTier(context.Background(), domain.Free); got != (config.PlanLimits{}) {
		t.Errorf("ForTier %+v", got)
	}
	if got := r.ForProject(context.Background(), "p"); got != (config.PlanLimits{}) {
		t.Errorf("ForProject %+v", got)
	}
}

func TestANilResolverLimitsNothing(t *testing.T) {
	var r *Resolver
	if got := r.ForProject(context.Background(), "p"); got != (config.PlanLimits{}) {
		t.Errorf("%+v", got)
	}
}

func TestEveryFreeAccountIsLimitedAndAPaidPlanIsNot(t *testing.T) {
	r := New(on(), table, plans{tier: domain.Free})
	if got := r.ForTier(context.Background(), domain.Free); got != table.Free {
		t.Errorf("free %+v", got)
	}
	if got := r.ForTier(context.Background(), domain.Enterprise); got != (config.PlanLimits{}) {
		t.Errorf("enterprise %+v", got)
	}
	if got := New(on(), table, plans{tier: domain.Standard}).ForProject(context.Background(), "p"); got != table.Standard {
		t.Errorf("standard project %+v", got)
	}
}

func TestAPlanThatCannotBeReadGetsTheFreeLimits(t *testing.T) {
	broken := New(on(), table, plans{err: errors.New("db down")})
	if got := broken.ForProject(context.Background(), "p"); got != table.Free {
		t.Errorf("read error: %+v", got)
	}
	if got := New(on(), table, nil).ForProject(context.Background(), "p"); got != table.Free {
		t.Errorf("no plan source: %+v", got)
	}
	if got := New(on(), table, plans{tier: "MYSTERY"}).ForProject(context.Background(), "p"); got != table.Free {
		t.Errorf("unknown plan: %+v", got)
	}
}

type caps struct {
	over   map[string]bool
	err    error
	months []time.Time
}

func (c *caps) ProjectOverEgressCap(_ context.Context, projectID string, month time.Time) (bool, error) {
	c.months = append(c.months, month)
	return c.over[projectID], c.err
}

var capTable = config.FreeLimitsConfig{
	Free:        config.PlanLimits{EgressBitsPerSecond: 1_000_000},
	Standard:    config.PlanLimits{},
	FreeCap:     config.EgressCap{MonthlyBytes: 100, ThrottleBitsPerSecond: 64_000},
	StandardCap: config.EgressCap{MonthlyBytes: 1000, ThrottleBitsPerSecond: 2_000_000},
}

var mid = time.Date(2026, 11, 17, 13, 45, 0, 0, time.FixedZone("x", 7*3600))

func withCaps(flags features.Flags, tier domain.TierType, c *caps) *Resolver {
	return New(flags, capTable, plans{tier: tier}).WithEgressCaps(c, func() time.Time { return mid })
}

func TestAProjectOverItsCapIsThrottledBelowThePlanRate(t *testing.T) {
	c := &caps{over: map[string]bool{"p-over": true}}
	r := withCaps(on(), domain.Free, c)
	if got := r.ForProject(context.Background(), "p-over").EgressBitsPerSecond; got != 64_000 {
		t.Errorf("over the cap: %d", got)
	}
	if got := r.ForProject(context.Background(), "p-fine").EgressBitsPerSecond; got != 1_000_000 {
		t.Errorf("under the cap: %d", got)
	}
	if got := r.ForProjectTier(context.Background(), "p-over", domain.Free).EgressBitsPerSecond; got != 64_000 {
		t.Errorf("by tier: %d", got)
	}
}

func TestTheCapIsAskedForTheUTCMonth(t *testing.T) {
	c := &caps{over: map[string]bool{}}
	withCaps(on(), domain.Free, c).ForProject(context.Background(), "p")
	want := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if len(c.months) != 1 || !c.months[0].Equal(want) {
		t.Errorf("asked for %v, want %v", c.months, want)
	}
}

func TestThrottleNeverRaisesTheRate(t *testing.T) {
	slow := config.FreeLimitsConfig{
		Free:    config.PlanLimits{EgressBitsPerSecond: 10_000},
		FreeCap: config.EgressCap{MonthlyBytes: 100, ThrottleBitsPerSecond: 64_000},
	}
	r := New(on(), slow, plans{tier: domain.Free}).WithEgressCaps(&caps{over: map[string]bool{"p": true}}, func() time.Time { return mid })
	if got := r.ForProject(context.Background(), "p").EgressBitsPerSecond; got != 10_000 {
		t.Errorf("a plan already slower than the throttle keeps its rate: %d", got)
	}
}

func TestAnUncappedPlanRateIsThrottledToo(t *testing.T) {
	r := withCaps(on(), domain.Standard, &caps{over: map[string]bool{"p": true}})
	if got := r.ForProject(context.Background(), "p").EgressBitsPerSecond; got != 2_000_000 {
		t.Errorf("a standard project with no rate cap is held to the throttle once over: %d", got)
	}
}

func TestNoThrottleWithoutAMonthlyCapOrARate(t *testing.T) {
	c := &caps{over: map[string]bool{"p": true}}
	noMonthly := config.FreeLimitsConfig{Free: config.PlanLimits{EgressBitsPerSecond: 1_000_000}, FreeCap: config.EgressCap{ThrottleBitsPerSecond: 64_000}}
	r := New(on(), noMonthly, plans{tier: domain.Free}).WithEgressCaps(c, func() time.Time { return mid })
	if got := r.ForProject(context.Background(), "p").EgressBitsPerSecond; got != 1_000_000 {
		t.Errorf("no monthly cap: %d", got)
	}
	noRate := config.FreeLimitsConfig{Free: config.PlanLimits{EgressBitsPerSecond: 1_000_000}, FreeCap: config.EgressCap{MonthlyBytes: 100}}
	r = New(on(), noRate, plans{tier: domain.Free}).WithEgressCaps(c, func() time.Time { return mid })
	if got := r.ForProject(context.Background(), "p").EgressBitsPerSecond; got != 1_000_000 {
		t.Errorf("no throttle rate: %d", got)
	}
}

func TestEnterpriseAndFlagOffAreNeverThrottled(t *testing.T) {
	c := &caps{over: map[string]bool{"p": true}}
	if got := withCaps(on(), domain.Enterprise, c).ForProject(context.Background(), "p"); got != (config.PlanLimits{}) {
		t.Errorf("enterprise %+v", got)
	}
	if got := withCaps(off(), domain.Free, c).ForProject(context.Background(), "p"); got != (config.PlanLimits{}) {
		t.Errorf("flag off %+v", got)
	}
}

func TestAnUnreadableCapStateNeverFallsBackToThePlanRate(t *testing.T) {
	c := &caps{err: errors.New("db down"), over: map[string]bool{"p": true}}
	r := withCaps(on(), domain.Free, c)
	got, known := r.ForProjectTierChecked(context.Background(), "p", domain.Free)
	if got.EgressBitsPerSecond != 64_000 || known {
		t.Errorf("never read and unreadable fails to the throttle and says it does not know: %+v known=%v", got, known)
	}
	if got := r.ForProject(context.Background(), "p").EgressBitsPerSecond; got != 64_000 {
		t.Errorf("a deploy meanwhile is throttled too: %d", got)
	}
}

func TestAnUnreadableCapStateKeepsTheLastKnownAnswerOfTheMonth(t *testing.T) {
	c := &caps{over: map[string]bool{"capped": true}}
	r := withCaps(on(), domain.Free, c)
	r.ForProject(context.Background(), "capped")
	r.ForProject(context.Background(), "fine")
	c.err = errors.New("db blip")
	if got, known := r.ForProjectTierChecked(context.Background(), "capped", domain.Free); got.EgressBitsPerSecond != 64_000 || !known {
		t.Errorf("a capped project stays throttled through a blip: %+v %v", got, known)
	}
	if got, known := r.ForProjectTierChecked(context.Background(), "fine", domain.Free); got.EgressBitsPerSecond != 1_000_000 || !known {
		t.Errorf("an uncapped project stays at its plan rate through a blip: %+v %v", got, known)
	}
}

func TestTheLastKnownAnswerIsForgottenWhenTheMonthTurns(t *testing.T) {
	c := &caps{over: map[string]bool{"p": true}}
	clock := mid
	r := New(on(), capTable, plans{tier: domain.Free}).WithEgressCaps(c, func() time.Time { return clock })
	r.ForProject(context.Background(), "p")
	c.err = errors.New("db down")
	clock = clock.AddDate(0, 1, 0)
	if got, known := r.ForProjectTierChecked(context.Background(), "p", domain.Free); known || got.EgressBitsPerSecond != 64_000 {
		t.Errorf("last month's answer says nothing about this month: %+v %v", got, known)
	}
}

func TestAPlanWithNoCapIsAlwaysKnown(t *testing.T) {
	r := withCaps(on(), domain.Enterprise, &caps{err: errors.New("db down")})
	if _, known := r.ForProjectTierChecked(context.Background(), "p", domain.Enterprise); !known {
		t.Error("nothing to read, nothing unknown")
	}
	if _, known := New(on(), capTable, plans{}).ForProjectTierChecked(context.Background(), "p", domain.Free); !known {
		t.Error("no caps source wired: nothing unknown")
	}
}

func TestForTierKnowsNoProject(t *testing.T) {
	r := withCaps(on(), domain.Free, &caps{over: map[string]bool{"p": true}})
	if got := r.ForTier(context.Background(), domain.Free).EgressBitsPerSecond; got != 1_000_000 {
		t.Errorf("ForTier knows no project: %d", got)
	}
}
func TestForProjectTierWithTheFlagOffLimitsNothing(t *testing.T) {
	c := &caps{over: map[string]bool{"p": true}}
	if got := withCaps(off(), domain.Free, c).ForProjectTier(context.Background(), "p", domain.Free); got != (config.PlanLimits{}) {
		t.Errorf("%+v", got)
	}
}

func TestAnswersFromPastMonthsAreDropped(t *testing.T) {
	c := &caps{over: map[string]bool{}}
	clock := mid
	r := New(on(), capTable, plans{tier: domain.Free}).WithEgressCaps(c, func() time.Time { return clock })
	for _, project := range []string{"a", "b", "c"} {
		r.ForProject(context.Background(), project)
	}
	if len(r.seen) != 3 {
		t.Fatalf("seen %d", len(r.seen))
	}
	clock = clock.AddDate(0, 1, 0)
	r.ForProject(context.Background(), "a")
	if len(r.seen) != 1 {
		t.Errorf("only this month's answers are kept: %d", len(r.seen))
	}
}
