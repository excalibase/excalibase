package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// setupMySQLCopiesTest is a one-copy MySQL project of a Standard org with the feature on.
func setupMySQLCopiesTest(t *testing.T) (*ProvisioningService, *storage.FileSystemStore, *k8s.MockClient, *domain.DatabaseInstance) {
	t.Helper()
	svc, store, mock := setupMySQLTest(t)
	withHA(svc)
	setOrgTier(svc, "org1", domain.Standard)
	mock.Capacity = roomyNodes(3)
	return svc, store, mock, provisionMySQL(t, svc, store, "")
}

func runningMySQLCopies(t *testing.T, mock *k8s.MockClient, inst *domain.DatabaseInstance) int64 {
	t.Helper()
	cluster := mock.CRDs[inst.Namespace+"/"+k8s.MySQLClusterName(inst.ProjectID)]
	replicas, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "replicas")
	return replicas
}

func TestMySQLCopies_CreateWithThreeAndOneByDefault(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	withHA(svc)
	setOrgTier(svc, "org1", domain.Standard)
	mock.Capacity = roomyNodes(3)

	one := provisionMySQL(t, svc, store, "")
	if runningMySQLCopies(t, mock, one) != 1 || one.Copies == nil || *one.Copies != 1 {
		t.Fatalf("a request naming no copies runs one: replicas %d, recorded %v", runningMySQLCopies(t, mock, one), one.Copies)
	}
	req := mysqlProvisionRequest("")
	req.Copies = copiesOf(3)
	resp, err := svc.Provision(context.Background(), req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	three, _ := store.FindByProjectID(resp.ProjectID)
	if runningMySQLCopies(t, mock, three) != 3 || three.Copies == nil || *three.Copies != 3 {
		t.Errorf("3 copies asked: replicas %d, recorded %v", runningMySQLCopies(t, mock, three), three.Copies)
	}
}

func TestMySQLCopies_AnEvenCountIsRefusedAtCreate(t *testing.T) {
	svc, _, mock := setupMySQLTest(t)
	withHA(svc)
	setOrgTier(svc, "org1", domain.Standard)
	req := mysqlProvisionRequest("")
	req.Copies = copiesOf(2)
	if _, err := svc.Provision(context.Background(), req); !errors.Is(err, ErrInvalidCopies) {
		t.Fatalf("err = %v, want ErrInvalidCopies", err)
	}
	if len(mock.CRDs) != 0 {
		t.Errorf("a refused request created %d objects", len(mock.CRDs))
	}
}

func TestSetCopies_MySQLGrowsToThreeAndRecordsIt(t *testing.T) {
	svc, store, mock, inst := setupMySQLCopiesTest(t)
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err != nil {
		t.Fatalf("SetCopies: %v", err)
	}
	if got := runningMySQLCopies(t, mock, inst); got != 3 {
		t.Errorf("replicas = %d, want 3", got)
	}
	if again, _ := store.FindByProjectID(inst.ProjectID); again.Copies == nil || *again.Copies != 3 {
		t.Errorf("recorded copies = %v, want 3", again.Copies)
	}
}

// With the plan budget charging and dbha off, copies are still the database's own choice.
func TestSetCopies_MySQLGrowsWhenOnlyThePlanBudgetCharges(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	svc.flags = features.NewStatic(features.PlanBudget)
	svc.reserver = &recordingReserver{}
	setOrgTier(svc, "org1", domain.Standard)
	mock.Capacity = roomyNodes(3)
	inst := provisionMySQL(t, svc, store, "")
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err != nil {
		t.Fatalf("SetCopies: %v", err)
	}
	if got := runningMySQLCopies(t, mock, inst); got != 3 {
		t.Errorf("replicas = %d, want 3", got)
	}
	svc.reserver = &recordingReserver{inactive: true}
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 5, AcceptWritePause); !errors.Is(err, ErrCopiesNotEnabled) {
		t.Errorf("a flag with no charging budget must refuse: %v", err)
	}
}

func TestSetCopies_MySQLRefusalsChangeNothing(t *testing.T) {
	cases := map[string]struct {
		prepare func(*ProvisioningService, *k8s.MockClient)
		copies  int
		want    func(error) bool
	}{
		"too few nodes": {func(_ *ProvisioningService, m *k8s.MockClient) { m.Capacity = roomyNodes(2) }, 3,
			func(err error) bool { var n *NotEnoughNodesError; return errors.As(err, &n) }},
		"an even count": {func(*ProvisioningService, *k8s.MockClient) {}, 2,
			func(err error) bool { return errors.Is(err, ErrInvalidCopies) }},
		"above the plan": {func(s *ProvisioningService, _ *k8s.MockClient) { setOrgTier(s, "org1", domain.Free) }, 3,
			func(err error) bool { return errors.Is(err, ErrCopiesAbovePlan) }},
	}
	for name, c := range cases {
		svc, _, mock, inst := setupMySQLCopiesTest(t)
		c.prepare(svc, mock)
		if err := svc.SetCopies(context.Background(), inst.ProjectID, c.copies); err == nil || !c.want(err) {
			t.Errorf("%s: err = %v", name, err)
		}
		if got := runningMySQLCopies(t, mock, inst); got != 1 {
			t.Errorf("%s: a refusal left %d replicas", name, got)
		}
	}
}

// MOCO cannot remove replicas, so three back to one is refused with the way out.
func TestSetCopies_MySQLCannotGoBackDown(t *testing.T) {
	svc, _, mock, inst := setupMySQLCopiesTest(t)
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 1); !errors.Is(err, k8s.ErrMySQLScaleDown) {
		t.Fatalf("err = %v, want ErrMySQLScaleDown", err)
	}
	if got := runningMySQLCopies(t, mock, inst); got != 3 {
		t.Errorf("replicas = %d after a refused scale down, want 3", got)
	}
}

func TestSetCopies_MySQLFailedPatchGivesTheBudgetBack(t *testing.T) {
	svc, store, mock, inst := setupMySQLCopiesTest(t)
	reserver := &recordingReserver{held: planbudget.Reservation{PerCopy: planbudget.Size{CPUMilli: 500}, Copies: 1}}
	svc.reserver = reserver
	mock.UpdateCRDError = errors.New("conflict")
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err == nil {
		t.Fatal("a failed patch must fail the change")
	}
	if len(reserver.restored) != 1 || reserver.restored[0].Copies != 1 {
		t.Errorf("restored = %+v, want the one copy put back", reserver.restored)
	}
	if again, _ := store.FindByProjectID(inst.ProjectID); *again.Copies != 1 {
		t.Errorf("recorded copies = %d, want 1", *again.Copies)
	}
}

// A plan change keeps a MySQL database's copies like a Postgres one's.
func TestApplyOrgTier_MySQLKeepsItsCopies(t *testing.T) {
	svc, store, mock, inst := setupMySQLCopiesTest(t)
	if err := svc.ApplyOrgTier(context.Background(), inst.ProjectID, domain.Standard); err != nil {
		t.Fatalf("ApplyOrgTier: %v", err)
	}
	if got := runningMySQLCopies(t, mock, inst); got != 1 {
		t.Errorf("a plan change moved a one-copy MySQL to %d replicas", got)
	}
	if again, _ := store.FindByProjectID(inst.ProjectID); *again.Copies != 1 {
		t.Errorf("recorded copies = %d, want 1", *again.Copies)
	}
}

// copiesStore is a project store that records copies.
type copiesStore interface {
	storage.InstanceStore
	storage.ProjectCopiesStore
}

// copiesRecorderFailing is a project store whose copies write fails from the nth call on.
type copiesRecorderFailing struct {
	copiesStore
	failFrom int
	calls    int
}

func (r *copiesRecorderFailing) UpdateCopiesIfStatus(projectID string, copies int, expected string) error {
	r.calls++
	if r.calls >= r.failFrom {
		return errors.New("write refused")
	}
	return r.copiesStore.UpdateCopiesIfStatus(projectID, copies, expected)
}

// The count is written before the cluster is patched, because MOCO cannot take the patch back.
func TestSetCopies_MySQLRecordFailureLeavesTheClusterAndTheBudgetAlone(t *testing.T) {
	svc, _, mock, inst := setupMySQLCopiesTest(t)
	reserver := &recordingReserver{held: planbudget.Reservation{PerCopy: planbudget.Size{CPUMilli: 500}, Copies: 1}}
	svc.reserver = reserver
	svc.store = &copiesRecorderFailing{copiesStore: svc.store.(copiesStore), failFrom: 1}
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err == nil {
		t.Fatal("a copies count that cannot be recorded must fail the change")
	}
	if got := runningMySQLCopies(t, mock, inst); got != 1 {
		t.Errorf("replicas = %d: the cluster must not grow when the count cannot be recorded", got)
	}
	if len(reserver.restored) != 1 || reserver.restored[0].Copies != 1 {
		t.Errorf("restored = %+v, want the one copy put back", reserver.restored)
	}
}

func TestSetCopies_MySQLFailedPatchUndoesTheRecordAndSaysWhenItCannot(t *testing.T) {
	svc, store, mock, inst := setupMySQLCopiesTest(t)
	mock.UpdateCRDError = errors.New("conflict")
	svc.store = &copiesRecorderFailing{copiesStore: svc.store.(copiesStore), failFrom: 2}
	err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause)
	if err == nil || !strings.Contains(err.Error(), "write refused") || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("a patch that fails and a record that cannot be undone must both be reported: %v", err)
	}
	if again, _ := store.FindByProjectID(inst.ProjectID); *again.Copies != 3 {
		t.Errorf("recorded copies = %d: the stale record is reported, not hidden", *again.Copies)
	}
}

func TestSetCopies_MySQLScaleDownNamesAWayThatExists(t *testing.T) {
	svc, _, _, inst := setupMySQLCopiesTest(t)
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err != nil {
		t.Fatal(err)
	}
	err := svc.SetCopies(context.Background(), inst.ProjectID, 1)
	if !errors.Is(err, k8s.ErrMySQLScaleDown) || !strings.Contains(err.Error(), "create a new database") || strings.Contains(err.Error(), "restore") {
		t.Fatalf("the way out must be one that works: %v", err)
	}
}

// MOCO may stall writes while new copies fill and cannot remove them again, so growing needs a yes.
func TestSetCopies_MySQLGrowthNeedsTheWritePauseAccepted(t *testing.T) {
	svc, store, mock, inst := setupMySQLCopiesTest(t)
	err := svc.SetCopies(context.Background(), inst.ProjectID, 3)
	if !errors.Is(err, ErrWritePauseNotAccepted) {
		t.Fatalf("err = %v, want ErrWritePauseNotAccepted", err)
	}
	for _, words := range []string{"writes stall", "cannot remove"} {
		if !strings.Contains(err.Error(), words) {
			t.Errorf("the refusal must say %q: %v", words, err)
		}
	}
	if got := runningMySQLCopies(t, mock, inst); got != 1 {
		t.Errorf("a refused growth left %d replicas", got)
	}
	if again, _ := store.FindByProjectID(inst.ProjectID); *again.Copies != 1 {
		t.Errorf("recorded copies = %d, want 1", *again.Copies)
	}
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err != nil {
		t.Fatalf("accepted growth: %v", err)
	}
	if got := runningMySQLCopies(t, mock, inst); got != 3 {
		t.Errorf("replicas = %d, want 3", got)
	}
}

// Three nodes exist, but two lack the CPU or the memory for one more copy.
func TestSetCopies_MySQLNodesWithoutRoomRefuseTheGrowth(t *testing.T) {
	cases := map[string]k8s.NodeCapacity{
		"no cpu":    {AllocatableCPUMilli: 10, AllocatableMemBytes: 64 << 30},
		"no memory": {AllocatableCPUMilli: 32000, AllocatableMemBytes: 1 << 20},
	}
	for name, cramped := range cases {
		svc, _, mock, inst := setupMySQLCopiesTest(t)
		nodes := roomyNodes(3)
		for i := 1; i < 3; i++ {
			cramped.Name = nodes.Nodes[i].Name
			nodes.Nodes[i] = cramped
		}
		mock.Capacity = nodes
		err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause)
		if !errors.Is(err, ErrPlanDoesNotFit) {
			t.Errorf("%s: err = %v, want ErrPlanDoesNotFit", name, err)
		}
		if got := runningMySQLCopies(t, mock, inst); got != 1 {
			t.Errorf("%s: a refusal left %d replicas", name, got)
		}
	}
}

func TestSetCopies_MySQLRetryAtTheSameCountLetsTheReadAddressCatchUp(t *testing.T) {
	svc, _, _, inst := setupMySQLCopiesTest(t)
	follower := &copiesFollower{err: errors.New("service not observed")}
	svc.endpoints = follower
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); !errors.Is(err, ErrReadAddressNotFollowed) {
		t.Fatalf("err = %v, want ErrReadAddressNotFollowed", err)
	}
	follower.err = nil
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(follower.followed) != 2 {
		t.Fatalf("the retry must follow again, followed %v", follower.followed)
	}
}

func TestSetCopies_MySQLGrowthTellsTheReadAddress(t *testing.T) {
	svc, _, _, inst := setupMySQLCopiesTest(t)
	follower := &copiesFollower{}
	svc.endpoints = follower
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err != nil {
		t.Fatal(err)
	}
	if len(follower.followed) != 1 || follower.followed[0] != 3 {
		t.Fatalf("followed %v, want [3]", follower.followed)
	}
}
