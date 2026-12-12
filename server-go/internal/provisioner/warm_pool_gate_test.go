package provisioner

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// recordingGate stands in for the warm pool's leased hibernation switch.
type recordingGate struct {
	manages bool
	flips   []string
	wakes   int
}

func (g *recordingGate) Wake(context.Context, *unstructured.Unstructured) error {
	g.wakes++
	return nil
}

func (g *recordingGate) Manages(*unstructured.Unstructured) bool { return g.manages }

func (g *recordingGate) SetHibernation(_ context.Context, _ *unstructured.Unstructured, value string) error {
	g.flips = append(g.flips, value)
	return nil
}

// A pause of a database the warm pool manages goes through the pool's lease and
// token-guarded writer, never around it (review of PR 1001, finding 2).
func TestPostgreSQLPause_FlipsAPooledDatabaseThroughTheWarmPool(t *testing.T) {
	mock, prov := setupHibernationTest(t)
	gate := &recordingGate{manages: true}
	prov.SetWarmPoolGate(gate)
	if err := prov.Pause(context.Background(), pauseTestNS, pauseTestProject); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if len(gate.flips) != 1 || gate.flips[0] != hibernationOn {
		t.Fatalf("gate flips %v", gate.flips)
	}
	assertAnnotation(t, storedCluster(t, mock), hibernationAnnotation, "")
}

func TestPostgreSQLResume_FlipsAPooledDatabaseThroughTheWarmPool(t *testing.T) {
	_, prov := setupHibernationTest(t)
	gate := &recordingGate{manages: true}
	prov.SetWarmPoolGate(gate)
	_ = prov.Resume(context.Background(), pauseTestNS, pauseTestProject)
	if len(gate.flips) != 1 || gate.flips[0] != hibernationOff {
		t.Fatalf("gate flips %v", gate.flips)
	}
}

// A database the pool does not manage is flipped as it always was.
func TestPostgreSQLPause_FlipsAnUnpooledDatabaseDirectly(t *testing.T) {
	mock, prov := setupHibernationTest(t)
	gate := &recordingGate{}
	prov.SetWarmPoolGate(gate)
	if err := prov.Pause(context.Background(), pauseTestNS, pauseTestProject); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if len(gate.flips) != 0 {
		t.Fatalf("gate flips %v", gate.flips)
	}
	assertAnnotation(t, storedCluster(t, mock), hibernationAnnotation, hibernationOn)
}

// A paused serverless database that was asleep in the pool keeps its fence, so
// resuming it is the pool's wake (hibernation off, grow, unfence) under the
// disk's lease, never a bare hibernation flip that leaves it fenced and
// unresumable (review of PR 1004, finding 1).
func TestPostgreSQLResume_WakesADatabaseAsleepInThePoolThroughThePool(t *testing.T) {
	mock, prov := setupHibernationTest(t)
	cluster := storedCluster(t, mock)
	cluster.SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	cluster.SetAnnotations(map[string]string{k8s.FencedInstancesAnnotation: `["*"]`, hibernationAnnotation: hibernationOn})
	gate := &recordingGate{manages: true}
	prov.SetWarmPoolGate(gate)
	_ = prov.Resume(context.Background(), pauseTestNS, pauseTestProject)
	if gate.wakes != 1 || len(gate.flips) != 0 {
		t.Fatalf("wakes %d, flips %v", gate.wakes, gate.flips)
	}
	assertAnnotation(t, storedCluster(t, mock), hibernationAnnotation, hibernationOn)
}

// With the flag off nothing can wake a pool-fenced cluster, and Resume says so
// before it writes anything.
func TestPostgreSQLResume_RefusesAPoolFencedClusterWithoutThePool(t *testing.T) {
	mock, prov := setupHibernationTest(t)
	cluster := storedCluster(t, mock)
	cluster.SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	cluster.SetAnnotations(map[string]string{k8s.FencedInstancesAnnotation: `["*"]`, hibernationAnnotation: hibernationOn})
	if err := prov.Resume(context.Background(), pauseTestNS, pauseTestProject); !errors.Is(err, ErrClusterFenced) {
		t.Fatalf("err = %v", err)
	}
	assertAnnotation(t, storedCluster(t, mock), hibernationAnnotation, hibernationOn)
}

// An operator's fence on an always-on database is not the pool's: Resume treats
// it exactly as before the pool existed, waiting for the primary rather than
// refusing (review of PR 1004, finding 3).
func TestPostgreSQLResume_TreatsAnOperatorsFenceAsBefore(t *testing.T) {
	mock, prov := setupHibernationTest(t)
	storedCluster(t, mock).SetAnnotations(map[string]string{k8s.FencedInstancesAnnotation: `["hib-postgres-1"]`, hibernationAnnotation: hibernationOn})
	err := prov.Resume(context.Background(), pauseTestNS, pauseTestProject)
	if err == nil || errors.Is(err, ErrClusterFenced) {
		t.Fatalf("err = %v, want the usual wait to time out", err)
	}
	assertAnnotation(t, storedCluster(t, mock), hibernationAnnotation, hibernationOff)
}
