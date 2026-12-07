package dockerapps

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	siblingDB    = "db0002"
	strangerDB   = "db0003"
	strangerProj = "proj-xyz"
)

// fakeSiblings is project -> the namespaces of the other databases of its container.
type fakeSiblings struct {
	of  map[string][]string
	err error
}

func (s *fakeSiblings) OtherDatabasesOf(projectID string) ([]string, error) {
	return slices.Clone(s.of[projectID]), s.err
}

// siblingHarness is project A, whose container holds a second database, beside project B's database.
func siblingHarness(t *testing.T) (*harness, *fakeSiblings) {
	t.Helper()
	siblings := &fakeSiblings{of: map[string][]string{testProject: {siblingDB}}}
	h := newHarness(t, func(o *Options) {
		o.Projects = fakeScopes{testDB: testProject, strangerDB: strangerProj}
		o.ContainerDatabases = siblings
	})
	h.engine.addContainer(siblingDB, "excalibase-proj-def-postgres", map[string]string{labelManaged: "true"})
	h.engine.addContainer(strangerDB, "excalibase-proj-xyz-postgres", map[string]string{labelManaged: "true"})
	return h, siblings
}

func (h *harness) members(name string) []string {
	h.t.Helper()
	h.engine.mu.Lock()
	defer h.engine.mu.Unlock()
	net := h.engine.networks[name]
	if net == nil {
		return nil
	}
	return slices.Clone(net.members)
}

func TestProjectNetworkTakesEveryDatabaseOfItsContainerAndNoOther(t *testing.T) {
	h, _ := siblingHarness(t)
	h.deploy(freeApp(), "dep-1")

	members := h.members(testNet)
	if !slices.Contains(members, testDB) || !slices.Contains(members, siblingDB) {
		t.Errorf("project network members %v: want the first database and the container's second one", members)
	}
	if slices.Contains(members, strangerDB) {
		t.Errorf("another project's database joined the network: %v", members)
	}
}

func TestProjectNetworkHoldsOnlyTheFirstDatabaseWithoutContainerDatabases(t *testing.T) {
	h, _ := siblingHarness(t)
	h.rt.opts.ContainerDatabases = nil
	h.deploy(freeApp(), "dep-1")

	if members := h.members(testNet); slices.Contains(members, siblingDB) {
		t.Errorf("with no container databases wired the second database joined: %v", members)
	}
}

func TestAProjectDatabasesUnreadableFailsTheDeploy(t *testing.T) {
	h, siblings := siblingHarness(t)
	siblings.err = errors.New("pq: connection refused")
	opts := renderOptions()
	opts.DeployID = "dep-1"
	workload, err := k8s.RenderAppWorkload(testDB, freeApp(), stubResolver{}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.rt.ApplyAppWorkload(context.Background(), testDB, workload); err == nil {
		t.Error("an unreadable container must fail the deploy, not leave its databases off the network unsaid")
	}
}

func TestASecondDatabaseNotBuiltYetDoesNotFailTheDeploy(t *testing.T) {
	h, siblings := siblingHarness(t)
	siblings.of[testProject] = []string{siblingDB, "db-not-there"}
	h.deploy(freeApp(), "dep-1")

	if members := h.members(testNet); !slices.Contains(members, siblingDB) {
		t.Errorf("the built second database is not on the network: %v", members)
	}
}

func TestReconcilePutsARecreatedSecondDatabaseBack(t *testing.T) {
	h, _ := siblingHarness(t)
	h.deploy(freeApp(), "dep-1")
	if err := h.engine.NetworkDisconnect(context.Background(), testNet, siblingDB, true); err != nil {
		t.Fatal(err)
	}

	if err := h.rt.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if members := h.members(testNet); !slices.Contains(members, siblingDB) {
		t.Errorf("a recreated second database stays off its project's network: %v", members)
	}
}

func TestRemovingTheProjectNetworkTakesAStoppedSecondDatabaseOff(t *testing.T) {
	h, _ := siblingHarness(t)
	h.deploy(freeApp(), "dep-1")
	if !slices.Contains(h.members(testNet), siblingDB) {
		t.Fatal("the second database never joined the project network")
	}
	h.engine.mu.Lock()
	h.engine.containers[siblingDB].state = "exited"
	h.engine.mu.Unlock()

	if err := h.rt.removeProjectNetwork(context.Background(), testProject, testDB); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, left := h.engine.networks[testNet]; left {
		t.Error("the project network is left behind")
	}
	h.engine.mu.Lock()
	defer h.engine.mu.Unlock()
	if nets := h.engine.containers[siblingDB].networks; slices.Contains(nets, testNet) {
		t.Errorf("a stopped second database is still configured on the removed network: %v", nets)
	}
}

func TestRemakingAnOlderProjectNetworkTakesAStoppedSecondDatabaseAlong(t *testing.T) {
	h, _ := siblingHarness(t)
	h.rollout(freeApp(), "dep-1")
	h.engine.mu.Lock()
	h.engine.containers[siblingDB].state = "exited"
	h.engine.mu.Unlock()
	verified(t, h)

	if err := h.rt.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if option, _ := projectNetworkOption(h); option != gatewayIsolated {
		t.Fatalf("the older network was kept: %+v", h.engine.networks[testNet].options)
	}
	if members := h.members(testNet); !slices.Contains(members, siblingDB) {
		t.Errorf("the stopped second database is not on the remade network: %v", members)
	}
}
