package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// A new Postgres volume is larger than the plan's disk: a create must be refused at once when no server
// has that much, not accepted and failed afterwards (EXC-1240, EXC-1260).
func TestACreateAsksForTheVolumeWithItsRoom(t *testing.T) {
	svc, _, mock := setupCopiesTest(t)
	tier := config.TierConfig{Instances: 1, StorageSize: "5Gi"}
	withVolumeRoom(svc, mock, map[string]int64{"node-0": 7 * gibibyte})
	if err := svc.requireStorageRoom(context.Background(), "tenant", domain.PostgreSQL, tier); !errors.Is(err, ErrNotEnoughCapacity) {
		t.Errorf("an 8Gi volume on 7Gi of room: err = %v", err)
	}
	if err := svc.requireStorageRoom(context.Background(), "tenant", domain.MySQL, tier); err != nil {
		t.Errorf("a MySQL volume is the plan's disk: %v", err)
	}
	mock.VolumeRoom = map[string]int64{"node-0": 8 * gibibyte}
	if err := svc.requireStorageRoom(context.Background(), "tenant", domain.PostgreSQL, tier); err != nil {
		t.Errorf("an 8Gi volume on 8Gi of room: %v", err)
	}
}

func TestACreateIsHeldToThePlatformBudgetWithItsRoom(t *testing.T) {
	svc, _, mock := setupClusterChangeTest(t)
	mock.Storage.TenantBytes = 74 * gib
	svc.SetStorageBudget(budgetOf(mock, 100*gib, 80))
	tier := config.TierConfig{Instances: 1, StorageSize: "5Gi"}
	err := svc.requireStorageRoom(context.Background(), "tenant", domain.PostgreSQL, tier)
	if !errors.Is(err, storagebudget.ErrExceeded) || !strings.Contains(detailOf(err), "1 x 8Gi") {
		t.Errorf("err = %v, want the budget refusal for 1 x 8Gi", err)
	}
}
