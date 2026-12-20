package k8s

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/config"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

// ErrVolumeExpansionUnsupported refuses a disk resize the cluster's storage
// cannot take. CloudNativePG cannot shrink a volume back, so a resize is only
// started once every claim is known to be growable.
var ErrVolumeExpansionUnsupported = errors.New("the database's storage cannot be expanded")

// tierPlatformParameters are the Postgres settings a tier imposes. They are
// the platform's, written after the tenant's, so a new cluster and a change of
// tier render them the same way.
func tierPlatformParameters(tier config.TierConfig) map[string]interface{} {
	params := tierQueryGuard(tier)
	// An unparseable storage size fails the cluster's own storage spec anyway.
	if walCap, err := tier.SlotWALKeepSize(); err == nil {
		params["max_slot_wal_keep_size"] = walCap
	}
	if tier.ArchiveTimeout != "" {
		params[archiveTimeoutParameter] = tier.ArchiveTimeout
	}
	return params
}

// archiveTimeoutParameter is the Postgres setting that closes and ships a WAL
// segment that has writes. The operator defaults it to five minutes; it
// reloads without a restart.
const archiveTimeoutParameter = "archive_timeout"

// WithArchiveTimeout is a copy of the cluster with archive_timeout set to
// want, or removed when want is empty so the operator's own interval applies,
// and whether that differs from what the cluster has.
func WithArchiveTimeout(cluster *unstructured.Unstructured, want string) (*unstructured.Unstructured, bool) {
	changed := cluster.DeepCopy()
	spec, _, _ := unstructured.NestedMap(changed.Object, "spec")
	if spec == nil {
		spec = map[string]interface{}{}
	}
	params := postgresParameters(spec)
	current, present := params[archiveTimeoutParameter].(string)
	if current == want && (present || want == "") {
		return cluster, false
	}
	if want == "" {
		delete(params, archiveTimeoutParameter)
	} else {
		params[archiveTimeoutParameter] = want
	}
	setPostgresParameters(spec, params)
	_ = unstructured.SetNestedMap(changed.Object, spec, "spec")
	return changed, true
}

// WithPostgresParameter is a copy of the cluster with one Postgres setting,
// and whether that differs from what the cluster has.
func WithPostgresParameter(cluster *unstructured.Unstructured, name, value string) (*unstructured.Unstructured, bool) {
	changed := cluster.DeepCopy()
	spec, _, _ := unstructured.NestedMap(changed.Object, "spec")
	if spec == nil {
		spec = map[string]interface{}{}
	}
	params := postgresParameters(spec)
	if current, ok := params[name].(string); ok && current == value {
		return cluster, false
	}
	params[name] = value
	setPostgresParameters(spec, params)
	_ = unstructured.SetNestedMap(changed.Object, spec, "spec")
	return changed, true
}

// ClusterStorageSize is the volume size a CNPG Cluster asks for.
func ClusterStorageSize(cluster *unstructured.Unstructured) (resource.Quantity, error) {
	size, found, err := unstructured.NestedString(cluster.Object, "spec", "storage", "size")
	if err != nil || !found || size == "" {
		return resource.Quantity{}, fmt.Errorf("cluster %s names no storage size", cluster.GetName())
	}
	quantity, err := resource.ParseQuantity(size)
	if err != nil {
		return resource.Quantity{}, fmt.Errorf("cluster %s storage size %q: %w", cluster.GetName(), size, err)
	}
	return quantity, nil
}

// WithStorageSize is a copy of the cluster asking for a volume of size.
func WithStorageSize(cluster *unstructured.Unstructured, size string) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	_ = unstructured.SetNestedField(changed.Object, size, "spec", "storage", "size")
	return changed
}

// WithTier is a copy of the cluster sized, spread and guarded for tier, the
// way a new cluster of that tier is, on a disk of disk. Its storage class and
// tenant settings are kept. The caller has checked disk is within the tier.
func WithTier(cluster *unstructured.Unstructured, tier config.TierConfig, disk string) *unstructured.Unstructured {
	ready, _, _ := unstructured.NestedInt64(cluster.Object, statusField, statusReadyInstances)
	return WithTierReady(cluster, tier, disk, int(ready))
}

// WithTierReady is WithTier with the ready count the replication rule is derived
// from named by the caller: a plan change with per-database copies off passes the
// plan's own count, so it keeps the rule it always had.
func WithTierReady(cluster *unstructured.Unstructured, tier config.TierConfig, disk string, ready int) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	spec, _, _ := unstructured.NestedMap(changed.Object, "spec")
	if spec == nil {
		spec = map[string]interface{}{}
	}
	storageClass, _, _ := unstructured.NestedString(spec, "storage", "storageClass")
	applyTierSizing(spec, tier, storageClass, ready)
	holdRequiredRule(cluster, spec, tier.Instances)
	// A plan change rolls the pods anyway, so a cluster made before the fast
	// probes picks them up here at no extra restart.
	applyFastWakeProbes(spec)
	applyLivenessKillGrace(spec)
	_ = unstructured.SetNestedField(spec, disk, "storage", "size")
	params := postgresParameters(spec)
	raiseConnections(params, ClusterConnectionLimit(cluster), tier)
	// The plan owns the upload interval: one that names none gets the operator's, not the last plan's.
	delete(params, archiveTimeoutParameter)
	maps.Copy(params, tierPlatformParameters(tier))
	setPostgresParameters(spec, params)
	_ = unstructured.SetNestedMap(changed.Object, spec, "spec")
	guarded, _ := WithMemoryGuard(changed, tier)
	return guarded
}

// TenantParameters are the tenant-tunable settings the cluster carries.
func TenantParameters(cluster *unstructured.Unstructured) map[string]string {
	params, _, _ := unstructured.NestedMap(cluster.Object, "spec", "postgresql", "parameters")
	tenant := map[string]string{}
	defaults := platformDefaults(cluster)
	for name, value := range params {
		if slices.Contains(defaults, name) {
			continue
		}
		if text, ok := value.(string); ok && config.TenantTunableParameter(name) {
			tenant[name] = text
		}
	}
	return tenant
}

// WithTenantParameters is a copy of the cluster whose tenant-tunable settings
// are exactly params. Platform settings are untouched, and a name that is not
// the tenant's never reaches the cluster.
func WithTenantParameters(cluster *unstructured.Unstructured, params map[string]string) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	spec, _, _ := unstructured.NestedMap(changed.Object, "spec")
	if spec == nil {
		spec = map[string]interface{}{}
	}
	current := postgresParameters(spec)
	for name := range current {
		if config.TenantTunableParameter(name) {
			delete(current, name)
		}
	}
	for name, value := range params {
		if config.TenantTunableParameter(name) {
			current[name] = value
		}
	}
	setPostgresParameters(spec, current)
	_ = unstructured.SetNestedMap(changed.Object, spec, "spec")
	// Every setting of the tenant's list is now the tenant's, so none is the
	// platform's until the guard says so again.
	setPlatformDefaults(changed, nil)
	guarded, _ := WithMemoryGuard(changed, clusterPlan(changed))
	return guarded
}

func postgresParameters(spec map[string]interface{}) map[string]interface{} {
	params, _, _ := unstructured.NestedMap(spec, "postgresql", "parameters")
	if params == nil {
		params = map[string]interface{}{}
	}
	return params
}

func setPostgresParameters(spec map[string]interface{}, params map[string]interface{}) {
	_ = unstructured.SetNestedMap(spec, params, "postgresql", "parameters")
}

// ClusterVolumesExpandable returns nil only when the cluster has volumes and
// every one of them is on a storage class that allows expansion.
func (c *Client) ClusterVolumesExpandable(ctx context.Context, namespace, clusterName string) error {
	claims, err := c.clientset.CoreV1().PersistentVolumeClaims(namespace).List(ctx,
		metav1.ListOptions{LabelSelector: clusterVolumeSelector(clusterName)})
	if err != nil {
		return fmt.Errorf("list the database's volumes: %w", err)
	}
	if len(claims.Items) == 0 {
		return fmt.Errorf("%w: no volumes found for %s", ErrVolumeExpansionUnsupported, clusterName)
	}
	classes := map[string]bool{}
	for _, claim := range claims.Items {
		if claim.Spec.StorageClassName == nil || *claim.Spec.StorageClassName == "" {
			return fmt.Errorf("%w: volume %s has no storage class", ErrVolumeExpansionUnsupported, claim.Name)
		}
		classes[*claim.Spec.StorageClassName] = true
	}
	names := make([]string, 0, len(classes))
	for name := range classes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := c.storageClassExpandable(ctx, name); err != nil {
			return err
		}
	}
	return nil
}

// GrowClusterVolumes asks every volume claim of the cluster for size. A claim
// that already asks for that much or more is left alone (a volume cannot
// shrink); one deleted since the list (an instance being replaced) is skipped,
// since CloudNativePG makes its new claim from the Cluster's size. The first
// other error stops the loop so the caller does not go on to the Cluster.
func (c *Client) GrowClusterVolumes(ctx context.Context, namespace, clusterName, size string) error {
	want, err := resource.ParseQuantity(size)
	if err != nil {
		return fmt.Errorf("volume size %q: %w", size, err)
	}
	claims, err := c.clientset.CoreV1().PersistentVolumeClaims(namespace).List(ctx,
		metav1.ListOptions{LabelSelector: clusterVolumeSelector(clusterName)})
	if err != nil {
		return fmt.Errorf("list the database's volumes: %w", err)
	}
	if len(claims.Items) == 0 {
		return fmt.Errorf("%w: no volumes found for %s", ErrVolumeExpansionUnsupported, clusterName)
	}
	patch := []byte(fmt.Sprintf(`{"spec":{"resources":{"requests":{"storage":%q}}}}`, want.String()))
	for _, claim := range claims.Items {
		if have := claim.Spec.Resources.Requests[corev1.ResourceStorage]; have.Cmp(want) >= 0 {
			continue
		}
		_, err := c.clientset.CoreV1().PersistentVolumeClaims(namespace).Patch(ctx, claim.Name,
			types.MergePatchType, patch, metav1.PatchOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("grow volume %s to %s: %w", claim.Name, size, err)
		}
	}
	return nil
}

// clusterVolumeSelector matches a database cluster's claims: CNPG labels them
// with the cluster, MOCO with its instance name (the platform names a MySQL
// cluster <project>-mysql).
func clusterVolumeSelector(clusterName string) string {
	if strings.HasSuffix(clusterName, mysqlClusterSuffix) {
		return mocoCreatedByLabel + "=moco," + mocoInstanceLabel + "=" + clusterName
	}
	return "cnpg.io/cluster=" + clusterName
}

func (c *Client) storageClassExpandable(ctx context.Context, name string) error {
	class, err := c.clientset.StorageV1().StorageClasses().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("%w: storage class %q no longer exists", ErrVolumeExpansionUnsupported, name)
	}
	if err != nil {
		return fmt.Errorf("read storage class %q: %w", name, err)
	}
	if class.AllowVolumeExpansion == nil || !*class.AllowVolumeExpansion {
		return fmt.Errorf("%w: storage class %q does not allow volume expansion", ErrVolumeExpansionUnsupported, name)
	}
	return nil
}

// ValidateTierSizing refuses a tier that does not say how large a cluster is
// or what it may use.
func ValidateTierSizing(tier config.TierConfig) error { return validateTierSizing(tier) }

// sizingFields are what WithTier changes apart from the disk.
var sizingFields = []string{"instances", "resources", "affinity", "primaryUpdateStrategy", "primaryUpdateMethod"}

// WithSizingOf is a copy of cluster with previous's instances, resources,
// spread, update policy, replication guarantee and Postgres settings, except that the
// cluster's own pgaudit settings stay. The disk is left as it is: a
// volume that grew cannot be asked to shrink.
func WithSizingOf(cluster, previous *unstructured.Unstructured) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	for _, field := range sizingFields {
		value, found, _ := unstructured.NestedFieldCopy(previous.Object, "spec", field)
		if found {
			_ = unstructured.SetNestedField(changed.Object, value, "spec", field)
		} else {
			unstructured.RemoveNestedField(changed.Object, "spec", field)
		}
	}
	params, _, _ := unstructured.NestedMap(previous.Object, "spec", "postgresql", "parameters")
	if params == nil {
		params = map[string]interface{}{}
	}
	// Audit outlives a rollback: the extension is in the database, and without the
	// preload every DDL statement would fail on its event trigger.
	current, _, _ := unstructured.NestedMap(cluster.Object, "spec", "postgresql", "parameters")
	for name := range auditParameters(params) {
		delete(params, name)
	}
	maps.Copy(params, auditParameters(current))
	_ = unstructured.SetNestedMap(changed.Object, params, "spec", "postgresql", "parameters")
	restored, _, _ := unstructured.NestedInt64(previous.Object, "spec", "instances")
	ready, _, _ := unstructured.NestedInt64(cluster.Object, statusField, statusReadyInstances)
	spec, _, _ := unstructured.NestedMap(changed.Object, "spec")
	// The rule is derived for the restored count and the copies ready now: copying
	// a "required" back onto a cluster whose copies are not there yet would stall its writes.
	applyReplicationGuarantee(spec, int(restored), int(ready))
	holdRequiredRule(cluster, spec, int(restored))
	_ = unstructured.SetNestedMap(changed.Object, spec, "spec")
	return changed
}

// WithCopies is a copy of the cluster running that many instances and nothing
// else changed: the spread, the update method and the replication rule move
// with the count, the rule derived from how many instances are ready now, so a
// standby still copying its data is not waited for (EXC-952).
func WithCopies(cluster *unstructured.Unstructured, copies int) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	spec, _, _ := unstructured.NestedMap(changed.Object, "spec")
	if spec == nil {
		spec = map[string]interface{}{}
	}
	spec["instances"] = int64(copies)
	setOneInstancePerNode(spec)
	applyUpdatePolicy(spec, copies)
	ready, _, _ := unstructured.NestedInt64(cluster.Object, statusField, statusReadyInstances)
	applyReplicationGuarantee(spec, copies, int(ready))
	holdRequiredRule(cluster, spec, copies)
	_ = unstructured.SetNestedMap(changed.Object, spec, "spec")
	return changed
}

// statusReadyInstances is the cluster status field counting the instances that serve.
const (
	statusReadyInstances = "readyInstances"
	statusField          = "status"
)

// holdRequiredRule keeps a settled cluster's required rule through a rebuild of
// its spec: with the same copies as before, a standby that is down for a moment
// never lowers the guarantee (EXC-532). Only growing starts at preferred.
func holdRequiredRule(before *unstructured.Unstructured, spec map[string]interface{}, copies int) {
	was, _, _ := unstructured.NestedInt64(before.Object, "spec", "instances")
	sync, _, _ := unstructured.NestedMap(before.Object, "spec", "postgresql", synchronousField)
	if int(was) != copies || copies < 3 || sync[dataDurabilityField] != durabilityRequired {
		return
	}
	postgresql, _ := spec["postgresql"].(map[string]interface{})
	if postgresql == nil {
		return
	}
	postgresql[synchronousField] = synchronousRule(durabilityRequired)
}

// synchronousRule is the replication rule a cluster carries: one standby of any
// must confirm, as strictly as durability says.
func synchronousRule(durability string) map[string]interface{} {
	return map[string]interface{}{syncMethodField: "any", "number": int64(1), dataDurabilityField: durability}
}

// RaiseSynchronousRule is a copy of the cluster whose rule is raised from
// preferred to required once all three copies are ready, and whether it was.
// It never lowers a rule: only a growth starts at preferred.
func RaiseSynchronousRule(cluster *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
	copies, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "instances")
	ready, _, _ := unstructured.NestedInt64(cluster.Object, statusField, statusReadyInstances)
	// Status counts the instances the operator has settled on: right after a
	// resize it can still describe the old spec, and readiness then proves nothing.
	if settled, found, _ := unstructured.NestedInt64(cluster.Object, statusField, "instances"); found && settled != copies {
		return cluster, false
	}
	sync, found, _ := unstructured.NestedMap(cluster.Object, "spec", "postgresql", synchronousField)
	if !found || sync[dataDurabilityField] != durabilityPreferred || synchronousDurability(int(copies), int(ready)) != durabilityRequired {
		return cluster, false
	}
	raised := cluster.DeepCopy()
	sync[dataDurabilityField] = durabilityRequired
	_ = unstructured.SetNestedMap(raised.Object, sync, "spec", "postgresql", synchronousField)
	return raised, true
}

const (
	dataDurabilityField = "dataDurability"
	durabilityRequired  = "required"
	durabilityPreferred = "preferred"
	syncMethodField     = "method"
	synchronousField    = "synchronous"
)

// SpreadsFromTheFirstCopy is whether the cluster already carries the required
// one-copy-per-server rule, so growing it leaves the primary's pod alone. A cluster
// made before the rule was set at the first copy does not: its first growth adds the
// rule, and the operator replaces the primary once.
func SpreadsFromTheFirstCopy(cluster *unstructured.Unstructured) bool {
	affinity, _, _ := unstructured.NestedMap(cluster.Object, "spec", "affinity")
	return affinity["enablePodAntiAffinity"] == true && affinity["podAntiAffinityType"] == "required"
}
