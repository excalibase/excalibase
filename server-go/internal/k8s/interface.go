package k8s

import (
	"context"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"io"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// KubeClient abstracts Kubernetes operations for testability.
type KubeClient interface {
	// CreateProjectNamespace creates a tenant namespace with its org labels,
	// default-deny ingress policy and quota; there is no unfenced variant.
	CreateProjectNamespace(ctx context.Context, name, orgID string) error
	// CreateDatabaseNamespace is CreateProjectNamespace for one database of a
	// project container: labelled with the container, and open on the database
	// ports to that container's app pods only.
	CreateDatabaseNamespace(ctx context.Context, name, orgID, containerID string) error
	// CreateContainerNamespace is CreateProjectNamespace for the apps namespace
	// of a project container: labelled with the container at creation.
	CreateContainerNamespace(ctx context.Context, name, orgID, containerID string) error
	// LabelContainerNamespace adds the container label to a project namespace made without it, once;
	// ErrNamespaceMissing when there is no such namespace.
	LabelContainerNamespace(ctx context.Context, name, orgID, containerID string) error
	DeleteNamespace(ctx context.Context, name string) error
	// NamespaceExists reports whether the namespace object is still present.
	// A namespace stuck in Terminating still exists, so a teardown that
	// polls this waits for the operator finalizers to finish.
	NamespaceExists(ctx context.Context, name string) (bool, error)
	// NamespaceDeleting reports whether the namespace is gone or terminating:
	// its contents, and provisioning's role binding in it, are being removed.
	NamespaceDeleting(ctx context.Context, name string) (bool, error)
	// ListPVCs returns the names of the PersistentVolumeClaims in a
	// namespace. Teardown waits for these: a claim outliving its pods still
	// holds the volume, and a Terminating pod still holds its CPU request,
	// which is what cluster capacity admission plans against.
	ListPVCs(ctx context.Context, namespace string) ([]string, error)
	// DiskGrowthFailed reports whether any claim the selector matches carries a
	// failed volume expansion.
	DiskGrowthFailed(ctx context.Context, namespace, selector string) (bool, error)
	ApplyCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error
	GetCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error)
	// UpdateCRD replaces an existing resource. Use it for objects fetched
	// via GetCRD (they carry a resourceVersion, which Create rejects).
	UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error
	DeleteCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) error
	// DeleteCRDUnchanged deletes read only as it was read: a write since then answers with a conflict (EXC-1395).
	DeleteCRDUnchanged(ctx context.Context, gvr schema.GroupVersionResource, namespace string, read *unstructured.Unstructured) error
	// DeleteJobWithPods deletes a Job and what it owns; one already gone is not an error.
	DeleteJobWithPods(ctx context.Context, namespace, name string) error
	// DeletePod deletes one pod and, with it, the ephemeral volumes it owns;
	// one already gone is not an error.
	DeletePod(ctx context.Context, namespace, name string) error
	// CRDExists reports whether the named resource is still present. Used to
	// confirm a database Cluster is really gone before its namespace is
	// deleted — a namespace removed under a live Cluster wedges the
	// operator's finalizers.
	CRDExists(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (bool, error)
	// ClusterVolumesExpandable returns nil only when the named CNPG cluster
	// has volumes and every one sits on a storage class allowing expansion;
	// otherwise an error wrapping ErrVolumeExpansionUnsupported, or the
	// lookup's own error.
	ClusterVolumesExpandable(ctx context.Context, namespace, clusterName string) error
	// GrowClusterVolumes asks for size on every claim of the cluster that asks for less.
	GrowClusterVolumes(ctx context.Context, namespace, clusterName, size string) error
	GetPods(ctx context.Context, namespace, labelSelector string) ([]corev1.Pod, error)
	IsPodReady(ctx context.Context, namespace, name string) (bool, error)
	// PodLogTail is the last lines of one container's log.
	PodLogTail(ctx context.Context, namespace, pod, container string, lines int64) (string, error)
	// PodLogSince is the last lines of one container's log written within
	// the window, so a search never returns a line older than it asked for.
	PodLogSince(ctx context.Context, namespace, pod, container string, lines int64, window time.Duration) (string, error)
	GetSecret(ctx context.Context, namespace, name string) (map[string][]byte, error)
	CreateSecret(ctx context.Context, namespace, name string, data map[string][]byte) error
	// DeleteSecret removes a Secret; one that is already gone is not an error.
	DeleteSecret(ctx context.Context, namespace, name string) error
	// UpdateSecret replaces an existing Secret's data; a missing Secret is an error.
	UpdateSecret(ctx context.Context, namespace, name string, data map[string][]byte) error
	// UpdateReloadedSecret is UpdateSecret for a Secret a database cluster reads: in the same write it asks
	// CloudNativePG to carry the change into the running pods.
	UpdateReloadedSecret(ctx context.Context, namespace, name string, data map[string][]byte) error
	ExecInPod(ctx context.Context, namespace, pod, container string, cmd []string) (string, error)
	// ExecInPodStdin runs a command inside a pod with stdin attached and
	// returns stdout. Every element of cmd becomes a query parameter on the
	// exec request URL and is recorded in the API server's audit log, so any
	// input carrying a secret — a password in a SQL statement, for one — must
	// travel through stdin instead of argv.
	ExecInPodStdin(ctx context.Context, namespace, pod, container string, cmd []string, stdin string) (string, error)
	// StreamExecInPod runs a command inside a pod and streams its stdout
	// into stdout as it is produced, so a large output never sits in memory.
	// stdin is attached only when not nil.
	StreamExecInPod(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error
	GetPodMetrics(ctx context.Context, namespace string) ([]PodResourceMetrics, error)
	ListNamespaces(ctx context.Context, prefix string) ([]string, error)
	ListCRDs(ctx context.Context, gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, error)
	GetDeployment(ctx context.Context, namespace, name string) (bool, error)
	// InstallHelmChart installs a release that does not exist yet; ErrReleaseInUse otherwise.
	InstallHelmChart(ctx context.Context, namespace, releaseName, chartPath string, values map[string]interface{}) error
	// ApplyHelmChart installs the release, or upgrades it when it exists, and
	// replaces one stuck mid-operation. Use it for a release redeployed in place.
	ApplyHelmChart(ctx context.Context, namespace, releaseName, chartPath string, values map[string]interface{}) error
	UninstallHelmChart(ctx context.Context, namespace, releaseName string) error

	// EnsureDenoRuntime idempotently creates the per-project Deno runtime
	// (Deployment + Service) in the given namespace. No-op if already present.
	// The runtime is reachable at http://deno-runtime.{namespace}.svc.cluster.local:8000
	// once DenoRuntimeRollout reports it ready.
	EnsureDenoRuntime(ctx context.Context, namespace string, spec DenoRuntimeSpec) error
	// ApplyFunctionRuntimeCap sets, or with 0 clears, a live runtime's egress cap in place and says whether it
	// changed; a project with no runtime is left alone (EXC-899).
	ApplyFunctionRuntimeCap(ctx context.Context, namespace string, bitsPerSecond int64) (bool, error)
	// DenoRuntimeRollout reports whether that runtime has finished rolling
	// out its current spec: a changed allowlist replaces the pod (EXC-569).
	DenoRuntimeRollout(ctx context.Context, namespace string) (DenoRolloutState, error)
	// DenoRuntimeServable reports whether the pods taking calls already have everything of spec that must
	// be in force, so a call need not wait for a rollout (EXC-1290).
	DenoRuntimeServable(ctx context.Context, namespace string, spec DenoRuntimeSpec) (bool, error)

	// EnsurePublicDBService creates (or re-renders onto the held port) the
	// project's public database endpoint: one LoadBalancer Service carrying
	// MetalLB's shared-IP annotation, so every exposed project sits behind
	// one address at a port of its own (EXC-410).
	EnsurePublicDBService(ctx context.Context, namespace string, spec PublicDBServiceSpec) error
	// PublicDBServiceExists reports whether that Service is present. A
	// project with none refuses connections rather than pointing at
	// nothing, which is what a paused or deleting project must do.
	PublicDBServiceExists(ctx context.Context, namespace, name string) (bool, error)
	// PublicDBServiceSourceRanges reads back the addresses it admits (EXC-665).
	PublicDBServiceSourceRanges(ctx context.Context, namespace, name string) ([]string, error)
	// PublicDBServiceAddress reads back the address MetalLB assigned to that
	// Service, empty while none is (EXC-921).
	PublicDBServiceAddress(ctx context.Context, namespace, name string) (string, error)
	// PublicDBServiceSourceDeny reads back whether those ranges are a deny list (EXC-923).
	PublicDBServiceSourceDeny(ctx context.Context, namespace, name string) (bool, error)
	// DeletePublicDBService removes the Service so the port stops
	// answering. Deleting an absent one succeeds.
	DeletePublicDBService(ctx context.Context, namespace, name string) error
	// DocumentDBGatewayReady reports whether a DocumentDB project's gateway
	// container is serving (EXC-409). Asked about the container, not the
	// pod: there is a window in which Postgres answers and the gateway does
	// not, and a Mongo endpoint reported up in that window refuses
	// connections.
	DocumentDBGatewayReady(ctx context.Context, namespace, pod string) (bool, error)
	// ForceDeleteClusterPods removes a cluster's instance pods with no grace period.
	ForceDeleteClusterPods(ctx context.Context, namespace, cluster string) error
	// DocumentDBGatewayAddress is the pod IP of the primary whose gateway is
	// serving; ErrDocumentDBGatewayNotReady when there is none.
	DocumentDBGatewayAddress(ctx context.Context, namespace, readWriteService string) (string, error)
	// EnsureDocumentDBService exposes a DocumentDB project's gateway port
	// inside the cluster, on whichever pod is primary.
	EnsureDocumentDBService(ctx context.Context, namespace, projectID string) error
	// EnsurePublicDBIngressPolicy lets traffic from outside the cluster reach
	// the project's database on the given ports while its endpoint is public.
	EnsurePublicDBIngressPolicy(ctx context.Context, namespace, projectID string, selector map[string]string, ports []int) error
	DeletePublicDBIngressPolicy(ctx context.Context, namespace, projectID string) error

	// GetClusterCapacity returns aggregate Allocatable + already-Requested
	// CPU/memory across all schedulable nodes. Used by capacity-aware
	// provisioning to refuse projects that wouldn't fit.
	GetClusterCapacity(ctx context.Context) (ClusterCapacity, error)

	// EnsureReplicaStreamingAccess sets a source database up for one read replica: the replication login, its
	// pg_hba line and Secret, and a policy admitting the replica's namespace (EXC-956). It can be called again.
	EnsureReplicaStreamingAccess(ctx context.Context, spec ReplicaStreamingSpec) error
	// RemoveReplicaStreamingAccess undoes it; what is gone already is not an error.
	RemoveReplicaStreamingAccess(ctx context.Context, spec ReplicaStreamingSpec) error

	ApplyAppWorkload(ctx context.Context, namespace string, workload *AppWorkload) error
	WaitForAppRollout(ctx context.Context, namespace, name, deployID string, timeout time.Duration) error
	AppAvailableReplicas(ctx context.Context, namespace, name string) (int32, error)
	// AppReadyReplicas counts the copies traffic can reach now, without the settling time AppAvailableReplicas waits out.
	AppReadyReplicas(ctx context.Context, namespace, name string) (int32, error)
	// PrepareAppSwitch gets the new image onto the node an app with a disk serves from, before its old copy stops (EXC-917); ErrPrepareSwitch when the image cannot be pulled.
	PrepareAppSwitch(ctx context.Context, namespace, name string, workload *AppWorkload, timeout time.Duration) error
	// RunPreDeploy runs the deploy's pre-deploy command to its end or to timeout, in a one-off container.
	RunPreDeploy(ctx context.Context, namespace string, workload *AppWorkload, timeout time.Duration) (PreDeployResult, error)
	// DeployLogTail is the end of the log of the copies a deploy started.
	DeployLogTail(ctx context.Context, namespace, appID, name, deployID string, lines int) (string, error)
	// RollBackAppWorkload discards a deploy that did not become healthy and applies restore, the previous deploy, without waiting for it (WaitForAppRollout does); nil restore only discards.
	RollBackAppWorkload(ctx context.Context, namespace, failedDeployID string, restore *AppWorkload) error
	PauseAppWorkload(ctx context.Context, namespace, appID string) error
	ResumeAppWorkload(ctx context.Context, namespace, appID, appName string, tier domain.TierType, timeout time.Duration) error
	WaitForAppPodsGone(ctx context.Context, namespace, appID string, timeout time.Duration) error
	DeleteAppWorkload(ctx context.Context, namespace, appID string, timeout time.Duration) error
	PruneAppWorkload(ctx context.Context, namespace, appID, keepName string, timeout time.Duration) error
	// WithdrawPreviewDatabase takes the project's database from a running preview now, not at its next deploy (EXC-660).
	WithdrawPreviewDatabase(ctx context.Context, namespace, appID, appName string) error
	// WithdrawProjectWorkloads takes every app route away and scales the apps and the function runtime to zero.
	WithdrawProjectWorkloads(ctx context.Context, namespace string, opts WithdrawOptions) error
	// RestartFunctionRuntime brings back a function runtime WithdrawProjectWorkloads stopped.
	RestartFunctionRuntime(ctx context.Context, namespace string) error
	// RestoreAppRoute serves a public app at its host again.
	RestoreAppRoute(ctx context.Context, namespace string, app *apphost.App, opts AppRouteOptions) error
	// GrowAppDisk grows the app's disk claim; ErrAppDiskNotCreated when no deploy has made it yet.
	GrowAppDisk(ctx context.Context, namespace, appID string, generation int, size string) error
	// AppDiskUsage reads how much of the app's disk is used; ErrAppDiskNotCreated when there is none yet.
	AppDiskUsage(ctx context.Context, namespace, appID string, disk apphost.AppDisk, opts DiskJobOptions) (AppDiskUsage, error)
	// CreateAppDisk makes the app's disk before its first deploy and opens its root to any user.
	CreateAppDisk(ctx context.Context, namespace string, app *apphost.App, storageClass string, opts DiskJobOptions) error
	// CopyAppDisk copies a stopped app's disk onto a new claim for to, a later generation.
	CopyAppDisk(ctx context.Context, namespace string, app *apphost.App, to apphost.AppDisk, storageClass string, opts DiskJobOptions) error
	// DeleteOtherAppDisks removes every claim of the app except generation keep.
	DeleteOtherAppDisks(ctx context.Context, namespace, appID string, keep int, timeout time.Duration) error
	// RepointAppDisk mounts claim in the app's Deployments, so a resume starts on it.
	RepointAppDisk(ctx context.Context, namespace, appID, claim string) error
	// StorageAllocated is what every volume in the cluster reserves (the storage budget).
	StorageAllocated(ctx context.Context) (StorageAllocation, error)
	// LVMVolumeGroupBytes is the size of an LVM volume group across the nodes.
	LVMVolumeGroupBytes(ctx context.Context, namespace, volumeGroup string) (int64, error)
	// NodeVolumeRoom is the largest volume a storage class can still create on each server; nil when the class has no per-server report.
	NodeVolumeRoom(ctx context.Context, storageClass string) (map[string]int64, error)
	// ClaimNodes is the servers a database's volumes are placed on, whether or not a pod runs.
	ClaimNodes(ctx context.Context, namespace, clusterName string) (map[string]bool, error)
	// RequireSizedStorageClass refuses a class that does not hold volumes to their size.
	RequireSizedStorageClass(ctx context.Context, name string, provisioners []string) error
	// RequireNoexecStorageClass refuses a class that does not mount its volumes noexec, nosuid and nodev.
	RequireNoexecStorageClass(ctx context.Context, name string) error
	DeleteRegistryPullSecrets(ctx context.Context, namespace, registry string) error
	RefreshRegistryPullSecrets(ctx context.Context, namespace, projectID string, auth RegistryAuth) ([]string, error)
	AppLogs(ctx context.Context, namespace, appID string, opts AppLogOptions) (AppLogPage, error)
	RuntimeClassExists(ctx context.Context, name string) (bool, error)
	LiveAppPods(ctx context.Context, namespace, appID string) (AppPods, error)
	AppRestarts(ctx context.Context, namespace, appID string) (AppRestarts, error)
	RuntimeClassPlacement(ctx context.Context, name string) (RuntimePlacement, error)
	AppliedLimits(ctx context.Context, namespace string, app *apphost.App) (config.PlanLimits, bool, error)
	ApplyAppLimits(ctx context.Context, namespace string, app *apphost.App, limits config.PlanLimits, opts AppRouteOptions) error
	// LiveAppDeploy is the id of the deploy whose workload the app runs now; "" when none is recorded, which
	// is an app made before deploys were recorded on its workload.
	LiveAppDeploy(ctx context.Context, namespace string, app *apphost.App) (string, error)
	PausedAppReplicas(ctx context.Context, namespace, appID, appName string) (int, error)
	// AppWorkloadName is the name the app's copies carry: appName, or an earlier one of an app renamed and not
	// deployed since.
	AppWorkloadName(ctx context.Context, namespace, appID, appName string) (string, error)
	PausedAppImages(ctx context.Context, namespace, appID, appName string) ([]string, error)
	SyncAppDomains(ctx context.Context, namespace string, app *apphost.App, hosts []string, opts AppDomainOptions) error
	AppDomainCertificate(ctx context.Context, namespace, appName, host string) (CertificateState, error)
	// RetryCertificateRequest deletes an errored ACME attempt (the request with this uid) so cert-manager starts a new order.
	RetryCertificateRequest(ctx context.Context, namespace, name, uid string) error
	AttachIssuedAppHostCertificates(ctx context.Context) error
	AppHostCertificate(ctx context.Context, namespace, appName string) (CertificateState, error)
	ClusterIssuerReady(ctx context.Context, name string) error
	SetAppPrivateNetwork(ctx context.Context, namespace string, open bool) error
	EnsureNamespaceQuota(ctx context.Context, namespace string, quota NamespaceQuota) error
	AppPrivateNetworkOpen(ctx context.Context, namespace string) (bool, error)
	// KeepSecretsPastOwner drops the owner references of the named Secrets,
	// so deleting the object that created them (a Cluster) leaves them for
	// its replacement to adopt. A Secret that does not exist is skipped.
	KeepSecretsPastOwner(ctx context.Context, namespace string, names []string) error
}

// ClusterCapacity holds aggregate cluster resource state. All values are in
// canonical Kubernetes resource.Quantity Milli/MilliBytes — i.e. CPU is in
// milliCPU (1000m = 1 core), memory is in bytes.
//
// Allocatable is what kubelet exposes (after kube-reserved + system-reserved).
// In practice we hold back a further percentage so the cluster never runs at
// 100% allocatable: that buffer covers monitoring/observability burst, brief
// pod-restart spikes, and lets node-level GC + kubelet stay responsive. The
// HeadroomPercent field captures that policy; Usable* methods apply it.
type ClusterCapacity struct {
	AllocatableCPUMilli int64 // sum of allocatable CPU across nodes (milli)
	AllocatableMemBytes int64 // sum of allocatable memory across nodes (bytes)
	RequestedCPUMilli   int64 // sum of pod CPU requests in flight (milli)
	RequestedMemBytes   int64 // sum of pod memory requests in flight (bytes)
	HeadroomPercent     int   // % of allocatable held back as a safety buffer (0-100)
	// AllocatablePods is the sum of the nodes' kubelet pod limits (max-pods), and
	// Pods the pods that hold a slot on them; 0 allocatable means not reported.
	AllocatablePods int64
	Pods            int64
	// PodsIn is Pods by namespace.
	PodsIn map[string]int64
	// DatabasePodsIn counts only the database instances and their change watcher, by namespace.
	DatabasePodsIn map[string]int64
	// Nodes is the same accounting per schedulable node: a pod must fit on one.
	Nodes []NodeCapacity
}

// countPod counts a pod that holds a slot, and a database pod also as one.
func (c *ClusterCapacity) countPod(namespace string, labels map[string]string) {
	c.Pods++
	if c.PodsIn == nil {
		c.PodsIn = map[string]int64{}
	}
	c.PodsIn[namespace]++
	if isDatabasePod(labels) {
		c.countDatabasePod(namespace)
	}
}

func (c *ClusterCapacity) countDatabasePod(namespace string) {
	if c.DatabasePodsIn == nil {
		c.DatabasePodsIn = map[string]int64{}
	}
	c.DatabasePodsIn[namespace]++
}

// isDatabasePod reports a pod a resume starts: an instance (databaseSelectors) or the watcher.
func isDatabasePod(labels map[string]string) bool {
	if labels["cnpg.io/cluster"] != "" {
		return labels["cnpg.io/podRole"] != "pooler"
	}
	return labels[mocoCreatedByLabel] == "moco" || labels["app.kubernetes.io/name"] == "excalibase-watcher-go"
}

// NodeCapacity is one schedulable node's allocatable and what its pods request.
type NodeCapacity struct {
	Name                string
	Labels              map[string]string
	AllocatableCPUMilli int64
	AllocatableMemBytes int64
	RequestedCPUMilli   int64
	RequestedMemBytes   int64
	// AllocatablePods is the kubelet's pod limit (max-pods) and Pods the pods
	// holding a slot on the node. A full node leaves new pods Pending with
	// "Too many pods" however much CPU and memory is free (EXC-747).
	AllocatablePods int64
	Pods            int64
	// Tainted is a NoSchedule/NoExecute taint: a pod without a matching
	// toleration (a database instance) cannot land there.
	Tainted bool
}

// Fits reports whether one more pod of this size fits on the node, keeping
// the same headroom back as the cluster-wide check.
func (n NodeCapacity) Fits(cpuMilli, memBytes int64, headroomPercent int) bool {
	node := ClusterCapacity{
		AllocatableCPUMilli: n.AllocatableCPUMilli, AllocatableMemBytes: n.AllocatableMemBytes,
		RequestedCPUMilli: n.RequestedCPUMilli, RequestedMemBytes: n.RequestedMemBytes,
		HeadroomPercent: headroomPercent,
	}
	return node.FreeCPUMilli() >= cpuMilli && node.FreeMemBytes() >= memBytes
}

// HasPodSlots reports whether the node can take count more pods. A node that
// reports no pod limit is not taken for a full one.
func (n NodeCapacity) HasPodSlots(count int64) bool {
	return n.AllocatablePods == 0 || n.AllocatablePods-n.Pods >= count
}

// Matches reports whether the node carries every label of a node selector.
func (n NodeCapacity) Matches(selector map[string]string) bool {
	for key, value := range selector {
		if n.Labels[key] != value {
			return false
		}
	}
	return true
}

// AppPods is what an app's live pods request now.
type AppPods struct {
	Count       int
	CPUMilli    int64
	MemBytes    int64
	MaxCPUMilli int64
	MaxMemBytes int64
}

// RuntimePlacement is what a RuntimeClass adds to each pod and where it may run.
type RuntimePlacement struct {
	// Handler is the container runtime the class runs pods with.
	Handler          string
	OverheadCPUMilli int64
	OverheadMemBytes int64
	NodeSelector     map[string]string
}

// UsableCPUMilli is allocatable minus the headroom buffer. This is the
// number provisioning should plan against — never `Allocatable` directly.
func (c ClusterCapacity) UsableCPUMilli() int64 {
	if c.HeadroomPercent <= 0 || c.HeadroomPercent >= 100 {
		return c.AllocatableCPUMilli
	}
	return c.AllocatableCPUMilli * int64(100-c.HeadroomPercent) / 100
}

// UsableMemBytes is allocatable memory minus the headroom buffer.
func (c ClusterCapacity) UsableMemBytes() int64 {
	if c.HeadroomPercent <= 0 || c.HeadroomPercent >= 100 {
		return c.AllocatableMemBytes
	}
	return c.AllocatableMemBytes * int64(100-c.HeadroomPercent) / 100
}

// FreeCPUMilli is usable - requested. Negative means we're already past the
// safety threshold and new provisions should be refused.
func (c ClusterCapacity) FreeCPUMilli() int64 {
	return c.UsableCPUMilli() - c.RequestedCPUMilli
}

// PodSlotsKnown reports whether the nodes reported their pod limit.
func (c ClusterCapacity) PodSlotsKnown() bool { return c.AllocatablePods > 0 }

// FreePods is the pod slots left across the nodes.
func (c ClusterCapacity) FreePods() int64 { return c.AllocatablePods - c.Pods }

// FreeMemBytes is usable memory - requested.
func (c ClusterCapacity) FreeMemBytes() int64 {
	return c.UsableMemBytes() - c.RequestedMemBytes
}

// DenoRuntimeSpec configures the per-project Deno runtime pod. Resource
// limits scale with tier so paid projects get more headroom without cost to
// free/hobbyist projects.
type DenoRuntimeSpec struct {
	Image         string // container image, e.g. excalibase/deno-runtime:1.7.1, never latest
	RuntimeSecret string // X-Runtime-Secret env var
	Tier          string // "FREE" (default), "STANDARD", "ENTERPRISE"
	// AllowedHosts is the project's outbound allowlist, already canonical
	// (edgefn.ParseEgressHosts), rendered as the runtime's ALLOWED_HOSTS env
	// and mirrored into the egress NetworkPolicy. Empty = no egress (EXC-348).
	AllowedHosts []string
	// PlatformHosts are the platform's own public hosts (the API), added to the worker's net permission.
	// The policy reaches them through Edge, and with CiliumFQDN also by name on 443.
	PlatformHosts []string
	// Edge is the public edge's pods, where a call to a platform host lands.
	Edge EdgePeer
	// CiliumFQDN fences the runtime with a CiliumNetworkPolicy that admits the
	// allowlist by host name, instead of a NetworkPolicy that opens every public
	// address on the allowlisted ports (EXC-558). Needs Cilium.
	CiliumFQDN bool
	// ExtraDenyCIDRs are the install's own off-cluster ranges (its nodes' and load balancers'
	// addresses, APP_EGRESS_EXTRA_DENY_CIDRS), closed to the runtime whatever name the allowlist
	// holds: a customer's DNS name can point at them. Both fences carry it.
	ExtraDenyCIDRs []string
	// ProvisioningURL is provisioning's in-cluster address, which ctx.storage
	// and the export-metadata callback call with the project's runtime token.
	ProvisioningURL string
	// RuntimeClass is the sandbox RuntimeClass the runtime pod runs under: it
	// executes tenant-authored code, so it never runs on the host kernel. Empty
	// means the platform default.
	RuntimeClass string
	// Release is the provisioning release asking (EXC-1290).
	Release ReleaseStamp
	// Refresh, when set, builds the spec as wanted now, for a write that is tried again (EXC-1290).
	Refresh func() DenoRuntimeSpec
	// EgressBitsPerSecond caps what the runtime's pod sends, as the CNI's bandwidth
	// annotation (EXC-899); 0 is no cap. A live runtime takes it only when it is
	// next updated for another reason: it is never rolled to apply a cap.
	EgressBitsPerSecond int64
}

// Verify Client implements KubeClient at compile time.
var _ KubeClient = (*Client)(nil)
