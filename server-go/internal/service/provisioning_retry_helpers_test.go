package service

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const (
	rowFailed = "FAILED"
	rowActive = "ACTIVE"
)

func fakestoreLedger() *fakestore.RetryLedger { return fakestore.NewRetryLedger() }

// emptyOrgs knows no organisation, so a plan lookup fails.
func emptyOrgs() *fakestore.Orgs { return fakestore.NewOrgs() }

func mustTier(t *testing.T, tier domain.TierType) config.TierConfig {
	t.Helper()
	plan, err := config.GetTierConfig(tier)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}
