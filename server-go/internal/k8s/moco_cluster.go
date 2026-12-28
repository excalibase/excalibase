package k8s

import (
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"strconv"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// MySQL projects run on the MOCO operator (ADR 0041): one MySQLCluster per
// project, named <project>-mysql; MOCO names its pods moco-<cluster>-<n> and
// its Services moco-<cluster>-primary / -replica.
var (
	MOCOClusterGVR = schema.GroupVersionResource{Group: "moco.cybozu.com", Version: "v1beta2", Resource: "mysqlclusters"}
	// ConfigMapGVR and CronJobGVR are read and written through the dynamic
	// client like the operator's own objects.
	ConfigMapGVR = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	CronJobGVR   = schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"}
)

const (
	mocoAPIVersion     = "moco.cybozu.com/v1beta2"
	mysqlClusterSuffix = "-mysql"
	mysqlDataClaim     = "mysql-data"
	// smallPlanMemory is the request below which a plan runs MySQL lean:
	// a 128MiB buffer pool, a small log buffer and table cache, and no
	// slow-log sidecar (ADR 0041 decision 4).
	smallPlanMemory    = "2Gi"
	smallBufferPool    = "134217728"
	smallLogBuffer     = "16777216"
	smallTableCache    = "1000"
	minTempTableMemory = 32 << 20
	// mocoPoolPercent is MOCO's share of memory for the buffer pool.
	mocoPoolPercent = 70
	// mysqlMaxConnections replaces MOCO's 100000 with what a tenant gets on
	// Postgres by default.
	mysqlMaxConnections = "100"
	// The logs MySQL writes for itself sit on the customer's disk (EXC-1244). MOCO keeps 1.6GiB of redo, so a
	// small disk gets less. Binary logs are removed by the platform once uploaded (EXC-1260), in files small
	// enough for a small disk.
	smallDisk      = "10Gi"
	smallDiskRedo  = "268435456"
	mysqlMaxBinlog = "134217728"
	// mocoClusteringStopped is MOCO's switch for its cluster manager.
	mocoClusteringStopped = "moco.cybozu.com/clustering-stopped"
)

// ErrMySQLScaleDown refuses fewer instances: MOCO cannot remove replicas, and
// a Standard → Free move is a restore into a new Free project (ADR 0041).
var ErrMySQLScaleDown = errors.New("a MySQL project cannot run fewer instances; restore it into a new project on the smaller plan instead")

// copiesScaleDown is ErrMySQLScaleDown for a copies change, where a restore is
// no way out (it keeps the copies): the way that works is a new database.
type copiesScaleDown struct{}

func (copiesScaleDown) Error() string {
	return "MOCO cannot remove copies from a running MySQL database, so it keeps the copies it has; to run one copy, create a new database with one copy and copy the data across"
}

func (copiesScaleDown) Is(target error) bool { return target == ErrMySQLScaleDown }

// MySQLClusterOpts is what a project's MySQLCluster is built from.
type MySQLClusterOpts struct {
	ProjectID    string
	Namespace    string
	Tier         config.TierConfig
	StorageClass string
	// Image is the catalogue's digest-pinned image (config.MySQLImage).
	Image string
	// PublicNames are the public endpoint names the server certificate also
	// carries; empty where the platform offers no public endpoints.
	PublicNames []string
	// KeepServerExpiry is a cluster made before disk room: nothing purges it, so
	// MySQL goes on expiring its own binary logs.
	KeepServerExpiry bool
	// ShutForRestore creates the cluster closed to customers until a restore admits them (WithRestoreShut).
	ShutForRestore bool
}

// MySQLClusterName is the project's MySQLCluster.
func MySQLClusterName(names domain.InfraNames) string { return names.MySQLCluster() }

// MySQLConfigName is the ConfigMap of mysqld settings the cluster reads.
func MySQLConfigName(names domain.InfraNames) string {
	return names.MySQLCluster() + mysqlSettingsSuffix
}

const (
	mysqlSettingsSuffix = "-mycnf"
	mocoSettingsField   = "mysqlConfigMapName"
)

// MySQLPodName is instance n of the project's cluster.
func MySQLPodName(names domain.InfraNames, n int64) string {
	return fmt.Sprintf("moco-%s-%d", names.MySQLCluster(), n)
}

// MySQLDataClaimPrefix starts the name of every data volume of the
// project's cluster: <claim>-moco-<cluster>-<n>, the StatefulSet's naming.
func MySQLDataClaimPrefix(names domain.InfraNames) string {
	return mysqlDataClaim + "-moco-" + names.MySQLCluster() + "-"
}

// MySQLPodSelector matches every instance of the project's cluster.
func MySQLPodSelector(names domain.InfraNames) string {
	return "app.kubernetes.io/name=mysql,app.kubernetes.io/created-by=moco,app.kubernetes.io/instance=" + names.MySQLCluster()
}

// MySQLPrimaryHost is the read-write Service MOCO points at the primary.
func MySQLPrimaryHost(names domain.InfraNames, namespace string) string {
	return fmt.Sprintf("%s.%s.svc.cluster.local", names.MySQLPrimaryService(), namespace)
}

// MySQLReplicaHost is the read-only Service over the replicas.
func MySQLReplicaHost(names domain.InfraNames, namespace string) string {
	return fmt.Sprintf("moco-%s-replica.%s.svc.cluster.local", names.MySQLCluster(), namespace)
}

func validateMySQLOpts(opts MySQLClusterOpts) error {
	if err := validateTierSizing(opts.Tier); err != nil {
		return err
	}
	if opts.Tier.Instances%2 == 0 {
		return fmt.Errorf("MOCO runs 1, 3 or 5 instances; the plan asks for %d", opts.Tier.Instances)
	}
	if opts.ProjectID == "" || opts.Namespace == "" || opts.Image == "" {
		return errors.New("a MySQL cluster needs its project, namespace and image")
	}
	return nil
}

// BuildMySQLCluster renders the project's MySQLCluster for its plan.
func BuildMySQLCluster(opts MySQLClusterOpts) (*unstructured.Unstructured, error) {
	if err := validateMySQLOpts(opts); err != nil {
		return nil, err
	}
	name := MySQLClusterName(domain.NewInfraNames(opts.ProjectID))
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": mocoAPIVersion,
		"kind":       "MySQLCluster",
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": opts.Namespace,
			"labels":    map[string]interface{}{"excalibase.io/project": opts.ProjectID},
		},
		"spec": map[string]interface{}{
			mocoSettingsField: MySQLConfigName(domain.NewInfraNames(opts.ProjectID)),
			"podTemplate": map[string]interface{}{
				"spec": map[string]interface{}{
					"containers": []interface{}{map[string]interface{}{"name": "mysqld", "image": opts.Image}},
				},
			},
		},
	}}
	podSpec := cluster.Object["spec"].(map[string]interface{})["podTemplate"].(map[string]interface{})["spec"].(map[string]interface{})
	mysqld, err := mysqldOf(podSpec)
	if err != nil {
		return nil, err
	}
	mountMySQLTLS(podSpec, mysqld, opts.ProjectID)
	// A new database's volume has room above the plan's disk (EXC-1260).
	volumeForPlanDisk(cluster, opts.Tier.StorageSize)
	sized, err := applyMySQLPlan(cluster, opts.Tier, opts.Tier.StorageSize, opts.StorageClass)
	if err != nil {
		return nil, err
	}
	if opts.ShutForRestore {
		return WithRestoreShut(sized), nil
	}
	return sized, nil
}

// applyMySQLPlan sets the instance count, resources, disk and sidecars of a
// copy of the cluster.
func applyMySQLPlan(cluster *unstructured.Unstructured, plan config.TierConfig, disk, storageClass string) (*unstructured.Unstructured, error) {
	plan, err := config.MySQLPlan(plan)
	if err != nil {
		return nil, err
	}
	out := cluster.DeepCopy()
	spec := out.Object["spec"].(map[string]interface{})
	small, err := smallMySQLPlan(plan)
	if err != nil {
		return nil, err
	}
	spec["replicas"] = int64(plan.Instances)
	spec["disableSlowQueryLogContainer"] = small
	podSpec := spec["podTemplate"].(map[string]interface{})["spec"].(map[string]interface{})
	mysqld, err := mysqldOf(podSpec)
	if err != nil {
		return nil, err
	}
	mysqld["resources"] = map[string]interface{}{"requests": tierBounds(plan), "limits": tierBounds(plan)}
	if plan.Instances > 1 {
		podSpec["affinity"] = mysqlOneInstancePerNode(out.GetName())
	} else {
		delete(podSpec, "affinity")
	}
	if storageClass == "" {
		storageClass, _ = mysqlStorageClass(out)
	}
	if HasDiskRoom(out) {
		disk = volumeForPlanDisk(out, disk)
	}
	claimSpec := map[string]interface{}{
		"accessModes": []interface{}{"ReadWriteOnce"},
		"resources":   map[string]interface{}{"requests": map[string]interface{}{"storage": disk}},
	}
	if storageClass != "" {
		claimSpec["storageClassName"] = storageClass
	}
	spec["volumeClaimTemplates"] = []interface{}{map[string]interface{}{
		"metadata": map[string]interface{}{"name": mysqlDataClaim},
		"spec":     claimSpec,
	}}
	return out, nil
}

func mysqldOf(podSpec map[string]interface{}) (map[string]interface{}, error) {
	containers, _ := podSpec["containers"].([]interface{})
	for _, raw := range containers {
		if container, ok := raw.(map[string]interface{}); ok && container["name"] == "mysqld" {
			return container, nil
		}
	}
	return nil, errors.New("the MySQL cluster has no mysqld container")
}

func mysqlStorageClass(cluster *unstructured.Unstructured) (string, bool) {
	claims, _, _ := unstructured.NestedSlice(cluster.Object, "spec", "volumeClaimTemplates")
	for _, raw := range claims {
		claim, _ := raw.(map[string]interface{})
		if name, _, _ := unstructured.NestedString(claim, "metadata", "name"); name == mysqlDataClaim {
			class, found, _ := unstructured.NestedString(claim, "spec", "storageClassName")
			return class, found
		}
	}
	return "", false
}

// mysqlOneInstancePerNode keeps a node loss to one instance, like Postgres.
func mysqlOneInstancePerNode(clusterName string) map[string]interface{} {
	return map[string]interface{}{
		"podAntiAffinity": map[string]interface{}{
			"requiredDuringSchedulingIgnoredDuringExecution": []interface{}{map[string]interface{}{
				"topologyKey": "kubernetes.io/hostname",
				"labelSelector": map[string]interface{}{"matchLabels": map[string]interface{}{
					"app.kubernetes.io/name":     "mysql",
					"app.kubernetes.io/instance": clusterName,
				}},
			}},
		},
	}
}

func smallMySQLPlan(plan config.TierConfig) (bool, error) {
	memory, err := resource.ParseQuantity(plan.Memory)
	if err != nil {
		return false, fmt.Errorf("plan memory %q: %w", plan.Memory, err)
	}
	return memory.Cmp(resource.MustParse(smallPlanMemory)) < 0, nil
}

// MySQLPlanPool is the buffer pool, in bytes, a server with memory runs: the small one under 2 GiB, and MOCO's
// 70% of the memory from there.
func MySQLPlanPool(memory resource.Quantity) (int64, error) {
	if memory.Cmp(resource.MustParse(smallPlanMemory)) < 0 {
		return strconv.ParseInt(smallBufferPool, 10, 64)
	}
	return memory.Value() * mocoPoolPercent / 100, nil
}

// MySQLSettings are the mysqld settings a plan gets: the connection cap, the
// plan's statement budget as a limit on each login (init_connect), and the small buffer pool on
// a small plan. Kubernetes and a single host apply the same ones.
func MySQLSettings(tier config.TierConfig) (map[string]string, error) {
	plan, err := config.MySQLPlan(tier)
	if err != nil {
		return nil, err
	}
	// Binary logging is on and the customer's admin has no SUPER, so triggers
	// and stored functions need this (error 1419). Each project has its own server.
	settings := map[string]string{"max_connections": mysqlMaxConnections, "log_bin_trust_function_creators": "1"}
	if disk, err := resource.ParseQuantity(plan.StorageSize); err == nil && disk.Cmp(resource.MustParse(smallDisk)) <= 0 {
		settings["innodb_redo_log_capacity"] = smallDiskRedo
	}
	small, err := smallMySQLPlan(plan)
	if err != nil {
		return nil, err
	}
	if small {
		settings["innodb_buffer_pool_size"] = smallBufferPool
		settings["innodb_log_buffer_size"] = smallLogBuffer
		settings["table_open_cache"] = smallTableCache
	}
	memory, err := resource.ParseQuantity(plan.Memory)
	if err != nil {
		return nil, fmt.Errorf("plan memory %q: %w", plan.Memory, err)
	}
	// In-memory temp tables default to 1GiB and would OOM a small instance.
	settings["temptable_max_ram"] = strconv.FormatInt(max(memory.Value()/16, minTempTableMemory), 10)
	if plan.StatementTimeout != "" {
		timeout, err := time.ParseDuration(plan.StatementTimeout)
		if err != nil {
			return nil, fmt.Errorf("plan statement timeout %q: %w", plan.StatementTimeout, err)
		}
		settings["init_connect"] = MySQLStatementBudget(timeout.Milliseconds())
	}
	return settings, nil
}

// BuildMySQLConfig renders the plan's mysqld settings as the ConfigMap the
// cluster reads.
func BuildMySQLConfig(opts MySQLClusterOpts) (*unstructured.Unstructured, error) {
	settings, err := MySQLSettings(opts.Tier)
	if err != nil {
		return nil, err
	}
	if !opts.KeepServerExpiry {
		settings["binlog_expire_logs_seconds"], settings["max_binlog_size"] = "0", mysqlMaxBinlog
	}
	data := make(map[string]interface{}, len(settings)+2)
	for key, value := range settings {
		data[key] = value
	}
	for key, value := range mysqlTLSSettings() {
		data[key] = value
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]interface{}{
			"name":      MySQLConfigName(domain.NewInfraNames(opts.ProjectID)),
			"namespace": opts.Namespace,
			"labels":    map[string]interface{}{"excalibase.io/project": opts.ProjectID},
		},
		"data": data,
	}}, nil
}

// MySQLClusterStorageBytes is what the cluster's volumes reserve: instances
// times its disk.
func MySQLClusterStorageBytes(cluster *unstructured.Unstructured) (int64, error) {
	size, err := MySQLClusterDisk(cluster)
	if err != nil {
		return 0, err
	}
	replicas, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "replicas")
	if replicas < 1 {
		replicas = 1
	}
	return replicas * size.Value(), nil
}

// MySQLClusterDisk is the disk each instance asks for.
func MySQLClusterDisk(cluster *unstructured.Unstructured) (resource.Quantity, error) {
	claims, _, _ := unstructured.NestedSlice(cluster.Object, "spec", "volumeClaimTemplates")
	for _, raw := range claims {
		claim, _ := raw.(map[string]interface{})
		if name, _, _ := unstructured.NestedString(claim, "metadata", "name"); name != mysqlDataClaim {
			continue
		}
		size, _, _ := unstructured.NestedString(claim, "spec", "resources", "requests", "storage")
		quantity, err := resource.ParseQuantity(size)
		if err != nil {
			return resource.Quantity{}, fmt.Errorf("cluster %s asks for an unreadable disk %q", cluster.GetName(), size)
		}
		return quantity, nil
	}
	return resource.Quantity{}, fmt.Errorf("cluster %s has no %s claim", cluster.GetName(), mysqlDataClaim)
}

// MySQLPlanDisk is the part of each volume that is the plan's disk.
func MySQLPlanDisk(cluster *unstructured.Unstructured) (resource.Quantity, error) {
	size, err := MySQLClusterDisk(cluster)
	if err != nil {
		return resource.Quantity{}, err
	}
	size.Sub(diskRoomOf(cluster))
	return resource.ParseQuantity(size.String())
}

// WithMySQLTier is a copy of the cluster on another plan. Fewer instances
// are refused.
func WithMySQLTier(cluster *unstructured.Unstructured, plan config.TierConfig, disk string) (*unstructured.Unstructured, error) {
	if err := validateTierSizing(plan); err != nil {
		return nil, err
	}
	current, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "replicas")
	if int64(plan.Instances) < current {
		return nil, ErrMySQLScaleDown
	}
	if plan.Instances%2 == 0 {
		return nil, fmt.Errorf("MOCO runs 1, 3 or 5 instances; the plan asks for %d", plan.Instances)
	}
	return applyMySQLPlan(cluster, plan, disk, "")
}

// WithMySQLDisk is a copy of the cluster on that plan disk and nothing else changed; one made with room
// gets the new disk's room on top. MOCO grows the volumes while the instances run.
func WithMySQLDisk(cluster *unstructured.Unstructured, disk string) (*unstructured.Unstructured, error) {
	out := cluster.DeepCopy()
	if HasDiskRoom(out) {
		disk = volumeForPlanDisk(out, disk)
	}
	claims, _, _ := unstructured.NestedSlice(out.Object, "spec", "volumeClaimTemplates")
	for _, raw := range claims {
		claim, _ := raw.(map[string]interface{})
		if name, _, _ := unstructured.NestedString(claim, "metadata", "name"); name != mysqlDataClaim {
			continue
		}
		if err := unstructured.SetNestedField(claim, disk, "spec", "resources", "requests", "storage"); err != nil {
			return nil, err
		}
		if err := unstructured.SetNestedSlice(out.Object, claims, "spec", "volumeClaimTemplates"); err != nil {
			return nil, err
		}
		return out, nil
	}
	return nil, fmt.Errorf("cluster %s has no %s claim", cluster.GetName(), mysqlDataClaim)
}

// WithMySQLImage is a copy of the cluster running another image.
func WithMySQLImage(cluster *unstructured.Unstructured, image string) (*unstructured.Unstructured, error) {
	out := cluster.DeepCopy()
	podSpec, _, _ := unstructured.NestedMap(out.Object, "spec", "podTemplate", "spec")
	mysqld, err := mysqldOf(podSpec)
	if err != nil {
		return nil, err
	}
	mysqld["image"] = image
	if err := unstructured.SetNestedMap(out.Object, podSpec, "spec", "podTemplate", "spec"); err != nil {
		return nil, err
	}
	return out, nil
}

// MySQLClusterImage is the image the cluster's mysqld runs.
func MySQLClusterImage(cluster *unstructured.Unstructured) string {
	podSpec, _, _ := unstructured.NestedMap(cluster.Object, "spec", "podTemplate", "spec")
	mysqld, err := mysqldOf(podSpec)
	if err != nil {
		return ""
	}
	image, _ := mysqld["image"].(string)
	return image
}

// WithMySQLOffline is a copy of the cluster with its instances stopped
// (true) or started (false); the volumes stay.
func WithMySQLOffline(cluster *unstructured.Unstructured, offline bool) *unstructured.Unstructured {
	out := cluster.DeepCopy()
	_ = unstructured.SetNestedField(out.Object, offline, "spec", "offline")
	// MOCO 0.34-0.37 panics clustering an offline cluster (cybozu-go/moco#946),
	// so clustering stops with the pause and resumes with the database.
	annotations := out.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	if offline {
		annotations[mocoClusteringStopped] = "true"
	} else if !ShutForRestore(cluster) {
		delete(annotations, mocoClusteringStopped)
	}
	out.SetAnnotations(annotations)
	if !offline {
		restartCopiesClock(out)
	}
	return out
}

func mysqlCondition(cluster *unstructured.Unstructured, kind string) bool {
	conditions, _, _ := unstructured.NestedSlice(cluster.Object, "status", "conditions")
	for _, raw := range conditions {
		condition, ok := raw.(map[string]interface{})
		if ok && condition["type"] == kind {
			return condition["status"] == "True"
		}
	}
	return false
}

// MySQLClusterAvailable is MOCO reporting a writable primary.
func MySQLClusterAvailable(cluster *unstructured.Unstructured) bool {
	return mysqlCondition(cluster, "Available")
}

// MySQLClusterRolledOut is MOCO reporting every instance on the current pod
// template; it rolls a change one partition at a time.
func MySQLClusterRolledOut(cluster *unstructured.Unstructured) bool {
	return mysqlCondition(cluster, "StatefulSetReady")
}

// MySQLClusterHealthy is MOCO reporting every instance in sync.
func MySQLClusterHealthy(cluster *unstructured.Unstructured) bool {
	return mysqlCondition(cluster, "Healthy")
}

// MySQLPrimaryPod is the pod MOCO reports as the current primary.
func MySQLPrimaryPod(cluster *unstructured.Unstructured) string {
	index, _, _ := unstructured.NestedInt64(cluster.Object, "status", "currentPrimaryIndex")
	return fmt.Sprintf("moco-%s-%d", cluster.GetName(), index)
}

// MySQLPrimaryPodStrict is MySQLPrimaryPod for a caller that must not guess: a cluster that reports no primary index
// (no status yet, or MOCO not reconciled) is an error, not pod 0, which may be a replica.
func MySQLPrimaryPodStrict(cluster *unstructured.Unstructured) (string, error) {
	index, found, err := unstructured.NestedInt64(cluster.Object, "status", "currentPrimaryIndex")
	if err != nil || !found {
		return "", fmt.Errorf("MySQL cluster %s reports no primary", cluster.GetName())
	}
	return fmt.Sprintf("moco-%s-%d", cluster.GetName(), index), nil
}

// MySQLClusterResources is the CPU and memory each mysqld is limited to.
func MySQLClusterResources(cluster *unstructured.Unstructured) (cpu, memory string) {
	podSpec, _, _ := unstructured.NestedMap(cluster.Object, "spec", "podTemplate", "spec")
	mysqld, err := mysqldOf(podSpec)
	if err != nil {
		return "", ""
	}
	limits, _, _ := unstructured.NestedStringMap(mysqld, "resources", "limits")
	return limits["cpu"], limits["memory"]
}

// WithMySQLCopies is a copy of the cluster running that many instances and
// nothing else changed: the replicas and the one-per-node spread. MOCO elects by
// a majority, so the count is odd, and it cannot remove replicas (EXC-953).
func WithMySQLCopies(cluster *unstructured.Unstructured, copies int) (*unstructured.Unstructured, error) {
	current, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "replicas")
	if int64(copies) < current {
		return nil, copiesScaleDown{}
	}
	if copies < 1 || copies%2 == 0 {
		return nil, fmt.Errorf("MOCO runs 1, 3 or 5 instances; %d was asked for", copies)
	}
	out := cluster.DeepCopy()
	podSpec, _, _ := unstructured.NestedMap(out.Object, "spec", "podTemplate", "spec")
	if podSpec == nil {
		return nil, fmt.Errorf("cluster %s has no pod template", cluster.GetName())
	}
	if copies > 1 {
		podSpec["affinity"] = mysqlOneInstancePerNode(out.GetName())
	} else {
		delete(podSpec, "affinity")
	}
	if err := unstructured.SetNestedMap(out.Object, podSpec, "spec", "podTemplate", "spec"); err != nil {
		return nil, err
	}
	if err := unstructured.SetNestedField(out.Object, int64(copies), "spec", "replicas"); err != nil {
		return nil, err
	}
	return out, nil
}
