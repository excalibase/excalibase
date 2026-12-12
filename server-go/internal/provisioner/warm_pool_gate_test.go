package provisioner

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// recordingGate stands in for the warm pool's leased hibernation switch.
type recordingGate struct {
	manages bool
	flips   []string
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
