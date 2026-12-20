package provisioner

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// The wait for a woken cluster checks every second: CNPG brings the primary
// back in about 4 s with 1 s probes, and a 5 s poll would add up to 5 s more.
func TestNewPostgreSQLProvisioner_ResumeChecksEverySecondWithinFiveMinutes(t *testing.T) {
	prov := NewPostgreSQLProvisioner(k8s.NewMockClient(), "")

	if prov.resumePoll != time.Second {
		t.Errorf("resume poll = %v, want 1s", prov.resumePoll)
	}
	if prov.resumeTimeout != 5*time.Minute {
		t.Errorf("resume timeout = %v, want 5m", prov.resumeTimeout)
	}
}

func clusterProbePeriod(t *testing.T, cluster *unstructured.Unstructured, probe string) int64 {
	t.Helper()
	period, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "probes", probe, "periodSeconds")
	return period
}

// A cluster made before the fast probes gets them in the same write that wakes
// it: its pods are being created anyway, so the change costs no extra restart.
func TestPostgreSQLResume_GivesAClusterMadeBeforeTheFastProbes(t *testing.T) {
	mock := k8s.NewMockClient()
	cluster := newHibernationTestCluster(1)
	cluster.SetAnnotations(map[string]string{hibernationAnnotation: hibernationOn})
	mock.CRDs[pauseTestClusterKey] = cluster
	prov := NewPostgreSQLProvisioner(&readyAfterClient{MockClient: mock, readyAfter: 1}, "")
	prov.resumeTimeout, prov.resumePoll = time.Second, time.Millisecond

	if err := prov.Resume(context.Background(), pauseTestNS, pauseTestProject); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	stored := storedCluster(t, mock)
	assertAnnotation(t, stored, hibernationAnnotation, hibernationOff)
	for _, probe := range []string{"startup", "readiness"} {
		if period := clusterProbePeriod(t, stored, probe); period != 1 {
			t.Errorf("%s periodSeconds after resume = %d, want 1", probe, period)
		}
	}
}

// Pausing leaves the spec alone: a probe change on a running cluster would roll
// its pods just as the hibernation shuts them down.
func TestPostgreSQLPause_LeavesTheProbesAlone(t *testing.T) {
	mock, prov := setupHibernationTest(t)

	if err := prov.Pause(context.Background(), pauseTestNS, pauseTestProject); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if _, found, _ := unstructured.NestedMap(storedCluster(t, mock).Object, "spec", "probes"); found {
		t.Error("pause must not change the probes")
	}
}

// A Resume retried on a cluster that is already awake (a stuck RESUMING row)
// must not change its spec: that would roll the running pods.
func TestPostgreSQLResume_LeavesARunningClusterSpecAlone(t *testing.T) {
	mock := k8s.NewMockClient()
	cluster := newHibernationTestCluster(1)
	cluster.SetAnnotations(map[string]string{hibernationAnnotation: hibernationOff})
	mock.CRDs[pauseTestClusterKey] = cluster
	prov := NewPostgreSQLProvisioner(&readyAfterClient{MockClient: mock, readyAfter: 1}, "")
	prov.resumeTimeout, prov.resumePoll = time.Second, time.Millisecond

	if err := prov.Resume(context.Background(), pauseTestNS, pauseTestProject); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if _, found, _ := unstructured.NestedMap(storedCluster(t, mock).Object, "spec", "probes"); found {
		t.Error("resume of an awake cluster added probes, which would roll its pods")
	}
}

// The same write gives it the liveness kill's grace period, so a hung manager
// does not keep a woken database one copy short for the operator's 1800 s.
func TestPostgreSQLResume_GivesAClusterMadeBeforeTheLivenessGrace(t *testing.T) {
	mock := k8s.NewMockClient()
	cluster := newHibernationTestCluster(1)
	cluster.SetAnnotations(map[string]string{hibernationAnnotation: hibernationOn})
	mock.CRDs[pauseTestClusterKey] = cluster
	prov := NewPostgreSQLProvisioner(&readyAfterClient{MockClient: mock, readyAfter: 1}, "")
	prov.resumeTimeout, prov.resumePoll = time.Second, time.Millisecond

	if err := prov.Resume(context.Background(), pauseTestNS, pauseTestProject); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	grace, found, _ := unstructured.NestedInt64(storedCluster(t, mock).Object, "spec", "probes", "liveness", "terminationGracePeriodSeconds")
	if !found || grace != 5 {
		t.Errorf("liveness grace after resume = %d (found %v), want 5", grace, found)
	}
}
