package service

import (
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/imagedigest"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// Every refusal a handler passes on in its own words is read by a customer, so none names the platform (EXC-1066, EXC-1070).
func TestRefusalsACustomerReadsNameNothingOfThePlatform(t *testing.T) {
	refusals := map[string]error{
		"ErrNoPodSlots":                 ErrNoPodSlots,
		"ErrAppCapacity":                ErrAppCapacity,
		"ErrNotEnoughCapacity":          ErrNotEnoughCapacity,
		"ErrAppNoSandboxNode":           ErrAppNoSandboxNode,
		"ErrDocumentDBNotInstalled":     ErrDocumentDBNotInstalled,
		"ErrMongoUsersUnavailable":      ErrMongoUsersUnavailable,
		"ErrBackupTargetNotConfigured":  ErrBackupTargetNotConfigured,
		"ErrOwnerCredentialUnavailable": ErrOwnerCredentialUnavailable,
		"ErrNodePlacementUnknown":       ErrNodePlacementUnknown,
		"ErrPlanDoesNotFit":             ErrPlanDoesNotFit,
		"ErrNoRoomToRestore":            ErrNoRoomToRestore,
		"ErrDiskRoomShort":              ErrDiskRoomShort,
		"ErrProjectStoreUnavailable":    ErrProjectStoreUnavailable,
		"ErrOrgTierUnresolved":          ErrOrgTierUnresolved,
		"storagebudget.ErrExceeded":     storagebudget.ErrExceeded,
		"imagedigest.ErrNotPublic":      imagedigest.ErrNotPublic,
		"NotEnoughNodesError":           &NotEnoughNodesError{Instances: 3, Nodes: 2},
		"ExceededError":                 &storagebudget.ExceededError{What: "a project's database (1 x 50Gi)", AddBytes: 50 << 30, BudgetBytes: 10 << 30},
	}
	for name, refusal := range refusals {
		t.Run(name, func(t *testing.T) { testutil.AssertNoPlatformWords(t, refusal.Error()) })
	}
}

// The cause travels with the refusal for the log and the staff, and is not in what a customer reads.
func TestAWrappedRefusalKeepsItsCauseOutOfWhatACustomerReads(t *testing.T) {
	for _, kind := range []error{ErrOrgTierUnresolved, ErrProjectStoreUnavailable, ErrAppCapacity, ErrDiskRoomShort, ErrPlanDoesNotFit, ErrOwnerCredentialUnavailable} {
		refused := withDetail(kind, "node-b has 0 of 110 pod slots free: dial tcp 10.42.3.7:5432 refused")
		if !errors.Is(refused, kind) {
			t.Errorf("%v lost its identity", kind)
		}
		if refused.Error() != kind.Error() {
			t.Errorf("a customer reads %q, want the sentence alone: %q", refused.Error(), kind.Error())
		}
		var detailed interface{ Detail() string }
		if !errors.As(refused, &detailed) || detailed.Detail() != kind.Error()+": node-b has 0 of 110 pod slots free: dial tcp 10.42.3.7:5432 refused" {
			t.Errorf("the staff's text is missing: %v", refused)
		}
		// A further wrapping by a caller keeps it too.
		if got := fmt.Errorf("create: %w", refused).Error(); got != "create: "+kind.Error() {
			t.Errorf("wrapped: %q", got)
		}
	}
}

func TestTheNodeCountIsInTheDetailOfNotEnoughNodes(t *testing.T) {
	refused := &NotEnoughNodesError{Instances: 3, Nodes: 2}
	if got := refused.Detail(); got != "3 database copies need a machine each, but this platform has only 2 machine(s) that can take one" {
		t.Fatalf("detail = %q", got)
	}
}
