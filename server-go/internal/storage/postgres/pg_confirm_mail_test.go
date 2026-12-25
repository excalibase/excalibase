//go:build integration

package postgres

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Migration 000214: the daily limits of verification and password-reset mail.

func verifyLimits(perProject, platform int) domain.ConfirmMailLimits {
	return domain.ConfirmMailLimits{Kind: domain.MailVerify, PerProject: perProject, PerOrg: 1000, Platform: platform}
}

func takeConfirm(t *testing.T, store *Store, projectID string, limits domain.ConfirmMailLimits) domain.ConfirmMailTake {
	t.Helper()
	got, err := store.TakeConfirmMail(context.Background(), projectID, limits)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func confirmProject(t *testing.T, store *Store, projectID, orgID string) {
	t.Helper()
	if err := store.Create(&domain.DatabaseInstance{ProjectID: projectID, ProjectName: projectID, OrgID: orgID, Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
}

// Two stores on one database stand for two server copies.
func TestConfirmMailBudget_CopiesCountTogether(t *testing.T) {
	first := testStore(t)
	second := &Store{db: first.db}
	var wg sync.WaitGroup
	var taken atomic.Int64
	for i := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			store := first
			if i%2 == 0 {
				store = second
			}
			got, err := store.TakeConfirmMail(context.Background(), "proj_confirm_many", verifyLimits(3, 100))
			if err != nil {
				t.Errorf("take: %v", err)
			}
			if got.Taken {
				taken.Add(1)
			}
		}()
	}
	wg.Wait()
	if taken.Load() != 3 {
		t.Fatalf("took %d of 10 with a limit of 3", taken.Load())
	}
}

func TestConfirmMailBudget_KindsAreCountedApart(t *testing.T) {
	store := testStore(t)
	verify := verifyLimits(1, 1)
	reset := verify
	reset.Kind = domain.MailReset
	takeConfirm(t, store, "proj_kind_a", verify)
	if got := takeConfirm(t, store, "proj_kind_a", verify); got.Taken {
		t.Fatalf("past the verification limit: %+v", got)
	}
	if got := takeConfirm(t, store, "proj_kind_a", reset); !got.Taken || got.Used != 1 || got.PlatformUsed != 1 {
		t.Fatalf("reset after the verification limit: %+v", got)
	}
}

func TestConfirmMailBudget_SharedLimitLeavesEachProjectAFloor(t *testing.T) {
	store := testStore(t)
	limits := verifyLimits(5, 3)
	limits.Floor = 2
	for range 3 {
		takeConfirm(t, store, "proj_floor_busy", limits)
	}
	if got := takeConfirm(t, store, "proj_floor_busy", limits); got.Taken || !got.PlatformSpent {
		t.Fatalf("past the shared limit and the floor: %+v", got)
	}
	for range 2 {
		if got := takeConfirm(t, store, "proj_floor_quiet", limits); !got.Taken || !got.PlatformSpent {
			t.Fatalf("within the floor: %+v", got)
		}
	}
	if got := takeConfirm(t, store, "proj_floor_quiet", limits); got.Taken || !got.PlatformSpent {
		t.Fatalf("past the floor: %+v", got)
	}
}

func TestConfirmMailBudget_OrganisationCountOutlivesAProject(t *testing.T) {
	store := testStore(t)
	limits := verifyLimits(2, 100)
	limits.PerOrg, limits.Floor = 2, 10
	confirmProject(t, store, "proj_org_first", "org_mail")
	takeConfirm(t, store, "proj_org_first", limits)
	takeConfirm(t, store, "proj_org_first", limits)
	if err := store.Delete("proj_org_first"); err != nil {
		t.Fatal(err)
	}
	confirmProject(t, store, "proj_org_second", "org_mail")
	if got := takeConfirm(t, store, "proj_org_second", limits); got.Taken || !got.OrgSpent {
		t.Fatalf("a new project of the same organisation: %+v", got)
	}
	// A paid project of the organisation is counted apart from its Free ones.
	limits.Paid = true
	if got := takeConfirm(t, store, "proj_org_second", limits); !got.Taken {
		t.Fatalf("paid: %+v", got)
	}
}

func TestConfirmMailBudget_AReturnedMailDoesNotCount(t *testing.T) {
	store := testStore(t)
	got := takeConfirm(t, store, "proj_return", verifyLimits(1, 100))
	if err := store.ReturnConfirmMail(context.Background(), got.ID); err != nil {
		t.Fatal(err)
	}
	if got := takeConfirm(t, store, "proj_return", verifyLimits(1, 100)); !got.Taken {
		t.Fatalf("after giving the place back: %+v", got)
	}
}

func TestConfirmMailBudget_OldMailStopsCounting(t *testing.T) {
	store := testStore(t)
	takeConfirm(t, store, "proj_confirm_old", verifyLimits(1, 100))
	if _, err := store.db.Exec(`UPDATE confirm_mail_sends SET sent_at = NOW() - INTERVAL '25 hours' WHERE project_id = 'proj_confirm_old'`); err != nil {
		t.Fatal(err)
	}
	if got := takeConfirm(t, store, "proj_confirm_old", verifyLimits(1, 100)); !got.Taken {
		t.Fatalf("yesterday's mail still counts: %+v", got)
	}
}

func TestSignInMailProject_ReadsWhetherThePlanIsPaid(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	for id, tier := range map[string]domain.TierType{"proj_tier_free": domain.Free, "proj_tier_paid": domain.Standard} {
		if err := store.Create(&domain.DatabaseInstance{ProjectID: id, ProjectName: id, OrgID: "org1", Status: "ACTIVE", Tier: tier}); err != nil {
			t.Fatal(err)
		}
		got, err := store.SignInMailProject(ctx, id)
		if err != nil || got.Paid != (tier != domain.Free) {
			t.Fatalf("%s: %+v %v", tier, got, err)
		}
	}
}
