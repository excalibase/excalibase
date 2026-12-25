package k8s

import (
	"reflect"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var (
	smallPostgresPlan = config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5", StatementTimeout: "15s"}
	largePostgresPlan = config.TierConfig{Instances: 3, StorageSize: "50Gi", Memory: "4Gi", CPU: "2", StatementTimeout: "30s"}
)

func clusterParams(t *testing.T, cluster *unstructured.Unstructured) map[string]string {
	t.Helper()
	params, _, err := unstructured.NestedStringMap(cluster.Object, "spec", "postgresql", "parameters")
	if err != nil {
		t.Fatalf("read parameters: %v", err)
	}
	return params
}

func clusterOf(plan config.TierConfig, tenant map[string]string) *unstructured.Unstructured {
	opts := clusterOpts("p1", "org-p1")
	opts.Tier = plan
	opts.Parameters = tenant
	return BuildPostgreSQLCluster(opts)
}

// olderCluster is a small cluster as it was made before the guard existed.
func olderCluster(tenant map[string]string) *unstructured.Unstructured {
	older := clusterOf(smallPostgresPlan, tenant)
	unstructured.RemoveNestedField(older.Object, "spec", "postgresql", "parameters", parallelWorkersParameter)
	unstructured.RemoveNestedField(older.Object, "spec", "postgresql", "parameters", hashMemParameter)
	if _, tenants := tenant[workMemParameter]; !tenants {
		unstructured.RemoveNestedField(older.Object, "spec", "postgresql", "parameters", workMemParameter)
	}
	if _, tenants := tenant[jitParameter]; !tenants {
		unstructured.RemoveNestedField(older.Object, "spec", "postgresql", "parameters", jitParameter)
	}
	older.SetAnnotations(nil)
	return older
}

func wantSetting(t *testing.T, cluster *unstructured.Unstructured, name, want string) {
	t.Helper()
	got, set := clusterParams(t, cluster)[name]
	if want == "" && set {
		t.Errorf("%s = %q, want it left to Postgres", name, got)
	} else if want != "" && got != want {
		t.Errorf("%s = %q, want %q", name, got, want)
	}
}

// Bug 56: on a 512Mi database each parallel worker of a query takes a work_mem
// of its own and JIT keeps the compiler's memory, so five sessions running
// sorts and hash joins took 230 MiB of the 512 and ten were killed for memory.
func TestASmallPlanRunsEachQueryInOneProcessWithoutJIT(t *testing.T) {
	cluster := clusterOf(smallPostgresPlan, nil)
	wantSetting(t, cluster, parallelWorkersParameter, "0")
	wantSetting(t, cluster, jitParameter, "off")
	wantSetting(t, cluster, hashMemParameter, "1")
}

// Control: the same builder gives a larger plan none of it, so a customer on
// 4Gi sees no change at all.
func TestALargerPlanKeepsPostgresDefaults(t *testing.T) {
	cluster := clusterOf(largePostgresPlan, nil)
	wantSetting(t, cluster, parallelWorkersParameter, "")
	wantSetting(t, cluster, jitParameter, "")
	wantSetting(t, cluster, hashMemParameter, "")
	if len(platformDefaults(cluster)) != 0 {
		t.Errorf("a 4Gi cluster lists platform defaults: %v", platformDefaults(cluster))
	}
}

// The parallelism is the platform's: it is not in the tenant's list, and a
// value that got into the request anyway never reaches the cluster.
func TestTheTenantCannotRaiseTheSmallPlansParallelism(t *testing.T) {
	for _, name := range []string{parallelWorkersParameter, hashMemParameter} {
		if config.TenantTunableParameter(name) {
			t.Fatalf("%s must not be tunable", name)
		}
	}
	cluster := clusterOf(smallPostgresPlan, map[string]string{parallelWorkersParameter: "8", hashMemParameter: "4"})
	wantSetting(t, cluster, parallelWorkersParameter, "0")
	wantSetting(t, cluster, hashMemParameter, "1")
}

// jit is the tenant's to choose, so the platform only fills it in when the
// tenant has not: jit=on, on a small plan, stays on at every step.
func TestTheTenantsOwnJITIsRespectedEverywhere(t *testing.T) {
	built := clusterOf(smallPostgresPlan, map[string]string{jitParameter: "on"})
	wantSetting(t, built, jitParameter, "on")
	if slices.Contains(platformDefaults(built), jitParameter) {
		t.Errorf("the tenant's jit is listed as the platform's: %v", platformDefaults(built))
	}

	moved := WithTier(built, smallPostgresPlan, "5Gi")
	wantSetting(t, moved, jitParameter, "on")
	grown := WithTier(built, largePostgresPlan, "50Gi")
	wantSetting(t, grown, jitParameter, "on")

	reconciled, _ := WithMemoryGuard(olderCluster(map[string]string{jitParameter: "on"}), smallPostgresPlan)
	wantSetting(t, reconciled, jitParameter, "on")
	wantSetting(t, reconciled, parallelWorkersParameter, "0")

	retuned := WithTenantParameters(clusterOf(smallPostgresPlan, nil), map[string]string{jitParameter: "on"})
	wantSetting(t, retuned, jitParameter, "on")
	if got := TenantParameters(retuned); got[jitParameter] != "on" {
		t.Errorf("tenant parameters = %v, want jit=on", got)
	}
}

// A tenant who chose jit=off keeps it after a move to a larger plan, because
// it is theirs; one who chose nothing gets Postgres's own back.
func TestAPlanChangeMovesOnlyThePlatformsJIT(t *testing.T) {
	chose := WithTier(clusterOf(smallPostgresPlan, map[string]string{jitParameter: "off"}), largePostgresPlan, "50Gi")
	wantSetting(t, chose, jitParameter, "off")

	chosenNothing := WithTier(clusterOf(smallPostgresPlan, nil), largePostgresPlan, "50Gi")
	wantSetting(t, chosenNothing, jitParameter, "")
	wantSetting(t, chosenNothing, parallelWorkersParameter, "")
	if len(platformDefaults(chosenNothing)) != 0 {
		t.Errorf("platform defaults left after a move to 4Gi: %v", platformDefaults(chosenNothing))
	}

	shrunk := WithTier(clusterOf(largePostgresPlan, nil), smallPostgresPlan, "5Gi")
	wantSetting(t, shrunk, parallelWorkersParameter, "0")
	wantSetting(t, shrunk, jitParameter, "off")
}

// What the platform filled in is not shown as the tenant's setting, is not
// handed to a clone as a choice, and does not outlive the tenant's own choice.
func TestThePlatformsJITIsNotTheTenantsSetting(t *testing.T) {
	cluster := clusterOf(smallPostgresPlan, map[string]string{"work_mem": "4MB"})
	wantSetting(t, cluster, jitParameter, "off")
	if got := TenantParameters(cluster); len(got) != 1 || got["work_mem"] != "4MB" {
		t.Fatalf("tenant parameters = %v, want only work_mem=4MB", got)
	}

	cleared := WithTenantParameters(cluster, map[string]string{})
	wantSetting(t, cleared, jitParameter, "off") // the platform's default is put back
	if got := TenantParameters(cleared); len(got) != 0 {
		t.Errorf("tenant parameters after clearing = %v, want none", got)
	}

	chosen := WithTenantParameters(cleared, map[string]string{jitParameter: "on"})
	wantSetting(t, chosen, jitParameter, "on")
	cleared = WithTenantParameters(chosen, map[string]string{})
	wantSetting(t, cleared, jitParameter, "off")
	if got := platformDefaults(cleared); len(got) != 2 || got[0] != jitParameter {
		t.Errorf("platform defaults = %v, want jit and work_mem", got)
	}
}

// WithMemoryGuard is what reaches clusters made before: it writes what the
// plan names, changes nothing else, and says whether it had to.
func TestWithMemoryGuardReachesAnOlderSmallCluster(t *testing.T) {
	older := olderCluster(map[string]string{"work_mem": "8MB"})
	changed, differs := WithMemoryGuard(older, smallPostgresPlan)
	if !differs {
		t.Fatalf("an older cluster was reported as already guarded: %v", clusterParams(t, older))
	}
	wantSetting(t, changed, parallelWorkersParameter, "0")
	wantSetting(t, changed, jitParameter, "off")
	wantSetting(t, changed, hashMemParameter, "1")
	for name, want := range clusterParams(t, older) {
		if clusterParams(t, changed)[name] != want {
			t.Errorf("%s changed from %q to %q", name, want, clusterParams(t, changed)[name])
		}
	}
	if _, again := WithMemoryGuard(changed, smallPostgresPlan); again {
		t.Error("a cluster already at the plan's settings was reported as different")
	}
	if _, set := clusterParams(t, older)[parallelWorkersParameter]; set {
		t.Error("the original cluster was changed")
	}
}

func TestWithMemoryGuardLeavesALargeClusterAlone(t *testing.T) {
	cluster := clusterOf(largePostgresPlan, map[string]string{"work_mem": "64MB"})
	if _, differs := WithMemoryGuard(cluster, largePostgresPlan); differs {
		t.Error("a 4Gi cluster was changed")
	}
}

// The guard writes no connection limit, so a replica cluster can never run
// with fewer connections than its primary because of it.
func TestTheGuardLeavesTheConnectionLimitAlone(t *testing.T) {
	for _, name := range MemoryGuardNames {
		if name == "max_connections" {
			t.Fatal("the memory guard must not set max_connections")
		}
	}
	for _, plan := range []config.TierConfig{smallPostgresPlan, largePostgresPlan} {
		wantSetting(t, clusterOf(plan, nil), "max_connections", "100")
	}
}

// The note of what the platform filled in sits beside the annotation a backed-up
// cluster already carries, and leaves with its last entry without taking it.
func TestThePlatformDefaultsNoteKeepsOtherAnnotations(t *testing.T) {
	opts := clusterOpts("p1", "org-p1")
	opts.Tier = smallPostgresPlan
	opts.Backup = &BackupOpts{Bucket: "b", SecretName: "s", Schedule: "0 0 * * *", RetentionDays: 7}
	cluster := BuildPostgreSQLCluster(opts)
	if cluster.GetAnnotations()[SkipEmptyWalArchiveCheckAnnotation] != "enabled" || cluster.GetAnnotations()[platformDefaultsAnnotation] != "jit,work_mem" {
		t.Fatalf("annotations = %v, want both", cluster.GetAnnotations())
	}
	chosen := WithTenantParameters(cluster, map[string]string{jitParameter: "off", "work_mem": "4MB"})
	if got := chosen.GetAnnotations(); got[SkipEmptyWalArchiveCheckAnnotation] != "enabled" || got[platformDefaultsAnnotation] != "" {
		t.Errorf("annotations after the tenant chose jit = %v, want only the backup one", got)
	}
}

// Bug 56, second half: with 60 connections the heavy load was still killed in
// some runs, so a small plan also runs with a lower work_mem, a default of the
// tenant's list like jit.
func TestASmallPlanDefaultsWorkMemTo1MB(t *testing.T) {
	cluster := clusterOf(smallPostgresPlan, nil)
	wantSetting(t, cluster, "work_mem", "1MB")
	if got := platformDefaults(cluster); len(got) != 2 || got[0] != jitParameter || got[1] != "work_mem" {
		t.Errorf("platform defaults = %v, want jit and work_mem", got)
	}
	if got := TenantParameters(cluster); len(got) != 0 {
		t.Errorf("the platform's work_mem is shown as the tenant's: %v", got)
	}
	wantSetting(t, clusterOf(largePostgresPlan, nil), "work_mem", "")
}

func TestATenantsOwnWorkMemAlwaysWins(t *testing.T) {
	for _, own := range []string{"4MB", "2MB", "1MB", "16MB"} {
		built := clusterOf(smallPostgresPlan, map[string]string{"work_mem": own})
		wantSetting(t, built, "work_mem", own)
		wantSetting(t, WithTier(built, smallPostgresPlan, "5Gi"), "work_mem", own)
		wantSetting(t, WithTier(built, largePostgresPlan, "50Gi"), "work_mem", own)
		reconciled, _ := WithMemoryGuard(olderCluster(map[string]string{"work_mem": own}), smallPostgresPlan)
		wantSetting(t, reconciled, "work_mem", own)
		if got := TenantParameters(reconciled); got["work_mem"] != own {
			t.Errorf("tenant parameters = %v, want work_mem=%s", got, own)
		}
	}
}

func TestAnOlderSmallClusterGetsWorkMemWithoutARestart(t *testing.T) {
	older := olderCluster(nil)
	wantSetting(t, older, "work_mem", "")
	guarded, changed := WithClusterMemoryGuard(older)
	if !changed {
		t.Fatal("the reconcile pass did not add work_mem")
	}
	wantSetting(t, guarded, "work_mem", "1MB")
	if _, again := WithClusterMemoryGuard(guarded); again {
		t.Error("a second pass changed the cluster again")
	}
}

func TestAPlanChangeToALargerPlanTakesTheDefaultWorkMemBack(t *testing.T) {
	grown := WithTier(clusterOf(smallPostgresPlan, nil), largePostgresPlan, "50Gi")
	wantSetting(t, grown, "work_mem", "")
	wantSetting(t, WithTier(grown, smallPostgresPlan, "5Gi"), "work_mem", "1MB")
}

func TestTheTenantsOwnChoiceReplacesThePlatformsWorkMem(t *testing.T) {
	cluster := clusterOf(smallPostgresPlan, nil)
	chosen := WithTenantParameters(cluster, map[string]string{"work_mem": "8MB"})
	wantSetting(t, chosen, "work_mem", "8MB")
	cleared := WithTenantParameters(chosen, map[string]string{})
	wantSetting(t, cleared, "work_mem", "1MB")
}

// The tenant bound is a sixteenth of the plan's memory: 32MB on 512Mi. The
// default is far inside it, and the bound still refuses more.
func TestTheTenantWorkMemBoundStillHolds(t *testing.T) {
	plan := config.TierConfig{Memory: "512Mi"}
	if err := config.ValidateTenantParameters(map[string]string{"work_mem": "32MB"}, plan); err != nil {
		t.Errorf("32MB is refused: %v", err)
	}
	if err := config.ValidateTenantParameters(map[string]string{"work_mem": "33MB"}, plan); err == nil {
		t.Error("33MB is accepted on 512Mi")
	}
}

// A database that already runs with the platform's earlier 2MB is moved by a
// change of that one setting, which Postgres takes with a reload.
func TestAClusterOnTheEarlierWorkMemIsMovedByThatSettingAlone(t *testing.T) {
	earlier := clusterOf(smallPostgresPlan, nil)
	_ = unstructured.SetNestedField(earlier.Object, "2MB", "spec", "postgresql", "parameters", workMemParameter)

	moved, changed := WithClusterMemoryGuard(earlier)
	if !changed {
		t.Fatal("the pass left the platform's 2MB")
	}
	wantSetting(t, moved, workMemParameter, "1MB")
	if got := TenantParameters(moved); len(got) != 0 {
		t.Errorf("the platform's work_mem is shown as the tenant's: %v", got)
	}
	_ = unstructured.SetNestedField(moved.Object, "2MB", "spec", "postgresql", "parameters", workMemParameter)
	if !reflect.DeepEqual(moved.Object, earlier.Object) {
		t.Errorf("more than work_mem changed:\n%v\n%v", moved.Object, earlier.Object)
	}
}

func TestThePlatformKnowsItsOwnGuardValues(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		want        bool
	}{
		{workMemParameter, smallPlanWorkMem, true},
		{workMemParameter, earlierSmallPlanWorkMem, true},
		{workMemParameter, "8MB", false},
		{jitParameter, "off", true},
		{jitParameter, "on", false},
		{"max_connections", "60", false},
	} {
		if got := MemoryGuardWrote(tc.name, tc.value); got != tc.want {
			t.Errorf("MemoryGuardWrote(%q, %q) = %v, want %v", tc.name, tc.value, got, tc.want)
		}
	}
}
