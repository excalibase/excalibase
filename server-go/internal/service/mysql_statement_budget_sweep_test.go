package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type healed struct {
	ids  []string
	fail string
}

func (h *healed) HealStatementBudget(_ context.Context, _, projectID string) error {
	h.ids = append(h.ids, projectID)
	if projectID == h.fail {
		return errors.New("pod is gone")
	}
	return nil
}

// EXC-1260: every running MySQL database is healed, one that cannot be does not stop the rest.
func TestTheSweepHealsEveryRunningMySQLDatabase(t *testing.T) {
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for id, row := range map[string]domain.DatabaseInstance{
		"my-a":      {DBType: domain.MySQL, Status: string(domain.StatusActive)},
		"my-b":      {DBType: domain.MySQL, Status: string(domain.StatusActive)},
		"my-paused": {DBType: domain.MySQL, Status: string(domain.StatusPaused)},
		"pg":        {DBType: domain.PostgreSQL, Status: string(domain.StatusActive)},
	} {
		row.ProjectID, row.DeploymentMode = id, domain.ModeK8s
		if err := store.Create(&row); err != nil {
			t.Fatal(err)
		}
	}
	healer := &healed{fail: "my-a"}
	NewMySQLStatementBudgetSweep(map[domain.DeploymentMode]StatementBudgetHealer{domain.ModeK8s: healer},
		store, NewLeadership(AlwaysLeader{})).Sweep(context.Background())

	slices.Sort(healer.ids)
	if !slices.Equal(healer.ids, []string{"my-a", "my-b"}) {
		t.Fatalf("healed %v", healer.ids)
	}
}
