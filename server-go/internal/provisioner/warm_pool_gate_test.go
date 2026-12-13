package provisioner

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// recordingGate stands in for the warm pool's leased hibernation switch.
type recordingGate struct {
	manages bool
	flips   []string
	wakes   int
	flipErr error
}

func (g *recordingGate) Wake(context.Context, *unstructured.Unstructured) error {
	g.wakes++
	return nil
}

func (g *recordingGate) Manages(*unstructured.Unstructured) bool { return g.manages }

func (g *recordingGate) PoolAnnotations() []string { return nil }

func (g *recordingGate) SetHibernation(_ context.Context, _ *unstructured.Unstructured, value string) error {
	g.flips = append(g.flips, value)
	return g.flipErr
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

// A pause refused because the pool holds the disk's lease leaves the nightly
// backup to the pool: the step in flight ends with the database asleep (backup
// suspended) or awake (backup resumed by the wake). Handing it back here would
// run nightly backups against a stopped Postgres (review of PR 1004, round 3).
func TestPostgreSQLPause_LeavesTheBackupToThePoolWhenTheDiskIsLeased(t *testing.T) {
	mock, prov := setupHibernationTest(t)
	seedPauseSchedule(t, mock)
	prov.SetWarmPoolGate(&recordingGate{manages: true, flipErr: storage.ErrWarmDiskLeased})
	if err := prov.Pause(context.Background(), pauseTestNS, pauseTestProject); !errors.Is(err, storage.ErrWarmDiskLeased) {
		t.Fatalf("err = %v", err)
	}
	if !pauseScheduleSuspended(mock) {
		t.Fatal("the nightly backup was handed back while the pool held the disk")
	}
}

// A database asleep in the pool runs no Postgres, so a failed pause of it keeps
// the nightly backup off whatever the failure was.
func TestPostgreSQLPause_KeepsTheBackupOffOnADatabaseAsleepInThePool(t *testing.T) {
	mock, prov := setupHibernationTest(t)
	seedPauseSchedule(t, mock)
	cluster := storedCluster(t, mock)
	cluster.SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	cluster.SetAnnotations(map[string]string{k8s.FencedInstancesAnnotation: `["*"]`})
	prov.SetWarmPoolGate(&recordingGate{manages: true, flipErr: errors.New("lease store down")})
	if err := prov.Pause(context.Background(), pauseTestNS, pauseTestProject); err == nil {
		t.Fatal("Pause succeeded")
	}
	if !pauseScheduleSuspended(mock) {
		t.Fatal("the nightly backup was handed back to a database asleep in the pool")
	}
}

// A pooled database that still serves gets its nightly backup back, as before.
func TestPostgreSQLPause_HandsTheBackupBackToAPooledDatabaseThatServes(t *testing.T) {
	mock, prov := setupHibernationTest(t)
	seedPauseSchedule(t, mock)
	prov.SetWarmPoolGate(&recordingGate{manages: true, flipErr: errors.New("lease store down")})
	if err := prov.Pause(context.Background(), pauseTestNS, pauseTestProject); err == nil {
		t.Fatal("Pause succeeded")
	}
	if pauseScheduleSuspended(mock) {
		t.Fatal("a pause that never hibernated left the nightly backup off")
	}
}
