package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-660: how many previews a project may hold follows its organisation's plan, admin edits included.
func TestAppPreviewLimits_ReadTheOrganisationsPlan(t *testing.T) {
	limits := NewAppPreviewLimits(fixedPlan{tier: domain.Standard},
		fixedTierConfigs{domain.Free: {MaxAppPreviews: 1}, domain.Standard: {MaxAppPreviews: 3}})
	if got, err := limits.MaxAppPreviews(context.Background(), "p1"); err != nil || got != 3 {
		t.Fatalf("MaxAppPreviews = %d, %v; want 3", got, err)
	}
	for name, limits := range map[string]apppreviews.Limits{
		"no plan":            NewAppPreviewLimits(fixedPlan{err: ErrOrgTierUnresolved}, fixedTierConfigs{}),
		"no tier row":        NewAppPreviewLimits(fixedPlan{tier: domain.Enterprise}, fixedTierConfigs{}),
		"no tier config set": NewAppPreviewLimits(fixedPlan{tier: domain.Free}, nil),
		"no plan source":     NewAppPreviewLimits(nil, fixedTierConfigs{}),
	} {
		if _, err := limits.MaxAppPreviews(context.Background(), "p1"); !errors.Is(err, ErrOrgTierUnresolved) {
			t.Errorf("%s: err = %v, want ErrOrgTierUnresolved", name, err)
		}
	}
}
