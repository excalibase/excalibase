package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// roomyNodes is a cluster of n untainted nodes, each with room for any tier's instance.
func roomyNodes(n int) k8s.ClusterCapacity {
	capacity := k8s.ClusterCapacity{}
	for i := range n {
		capacity.Nodes = append(capacity.Nodes, k8s.NodeCapacity{
			Name: fmt.Sprintf("node-%d", i), AllocatableCPUMilli: 32000, AllocatableMemBytes: 64 << 30,
		})
		capacity.AllocatableCPUMilli += 32000
		capacity.AllocatableMemBytes += 64 << 30
	}
	return capacity
}

func provisionIn(svc *ProvisioningService, orgID string) (*domain.ProvisioningResponse, error) {
	return svc.Provision(context.Background(), domain.ProvisioningRequest{
		PostgresVersion: "17", ProjectName: "spread", OrgID: orgID, DBType: domain.PostgreSQL,
	})
}

func assertTooFewNodes(t *testing.T, err error, instances, nodes int) {
	t.Helper()
	var spread *NotEnoughNodesError
	if !errors.As(err, &spread) {
		t.Fatalf("err = %v, want NotEnoughNodesError", err)
	}
	if spread.Instances != instances || spread.Nodes != nodes {
		t.Errorf("refusal = %+v, want %d instances / %d nodes", spread, instances, nodes)
	}
	if !strings.Contains(spread.Detail(), "need a machine each") {
		t.Errorf("the detail must say why: %q", spread.Detail())
	}
	if err.Error() != domain.MsgNoRoomForCopies {
		t.Errorf("a customer reads %q, want the one sentence", err.Error())
	}
}

func TestProvision_StandardSpreadsOnThreeNodes(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	setOrgTier(svc, "org1", domain.Standard)
	mock.Capacity = roomyNodes(3)

	if _, err := provisionIn(svc, "org1"); err != nil {
		t.Fatalf("Provision: %v", err)
	}
}

func TestProvision_FreeNeedsNoSecondNode(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	mock.Capacity = roomyNodes(1)

	if _, err := provisionIn(svc, "org1"); err != nil {
		t.Fatalf("a single-instance tier runs on one node: %v", err)
	}
}

func TestRequireNodeSpread(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	mock.Capacity = roomyNodes(3)
	ctx := context.Background()

	standard, _ := config.GetTierConfig(domain.Standard)
	enterprise, _ := config.GetTierConfig(domain.Enterprise)
	free, _ := config.GetTierConfig(domain.Free)

	if err := svc.RequireNodeSpread(ctx, domain.Standard, standard); err != nil {
		t.Errorf("3 instances on 3 nodes: %v", err)
	}
	assertTooFewNodes(t, svc.RequireNodeSpread(ctx, domain.Enterprise, enterprise), 5, 3)
	mock.CapacityError = errors.New("down")
	if err := svc.RequireNodeSpread(ctx, domain.Free, free); err != nil {
		t.Errorf("one instance needs no node lookup: %v", err)
	}
}

// Enough nodes but too little room on one of them: refused for capacity, not for the node count.
func TestRequireNodeSpread_ANodeWithoutRoomIsACapacityRefusal(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	mock.Capacity = roomyNodes(3)
	mock.Capacity.Nodes[2].RequestedCPUMilli = mock.Capacity.Nodes[2].AllocatableCPUMilli
	standard, _ := config.GetTierConfig(domain.Standard)

	if err := svc.RequireNodeSpread(context.Background(), domain.Standard, standard); !errors.Is(err, ErrNotEnoughCapacity) {
		t.Fatalf("err = %v, want ErrNotEnoughCapacity", err)
	}
}

// ADR 0038: a single Docker/Podman host is one node. A tier with more copies
// is refused before anything is created, as on a cluster too small for it.
func TestRequireNodeCount_SingleHostIsOneNode(t *testing.T) {
	svc := NewProvisioningService(nil, nil, nil)
	assertTooFewNodes(t, svc.RequireNodeCount(context.Background(), domain.Standard, 3), 3, 1)
	if err := svc.RequireNodeCount(context.Background(), domain.Free, 1); err != nil {
		t.Fatalf("one copy on one host: %v", err)
	}
}

// A database with several copies runs them on separate nodes (the database operator requires anti-affinity on
// the hostname), so the node-count rule for a given count holds with the plan budget on exactly as with it off.
// Only the plan-level check goes: with the plan budget on a plan has no copy count, each database has its own
// and is checked against the nodes when it is created or resized (EXC-901).
func TestPlanBudgetOnKeepsTheNodeCountRuleForADatabaseWithSeveralCopies(t *testing.T) {
	ctx := context.Background()
	standard, _ := config.GetTierConfig(domain.Standard)
	for _, flags := range []features.Flags{features.NewStatic(), features.NewStatic(features.PlanBudget)} {
		svc, _, mock := setupProvisioningTest(t)
		svc.SetFeatures(flags)
		mock.Capacity = roomyNodes(2)
		assertTooFewNodes(t, svc.RequireNodeCount(ctx, domain.Standard, 3), 3, 2)
		assertTooFewNodes(t, svc.RequireNodeSpread(ctx, domain.Standard, standard), 3, 2)
		mock.Capacity = roomyNodes(3)
		if err := svc.RequireNodeCount(ctx, domain.Standard, 3); err != nil {
			t.Errorf("3 copies on 3 nodes: %v", err)
		}
	}
}

func TestAPlanWithOneCopyNeedsNoNodeLookupWithThePlanBudgetOn(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	svc.SetFeatures(features.NewStatic(features.PlanBudget))
	mock.CapacityError = errors.New("down")
	if err := svc.RequireNodeCount(context.Background(), domain.Free, 1); err != nil {
		t.Fatalf("one copy: %v", err)
	}
}
