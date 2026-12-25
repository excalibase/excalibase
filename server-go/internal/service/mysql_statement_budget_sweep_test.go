package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type healed struct {
	clusters []string
	fail     string
}

func (h *healed) HealStatementBudget(_ context.Context, _ string, names domain.InfraNames) error {
	cluster := k8s.MySQLClusterName(names)
	h.clusters = append(h.clusters, cluster)
	if cluster == h.fail {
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
	healer := &healed{fail: "my-a-mysql"}
	NewMySQLStatementBudgetSweep(map[domain.DeploymentMode]StatementBudgetHealer{domain.ModeK8s: healer},
		store, NewLeadership(AlwaysLeader{})).Sweep(context.Background())

	slices.Sort(healer.clusters)
	if !slices.Equal(healer.clusters, []string{"my-a-mysql", "my-b-mysql"}) {
		t.Fatalf("healed %v", healer.clusters)
	}
}
