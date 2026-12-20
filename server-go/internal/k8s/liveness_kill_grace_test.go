package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// A pod the liveness probe kills has a manager that no longer answers, so the
// operator's 1800 s grace period (stopDelay) only keeps a copy missing. The
// probe's own grace period ends that kill sooner and nothing else: a delete,
// drain, restart, switchover or pause keeps the pod's grace period.
func assertLivenessKillGrace(t *testing.T, cluster *unstructured.Unstructured) {
	t.Helper()
	grace, found := probeField(t, cluster, "liveness", "terminationGracePeriodSeconds")
	if !found || grace != livenessKillGraceSeconds {
		t.Errorf("liveness terminationGracePeriodSeconds = %d (found %v), want %d", grace, found, livenessKillGraceSeconds)
	}
	liveness, _, _ := unstructured.NestedMap(cluster.Object, "spec", "probes", "liveness")
	if len(liveness) != 1 {
		t.Errorf("liveness probe has %v, want only the grace period: period and threshold stay the operator's", liveness)
	}
	for _, field := range []string{"stopDelay", "smartShutdownTimeout", "switchoverDelay"} {
		if value, set, _ := unstructured.NestedFieldNoCopy(cluster.Object, "spec", field); set {
			t.Errorf("spec.%s = %v: every other shutdown keeps the operator's time", field, value)
		}
	}
}

// The operator's own default for this probe from 1.31: the primary lease (15 s)
// minus its renew deadline (10 s). Being equal, an upgrade does not roll the pods again.
func TestLivenessKillGraceIsTheLeaseSlack(t *testing.T) {
	const leaseDuration, renewDeadline = 15, 10
	if livenessKillGraceSeconds != leaseDuration-renewDeadline {
		t.Errorf("livenessKillGraceSeconds = %d, want %d", livenessKillGraceSeconds, leaseDuration-renewDeadline)
	}
}

func TestBuildPostgreSQLCluster_LivenessKillEndsSooner(t *testing.T) {
	assertLivenessKillGrace(t, BuildPostgreSQLCluster(fastWakeTestOpts(false)))
}

func TestBuildPostgreSQLCluster_ServerlessKeepsTheLivenessGrace(t *testing.T) {
	opts := fastWakeTestOpts(false)
	opts.Serverless = true

	cluster := BuildPostgreSQLCluster(opts)

	assertLivenessKillGrace(t, cluster)
	if period, _ := probeField(t, cluster, "readiness", "periodSeconds"); period != 1 {
		t.Errorf("serverless readiness periodSeconds = %d, want 1", period)
	}
}

func TestBuildPostgreSQLCluster_DocumentDBKeepsItsSixtySecondStopAndGetsTheGraceToo(t *testing.T) {
	cluster := BuildPostgreSQLCluster(fastWakeTestOpts(true))

	if grace, _ := probeField(t, cluster, "liveness", "terminationGracePeriodSeconds"); grace != livenessKillGraceSeconds {
		t.Errorf("liveness grace = %d, want %d", grace, livenessKillGraceSeconds)
	}
	if stop, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "stopDelay"); stop != documentDBStopDelaySeconds {
		t.Errorf("stopDelay = %d, want its %d", stop, documentDBStopDelaySeconds)
	}
}

func TestSetServerlessProbes_KeepsTheLivenessGrace(t *testing.T) {
	cluster := BuildPostgreSQLCluster(fastWakeTestOpts(false))

	if err := SetServerlessProbes(cluster); err != nil {
		t.Fatal(err)
	}

	assertLivenessKillGrace(t, cluster)
}

func TestWithLivenessKillGrace_AddsItToAClusterMadeBefore(t *testing.T) {
	before := legacyCluster()

	changed, differs := WithLivenessKillGrace(before)

	if !differs {
		t.Fatal("a cluster without the grace period must report a difference")
	}
	assertLivenessKillGrace(t, changed)
	if _, found, _ := unstructured.NestedMap(before.Object, "spec", "probes"); found {
		t.Error("the input cluster was mutated")
	}
}

func TestWithLivenessKillGrace_NoChangeWhenAlreadySet(t *testing.T) {
	current := BuildPostgreSQLCluster(fastWakeTestOpts(false))

	if _, differs := WithLivenessKillGrace(current); differs {
		t.Error("a cluster that has it must not differ, or it would roll for nothing")
	}
}

func TestWithLivenessKillGrace_KeepsWhatTheLivenessProbeAlreadyHas(t *testing.T) {
	current := legacyCluster()
	_ = unstructured.SetNestedField(current.Object, int64(20), "spec", "probes", "liveness", "periodSeconds")

	changed, _ := WithLivenessKillGrace(current)

	if period, _ := probeField(t, changed, "liveness", "periodSeconds"); period != 20 {
		t.Errorf("liveness periodSeconds = %d, want the 20 already set", period)
	}
}

func TestWithLivenessKillGrace_KeepsAValueAlreadySet(t *testing.T) {
	current := legacyCluster()
	_ = unstructured.SetNestedField(current.Object, int64(40), "spec", "probes", "liveness", "terminationGracePeriodSeconds")

	if _, differs := WithLivenessKillGrace(current); differs {
		t.Error("a grace period someone set must stay")
	}
}

// Existing databases must not restart because the platform was upgraded: the
// operator replaces the pods when a probe changes (k3d, CloudNativePG 1.30.1).
// So only changes that restart the pods anyway may carry the grace period.
func TestEditsThatDoNotRestartPodsLeaveTheLivenessProbeAlone(t *testing.T) {
	edits := map[string]*unstructured.Unstructured{
		"copies":        WithCopies(legacyCluster(), 2),
		"archive":       first(WithArchiveTimeout(legacyCluster(), "10m")),
		"storage":       WithStorageSize(legacyCluster(), "2Gi"),
		"parameter":     first(WithPostgresParameter(legacyCluster(), "work_mem", "4MB")),
		"sizing-of":     WithSizingOf(legacyCluster(), legacyCluster()),
		"tenant params": WithTenantParameters(legacyCluster(), map[string]string{"work_mem": "4MB"}),
	}
	for name, edited := range edits {
		if _, found, _ := unstructured.NestedMap(edited.Object, "spec", "probes", "liveness"); found {
			t.Errorf("%s: a liveness probe appeared on a running cluster, which rolls its pods", name)
		}
	}
}

func first(cluster *unstructured.Unstructured, _ bool) *unstructured.Unstructured { return cluster }

// A plan change replaces the pods anyway, like the fast probes it already carries.
func TestWithTierReady_GivesAClusterMadeBeforeTheLivenessGrace(t *testing.T) {
	tier := config.TierConfig{Instances: 1, StorageSize: "1Gi", Memory: "512Mi", CPU: "500m"}

	assertLivenessKillGrace(t, WithTierReady(legacyCluster(), tier, "1Gi", 1))
}
