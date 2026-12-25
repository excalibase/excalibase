package k8s

import (
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// A plan under smallPlanMemory (512Mi on Free) cannot hold what a few busy
// sessions can ask of Postgres, and the pod is then killed for memory, taking
// the whole database with it (bug 56). Measured on that plan with 5 sessions
// running sorts and hash joins: 230 MiB of the 512 MiB went to them with the
// defaults, 54 MiB with the three settings below, and the plan was killed at
// 10 such sessions before. After, it was alive at 40 in every run but killed at 60
// in 2 of 4 runs (part 1, max_connections 100), so the three settings alone do
// not hold 60: see work_mem below. In short:
//   - parallel workers: each worker of a query takes a work_mem of its own, and
//     the half CPU of the plan makes them no faster;
//   - jit: compiling a query keeps the compiler's memory for the session;
//   - hash_mem_multiplier: a hash table may take twice work_mem by default.
const (
	parallelWorkersParameter = "max_parallel_workers_per_gather"
	jitParameter             = "jit"
	hashMemParameter         = "hash_mem_multiplier"
	workMemParameter         = "work_mem"

	// platformDefaultsAnnotation lists the settings of the tenant's own list that
	// the platform wrote because the tenant had chosen none. They are not the
	// tenant's: the settings page does not show them, a clone does not inherit
	// them as choices, and the tenant's own jit=on replaces them.
	platformDefaultsAnnotation = "excalibase.io/platform-defaults"

	resourceLimits = "limits"
	resourcesField = "resources"
	resourceMemory = "memory"
)

// smallPlanWorkMem is the work_mem a small plan starts with, a quarter of
// Postgres's 4MB (EXC-1027). With 2MB and a full shared buffer cache, 57
// sessions sorting at once were still killed for memory; with 1MB they were
// not. A query that does not fit it spills to disk and takes longer.
const smallPlanWorkMem = "1MB"

// earlierSmallPlanWorkMem is what small plans had before; a single host has no
// note of who wrote a value, so this is how the platform knows its own.
const earlierSmallPlanWorkMem = "2MB"

// MemoryGuardWrote says whether value is one the platform has written for a
// setting of the tenant's list. Any other value is somebody's own choice.
func MemoryGuardWrote(name, value string) bool {
	switch name {
	case workMemParameter:
		return value == smallPlanWorkMem || value == earlierSmallPlanWorkMem
	case jitParameter:
		return value == "off"
	}
	return false
}

// MemoryGuardNames are every setting the guard may write, for a caller that
// puts a running database back on its plan's settings.
var MemoryGuardNames = []string{parallelWorkersParameter, jitParameter, hashMemParameter, workMemParameter}

// MemoryGuardSettings are the settings a plan runs with: none for a plan of
// smallPlanMemory or more, which keeps Postgres's own. A plan whose memory
// cannot be read gets none: its cluster is refused for that reason anyway.
func MemoryGuardSettings(tier config.TierConfig) map[string]string {
	memory, err := resource.ParseQuantity(tier.Memory)
	if err != nil || memory.Cmp(resource.MustParse(smallPlanMemory)) >= 0 {
		return nil
	}
	return map[string]string{parallelWorkersParameter: "0", jitParameter: "off", hashMemParameter: "1", workMemParameter: smallPlanWorkMem}
}

// WithMemoryGuard is a copy of the cluster with the memory guard its plan
// names, and whether that differs from what the cluster has. It is how a new
// cluster, a plan change, a tenant's new settings and every cluster made
// before the guard are brought to the same place. The settings reload, so a
// running database is not restarted by it.
//
// The tenant's own choice always wins: a setting of the tenant's list that the
// tenant has set is left as it is, and one the platform wrote earlier is
// replaced only by the plan's current value or removed.
func WithMemoryGuard(cluster *unstructured.Unstructured, tier config.TierConfig) (*unstructured.Unstructured, bool) {
	changed := cluster.DeepCopy()
	spec, _, _ := unstructured.NestedMap(changed.Object, "spec")
	if spec == nil {
		spec = map[string]interface{}{}
	}
	params := postgresParameters(spec)
	before := maps.Clone(params)
	beforeDefaults := platformDefaults(changed)

	want := MemoryGuardSettings(tier)
	defaulted := map[string]bool{}
	for _, name := range MemoryGuardNames {
		if config.TenantTunableParameter(name) {
			if guardTunable(params, name, want, slices.Contains(beforeDefaults, name)) {
				defaulted[name] = true
			}
			continue
		}
		delete(params, name)
		if value, ok := want[name]; ok {
			params[name] = value
		}
	}
	names := make([]string, 0, len(defaulted))
	for name := range defaulted {
		names = append(names, name)
	}
	slices.Sort(names)
	if maps.Equal(before, params) && slices.Equal(beforeDefaults, names) {
		return cluster, false
	}
	setPostgresParameters(spec, params)
	_ = unstructured.SetNestedMap(changed.Object, spec, "spec")
	setPlatformDefaults(changed, names)
	return changed, true
}

// guardTunable settles one setting of the tenant's list and says whether the
// platform's value is now the one in params. Whatever the platform wrote earlier
// (wasPlatforms) is dropped first, so only the tenant's own choice stays.
func guardTunable(params map[string]interface{}, name string, want map[string]string, wasPlatforms bool) bool {
	if wasPlatforms {
		delete(params, name)
	}
	if _, tenants := params[name]; tenants {
		return false
	}
	value, ok := want[name]
	if ok {
		params[name] = value
	}
	return ok
}

// platformDefaults are the tenant-list settings the platform wrote, sorted.
func platformDefaults(cluster *unstructured.Unstructured) []string {
	raw := cluster.GetAnnotations()[platformDefaultsAnnotation]
	if raw == "" {
		return nil
	}
	return strings.Split(raw, ",")
}

func setPlatformDefaults(cluster *unstructured.Unstructured, names []string) {
	annotations := cluster.GetAnnotations()
	if len(names) == 0 {
		delete(annotations, platformDefaultsAnnotation)
	} else {
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[platformDefaultsAnnotation] = strings.Join(names, ",")
	}
	if len(annotations) == 0 {
		annotations = nil
	}
	cluster.SetAnnotations(annotations)
}

// clusterPlan is the part of a plan the guard reads, taken from the cluster
// itself so a change of the tenant's settings needs no plan lookup.
func clusterPlan(cluster *unstructured.Unstructured) config.TierConfig {
	memory, _, _ := unstructured.NestedString(cluster.Object, "spec", resourcesField, resourceLimits, resourceMemory)
	return config.TierConfig{Memory: memory}
}

// WithClusterMemoryGuard is WithMemoryGuard for the memory the cluster itself
// runs with, which is what the pod is killed against.
func WithClusterMemoryGuard(cluster *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
	return WithMemoryGuard(cluster, clusterPlan(cluster))
}
