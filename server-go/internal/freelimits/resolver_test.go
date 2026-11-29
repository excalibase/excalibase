package freelimits

import (
	"context"
	"errors"
	"testing"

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
