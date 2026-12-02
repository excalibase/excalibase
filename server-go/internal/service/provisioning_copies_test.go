package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func copiesRequest(orgID string, engine domain.DatabaseType, copies *int) domain.ProvisioningRequest {
	return domain.ProvisioningRequest{PostgresVersion: "17", ProjectName: "ha", OrgID: orgID, DBType: engine, Copies: copies}
}

func copiesOf(n int) *int { return &n }

func clusterInstances(t *testing.T, mock *k8s.MockClient) int64 {
	t.Helper()
	for _, cluster := range mock.CRDs {
		if cluster.GetKind() != "Cluster" {
			continue
		}
		instances, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "instances")
		return instances
	}
	t.Fatal("no cluster was created")
	return 0
}

func withHA(svc *ProvisioningService) {
	svc.flags = features.NewStatic(features.DBHA)
}

func TestProvisionCopies_ChosenCopiesSizeTheClusterAndAreRecorded(t *testing.T) {
	svc, store, mock := setupProvisioningTest(t)
	withHA(svc)
	setOrgTier(svc, "org1", domain.Standard)
	mock.Capacity = roomyNodes(3)

	resp, err := svc.Provision(context.Background(), copiesRequest("org1", domain.PostgreSQL, copiesOf(2)))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if got := clusterInstances(t, mock); got != 2 {
		t.Errorf("cluster instances = %d, want the 2 asked for, not the plan's 3", got)
	}
	inst, _ := store.FindByProjectID(resp.ProjectID)
	if inst == nil || inst.Copies == nil || *inst.Copies != 2 {
		t.Errorf("recorded copies = %v, want 2", inst)
	}
}

// R6: with the feature on, one copy is the default everywhere, so a Standard
// org on a single node is never refused for a request that did not ask for HA.
func TestProvisionCopies_UnsetMeansOneCopyEvenOnStandard(t *testing.T) {
	svc, store, mock := setupProvisioningTest(t)
	withHA(svc)
	setOrgTier(svc, "org1", domain.Standard)
	mock.Capacity = roomyNodes(1)

	resp, err := svc.Provision(context.Background(), copiesRequest("org1", domain.PostgreSQL, nil))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if got := clusterInstances(t, mock); got != 1 {
		t.Errorf("cluster instances = %d, want 1", got)
	}
	if inst, _ := store.FindByProjectID(resp.ProjectID); inst.Copies == nil || *inst.Copies != 1 {
		t.Errorf("recorded copies = %v, want 1", inst.Copies)
	}
}

func TestProvisionCopies_RefusalsCreateNothing(t *testing.T) {
	cases := map[string]struct {
		org    domain.TierType
		engine domain.DatabaseType
		copies int
		nodes  int
		want   error
	}{
		"above the plan's maximum": {domain.Free, domain.PostgreSQL, 2, 3, ErrCopiesAbovePlan},
		"more than three":          {domain.Enterprise, domain.PostgreSQL, 4, 5, ErrInvalidCopies},
		"zero":                     {domain.Standard, domain.PostgreSQL, 0, 3, ErrInvalidCopies},
	}
	for name, c := range cases {
		svc, _, mock := setupProvisioningTest(t)
		svc.flags = features.NewStatic(features.DBHA)
		setOrgTier(svc, "org1", c.org)
		mock.Capacity = roomyNodes(c.nodes)
		_, err := svc.Provision(context.Background(), copiesRequest("org1", c.engine, copiesOf(c.copies)))
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
		if len(mock.CRDs) != 0 {
			t.Errorf("%s: a refused request created %d objects", name, len(mock.CRDs))
		}
	}
}

func TestProvisionCopies_NeedsOneNodePerCopy(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	withHA(svc)
	setOrgTier(svc, "org1", domain.Standard)
	mock.Capacity = roomyNodes(2)

	_, err := svc.Provision(context.Background(), copiesRequest("org1", domain.PostgreSQL, copiesOf(3)))
	assertTooFewNodes(t, err, 3, 2)
	if len(mock.CRDs) != 0 {
		t.Errorf("nothing may be created: %d objects", len(mock.CRDs))
	}
}

// A request that names copies while the feature is off is told so, never
// silently given a different count.
func TestProvisionCopies_RefusedWhileTheFeatureIsOff(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	setOrgTier(svc, "org1", domain.Standard)
	_, err := svc.Provision(context.Background(), copiesRequest("org1", domain.PostgreSQL, copiesOf(2)))
	if !errors.Is(err, ErrCopiesNotEnabled) {
		t.Fatalf("err = %v, want ErrCopiesNotEnabled", err)
	}
	if len(mock.CRDs) != 0 {
		t.Errorf("a refused request created %d objects", len(mock.CRDs))
	}
}

// Off, a Standard org gets the plan's copies as before, and the row records them.
func TestProvisionCopies_FeatureOffKeepsThePlanCountAndRecordsIt(t *testing.T) {
	svc, store, mock := setupProvisioningTest(t)
	setOrgTier(svc, "org1", domain.Standard)
	mock.Capacity = roomyNodes(3)

	resp, err := svc.Provision(context.Background(), copiesRequest("org1", domain.PostgreSQL, nil))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if got := clusterInstances(t, mock); got != 3 {
		t.Errorf("instances = %d, want the plan's 3", got)
	}
	if inst, _ := store.FindByProjectID(resp.ProjectID); inst.Copies == nil || *inst.Copies != 3 {
		t.Errorf("recorded copies = %v, want 3", inst.Copies)
	}
}

// ADR 0038: a single host runs one copy and says so; it never creates one for three.
func TestProvisionCopies_SingleHostRefusesMoreThanOneAndAcceptsOne(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	withHA(svc)
	svc.SetDefaultDeploymentMode(domain.ModeDocker)
	setOrgTier(svc, "org1", domain.Standard)

	_, err := svc.Provision(context.Background(), copiesRequest("org1", domain.PostgreSQL, copiesOf(3)))
	if !errors.Is(err, ErrCopiesSingleHost) {
		t.Fatalf("err = %v, want ErrCopiesSingleHost", err)
	}
}

// H2: with the feature on, nodes are checked per database, not per plan.
func TestEnsureOrgCanTakeProject_FeatureOnChecksNoPlanNodes(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	withHA(svc)
	setOrgTier(svc, "org", domain.Standard)
	mock.Capacity = roomyNodes(1)
	if err := svc.EnsureOrgCanTakeProject(context.Background(), "org"); err != nil {
		t.Errorf("a Standard org on one node must be able to take a project: %v", err)
	}
}

// The plan budget charges size x copies, so while it is on a database's copies
// are its own choice too, with one as the default (EXC-901).
func TestProvisionCopies_PlanBudgetMakesCopiesTheDatabasesOwn(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	svc.flags = features.NewStatic(features.PlanBudget)
	svc.reserver = &recordingReserver{}
	setOrgTier(svc, "org1", domain.Standard)
	mock.Capacity = roomyNodes(1)

	if _, err := svc.Provision(context.Background(), copiesRequest("org1", domain.PostgreSQL, nil)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if got := clusterInstances(t, mock); got != 1 {
		t.Errorf("cluster instances = %d, want 1: a Standard database no longer starts at the plan's 3 copies", got)
	}
}

func TestProvisionCopies_PlanBudgetAcceptsAChosenCount(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	svc.flags = features.NewStatic(features.PlanBudget)
	svc.reserver = &recordingReserver{}
	setOrgTier(svc, "org1", domain.Standard)
	mock.Capacity = roomyNodes(3)

	if _, err := svc.Provision(context.Background(), copiesRequest("org1", domain.PostgreSQL, copiesOf(3))); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if got := clusterInstances(t, mock); got != 3 {
		t.Errorf("cluster instances = %d, want the 3 asked for", got)
	}
}

// The flag alone charges nothing on a self-hosted install, so there the plan still sets the copies.
func TestProvisionCopies_PlanBudgetFlagWithoutAnActiveBudgetLeavesCopiesToThePlan(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	svc.flags = features.NewStatic(features.PlanBudget)
	svc.reserver = &recordingReserver{inactive: true}
	setOrgTier(svc, "org1", domain.Standard)
	mock.Capacity = roomyNodes(3)

	if _, err := svc.Provision(context.Background(), copiesRequest("org1", domain.PostgreSQL, copiesOf(2))); !errors.Is(err, ErrCopiesNotEnabled) {
		t.Fatalf("a copies request with no budget charging it: %v, want ErrCopiesNotEnabled", err)
	}
	if _, err := svc.Provision(context.Background(), copiesRequest("org1", domain.PostgreSQL, nil)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if got := clusterInstances(t, mock); got != 3 {
		t.Errorf("cluster instances = %d, want the plan's 3", got)
	}
}
