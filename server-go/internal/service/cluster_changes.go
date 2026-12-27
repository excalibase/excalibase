package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Cluster changes an admin makes to a running database (EXC-492).
const (
	OperationResize     ProjectOperation = "disk resize"
	OperationTierChange ProjectOperation = "tier change"
	OperationTune       ProjectOperation = "parameter change"
)

var (
	// ErrKubernetesOnly refuses a cluster change on a project with no CNPG cluster.
	ErrKubernetesOnly = errors.New("this change is available on Kubernetes projects only")
	// ErrInvalidStorageSize refuses a size that is not a whole number of GiB.
	ErrInvalidStorageSize = errors.New("the disk size must be a whole number of gibibytes, such as 10Gi")
	// ErrStorageShrink refuses a size at or below the current disk: a volume
	// can only grow, never shrink.
	ErrStorageShrink = errors.New("a database disk can only grow; it cannot be shrunk")
	// ErrStorageAbovePlan refuses a disk larger than the project's plan gives.
	ErrStorageAbovePlan = errors.New("the disk size is larger than the project's plan allows")
	// ErrTierNotOrgPlan refuses a tier other than the organization's plan: a
	// project's tier follows its organization (EXC-470).
	ErrTierNotOrgPlan = errors.New("a project's tier follows its organization's plan")
	// ErrDiskAbovePlanMax refuses a plan whose maximum disk is below the
	// project's current one, since the disk cannot shrink.
	ErrDiskAbovePlanMax = errors.New("the project's disk is larger than the plan allows, and a disk cannot shrink")
	// ErrTierParametersOutOfBounds refuses a plan the project's Postgres
	// settings do not fit; they have to be lowered first.
	ErrTierParametersOutOfBounds = errors.New("the project's Postgres settings are outside the plan's bounds; lower them first")
	// ErrPlanDoesNotFit refuses a plan whose instances would not all find a
	// node with room: a restarted instance left Pending is a database down.
	ErrPlanDoesNotFit = errors.New(domain.MsgNoRoomForChange)
)

// ClusterSettings is what an admin sees before resizing, re-tiering or tuning.
type ClusterSettings struct {
	ProjectID   string          `json:"projectId"`
	Tier        domain.TierType `json:"tier"`
	OrgTier     domain.TierType `json:"orgTier"`
	StorageSize string          `json:"storageSize"`
	// StorageStart is the disk the plan starts with, StorageLimit the most it
	// may grow to; StorageUsedBytes is what the databases take, absent when
	// it could not be read.
	StorageStart     string `json:"storageStart"`
	StorageLimit     string `json:"storageLimit"`
	StorageUsedBytes *int64 `json:"storageUsedBytes"`
	Instances        int64  `json:"instances"`
	// CopiesWaitingForRoom counts the copies whose pod is Pending because no server has the disk room for
	// its volume: the copies change was taken but that copy has not joined (EXC-1056). 0 is none.
	CopiesWaitingForRoom int64 `json:"copiesWaitingForRoom"`
	// CopiesFilling is true while a MySQL database's new copies are not yet full (EXC-1012).
	CopiesFilling bool `json:"copiesFilling"`
	// DiskGrowFailed is true while a bigger disk could not be added to a copy (EXC-1191).
	DiskGrowFailed bool `json:"diskGrowFailed"`
	// MaxCopies is the most copies one database may run on the organization's
	// plan; 0 while per-database copies are off, when Studio offers no choice.
	MaxCopies int `json:"maxCopies"`
	// GrowRestartsPrimary is true for a MySQL database that can still grow (its
	// servers restart when it does), and for a one-copy Postgres made before the
	// one-per-server rule was set at the first copy: its first growth adds the
	// rule, and the operator replaces the primary once (writes stop for seconds).
	// Every other database grows without touching its primary (EXC-1025).
	GrowRestartsPrimary bool `json:"growRestartsPrimary"`
	// ReadLoginOffered is true when an Admin may add the read-only login: it is
	// switched on and the project has none yet (EXC-955).
	ReadLoginOffered bool `json:"readLoginOffered"`
	// Serverless is whether the database sleeps when idle; ServerlessOffered whether
	// this platform and this database allow the choice (EXC-996).
	// PlanChangeRestarts is true when moving onto the organization's plan now
	// takes the database away while it restarts; ScheduledPlanChange is the
	// move planned for later, if any (EXC-1086).
	PlanChangeRestarts  bool                 `json:"planChangeRestarts"`
	ScheduledPlanChange *ScheduledPlanChange `json:"scheduledPlanChange,omitempty"`
	Serverless          bool                 `json:"serverless"`
	ServerlessOffered   bool                 `json:"serverlessOffered"`
	CPU                 string               `json:"cpu"`
	Memory              string               `json:"memory"`
	Parameters          map[string]string    `json:"parameters"`
	TunableParameters   []string             `json:"tunableParameters"`
}

// wholeGibibytes is the only disk size format accepted: what every tier uses.
var wholeGibibytes = regexp.MustCompile(`^[1-9][0-9]{0,5}Gi$`)

// ClusterSettings reads the project's cluster as it is, and its plan.
func (s *ProvisioningService) ClusterSettings(ctx context.Context, projectID string) (*ClusterSettings, error) {
	inst, err := s.GetInstance(projectID)
	if err != nil {
		return nil, err
	}
	if err := s.requireKubernetes(inst); err != nil {
		return nil, err
	}
	if inst.DBType == domain.MySQL {
		return s.mysqlClusterSettings(ctx, inst)
	}
	tier, err := s.tierConfig(ctx, inst.Tier)
	if err != nil {
		return nil, err
	}
	orgTier, err := s.orgTier(ctx, inst.OrgID)
	if err != nil {
		return nil, err
	}
	cluster, err := s.projectCluster(ctx, inst)
	if err != nil {
		return nil, err
	}
	size, err := k8s.ClusterPlanDisk(cluster)
	if err != nil {
		return nil, err
	}
	instances, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "instances")
	maxCopies, err := s.offeredCopies(ctx, orgTier)
	if err != nil {
		return nil, err
	}
	cpu, _, _ := unstructured.NestedString(cluster.Object, "spec", "resources", "limits", "cpu")
	memory, _, _ := unstructured.NestedString(cluster.Object, "spec", "resources", "limits", "memory")
	return &ClusterSettings{
		PlanChangeRestarts:  s.planChangeRestarts(ctx, inst, orgTier, cluster),
		ScheduledPlanChange: scheduledPlanChange(cluster),
		ProjectID:           projectID, Tier: inst.Tier, OrgTier: orgTier,
		StorageSize: size.String(), StorageStart: tier.StorageSize, StorageLimit: tier.MaxStorageSize,
		StorageUsedBytes: s.databasesSize(ctx, inst, cluster),
		Instances:        instances, CopiesWaitingForRoom: s.copiesWaitingForRoom(ctx, inst, instancePodSelector(cluster.GetName())), MaxCopies: maxCopies, GrowRestartsPrimary: instances <= 1 && !k8s.SpreadsFromTheFirstCopy(cluster), ReadLoginOffered: s.readLoginOffered(ctx, projectID), Serverless: serverlessOn(cluster), ServerlessOffered: s.serverlessOfferedFor(cluster, inst), CPU: cpu, Memory: memory,
		Parameters:        k8s.TenantParameters(cluster),
		TunableParameters: config.TenantTunableParameterNames(),
		DiskGrowFailed:    s.diskGrowFailed(ctx, inst, "cnpg.io/cluster="+cluster.GetName()),
	}, nil
}

// ResizeStorage grows the project's disk to size, up to its plan's disk.
func (s *ProvisioningService) ResizeStorage(ctx context.Context, projectID, size string) error {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return err
	}
	if !wholeGibibytes.MatchString(size) {
		return ErrInvalidStorageSize
	}
	requested := resource.MustParse(size)

	inst, release, err := s.holdProject(ctx, projectID, OperationResize, requireActive)
	if err != nil {
		return err
	}
	defer release()
	if err := s.requireKubernetes(inst); err != nil {
		return err
	}
	tier, err := s.tierConfig(ctx, inst.Tier)
	if err != nil {
		return err
	}
	limit, err := resource.ParseQuantity(tier.MaxStorageSize)
	if err != nil {
		return fmt.Errorf("tier %s maximum disk %q: %w", inst.Tier, tier.MaxStorageSize, err)
	}
	ask := diskGrowth{size: size, requested: requested, limit: limit, plan: tier.MaxStorageSize}
	if inst.DBType == domain.MySQL {
		return s.resizeMySQLStorage(ctx, inst, ask)
	}
	cluster, err := s.projectCluster(ctx, inst)
	if err != nil {
		return err
	}
	current, err := k8s.ClusterPlanDisk(cluster)
	if err != nil {
		return err
	}
	if err := ask.requireLargerWithinPlan(current, inst.Tier); err != nil {
		return err
	}
	if err := s.k8sClient.ClusterVolumesExpandable(ctx, inst.Namespace, cluster.GetName()); err != nil {
		return err
	}
	grown := k8s.WithPlanDisk(cluster, size)
	// The servers hold volumes, so they are asked about volumes, room included.
	volume, err := k8s.ClusterStorageSize(cluster)
	if err != nil {
		return err
	}
	wanted, err := k8s.ClusterStorageSize(grown)
	if err != nil {
		return err
	}
	if err := s.requireDiskGrowth(ctx, inst.Namespace, cluster.GetName(), s.databaseClass(inst, cluster), instancePodSelector(cluster.GetName()), volume, wanted); err != nil {
		return err
	}
	return s.reserveClusterChange(ctx, cluster, grown, "growing the database's disk to "+size, func() error {
		// Read again while the storage is held: another change may have taken the room (EXC-1191).
		if err := s.requireDiskGrowth(ctx, inst.Namespace, cluster.GetName(), s.databaseClass(inst, cluster), instancePodSelector(cluster.GetName()), volume, wanted); err != nil {
			return err
		}
		return s.growDisk(ctx, inst, size, func() error {
			if err := s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, grown); err != nil {
				return s.confirmDiskGrowth(ctx, inst, size, err)
			}
			return nil
		})
	})
}

// reserveClusterChange holds the storage a cluster change adds to the
// platform's budget while it is applied, so it is never overcommitted.
func (s *ProvisioningService) reserveClusterChange(ctx context.Context, current, next *unstructured.Unstructured, what string, apply func() error) error {
	before, err := clusterBytes(current)
	if err != nil {
		return err
	}
	after, err := clusterBytes(next)
	if err != nil {
		return err
	}
	return s.storageBudget.Reserve(ctx, after-before, what, apply)
}

// growDisk records size as the project's disk, then asks the cluster for it,
// putting the record back if the cluster refuses. Recorded first because a
// record smaller than the disk would size a restore too small (EXC-492).
func (s *ProvisioningService) growDisk(ctx context.Context, inst *domain.DatabaseInstance, size string, apply func() error) error {
	recorder, ok := s.store.(storage.ProjectDiskStore)
	if !ok {
		return errors.New("the project store cannot record the disk size")
	}
	if err := recorder.UpdateStorageSizeIfStatus(inst.ProjectID, size, inst.Status); err != nil {
		return fmt.Errorf("record the disk: %w", err)
	}
	if err := apply(); err != nil {
		// The cluster may run the bigger disk, and the record must not be smaller than it.
		if errors.Is(err, provisioner.ErrClusterWriteUnknown) {
			return err
		}
		if revert := recorder.UpdateStorageSizeIfStatus(inst.ProjectID, inst.StorageSize, inst.Status); revert != nil {
			return errors.Join(err, fmt.Errorf("put the recorded disk back: %w", revert))
		}
		return err
	}
	return nil
}

// confirmDiskGrowth judges a failed growth write by what the cluster holds: a write can be taken and still
// answer with an error (EXC-1244).
func (s *ProvisioningService) confirmDiskGrowth(ctx context.Context, inst *domain.DatabaseInstance, size string, writeErr error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revertTimeout)
	defer cancel()
	cluster, err := s.projectCluster(ctx, inst)
	if err != nil {
		return errors.Join(writeErr, provisioner.ErrClusterWriteUnknown, err)
	}
	if held, err := k8s.ClusterPlanDisk(cluster); err == nil && sameQuantity(held.String(), size) {
		return nil
	}
	return writeErr
}

// ApplyOrgTier moves the project's cluster onto its organization's plan: the
// plan's instances (one per node), CPU, memory, disk and statement guard.
// tier is the plan the caller expects the organization to be on. A database
// with one copy that would restart is moved only with AcceptRestart.
func (s *ProvisioningService) ApplyOrgTier(ctx context.Context, projectID string, tier domain.TierType, options ...TierOption) error {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return err
	}
	if err := s.applyOrgTier(ctx, projectID, tier, newTierChoices(options)); err != nil {
		return err
	}
	s.relabelLogPlan(ctx, projectID)
	return nil
}

func (s *ProvisioningService) applyOrgTier(ctx context.Context, projectID string, tier domain.TierType, choices tierChoices) error {
	inst, release, err := s.holdProject(ctx, projectID, OperationTierChange, requireActive)
	if err != nil {
		return err
	}
	defer release()
	if err := s.requireStillPlanned(ctx, inst, choices.planned); err != nil {
		return err
	}
	orgTier, plan, err := s.tierChangePlan(ctx, inst, tier)
	if err != nil {
		return err
	}
	if inst.DBType == domain.MySQL {
		return countPlanChange(projectID, choices, s.applyMySQLPlan(ctx, inst, orgTier, plan))
	}
	change, err := s.checkTierChange(ctx, inst, orgTier, plan)
	if err != nil {
		return err
	}
	if !choices.acceptRestart && k8s.PlanChangeRestarts(change.cluster, change.retiered) {
		return ErrRestartNotAccepted
	}
	return countPlanChange(projectID, choices, s.commitTierChange(ctx, inst, change))
}

// tierChangePlan is the organization's plan, sized to the database's own copies.
func (s *ProvisioningService) tierChangePlan(ctx context.Context, inst *domain.DatabaseInstance, tier domain.TierType) (domain.TierType, config.TierConfig, error) {
	var none config.TierConfig
	if err := s.requireKubernetes(inst); err != nil {
		return "", none, err
	}
	orgTier, err := s.orgTier(ctx, inst.OrgID)
	if err != nil {
		return "", none, err
	}
	if tier != orgTier {
		return "", none, fmt.Errorf("%w: the organization is on %s, not %s", ErrTierNotOrgPlan, orgTier, tier)
	}
	plan, err := s.tierConfig(ctx, orgTier)
	if err != nil {
		return "", none, err
	}
	if plan, err = s.planKeepingCopies(ctx, inst, plan); err != nil {
		return "", none, err
	}
	return orgTier, plan, k8s.ValidateTierSizing(plan)
}

// tierChange is a Postgres plan change that passed every check.
type tierChange struct {
	orgTier  domain.TierType
	plan     config.TierConfig
	cluster  *unstructured.Unstructured
	retiered *unstructured.Unstructured
	disk     string
}

// checkTierChange refuses a plan the database or the platform cannot take, before anything changes.
func (s *ProvisioningService) checkTierChange(ctx context.Context, inst *domain.DatabaseInstance,
	orgTier domain.TierType, plan config.TierConfig) (tierChange, error) {
	var none tierChange
	cluster, err := s.projectCluster(ctx, inst)
	if err != nil {
		return none, err
	}
	if err := config.ValidateTenantParameters(k8s.TenantParameters(cluster), plan); err != nil {
		return none, fmt.Errorf(wrapWithCause, ErrTierParametersOutOfBounds, err)
	}
	disk, err := s.planDisk(ctx, inst, cluster, plan)
	if err != nil {
		return none, err
	}
	if err := s.RequireNodeCount(ctx, orgTier, plan.Instances); err != nil {
		return none, err
	}
	if err := s.requireRoomForPlan(ctx, inst, cluster, plan, disk); err != nil {
		return none, err
	}
	return tierChange{orgTier: orgTier, plan: plan, cluster: cluster, retiered: s.retieredCluster(ctx, cluster, plan, disk), disk: disk}, nil
}

func (s *ProvisioningService) commitTierChange(ctx context.Context, inst *domain.DatabaseInstance, change tierChange) error {
	putBack, err := s.reserveResize(ctx, inst, change.plan, change.disk)
	if err != nil {
		return err
	}
	// The write that resizes the database also ends any change planned for later.
	next := k8s.WithPlanChange(change.retiered, nil)
	// Only a Free database is held read-only, and a bigger plan is a way out the customer is told of.
	if change.orgTier != domain.Free {
		next = k8s.WithoutDiskReadOnly(next)
	}
	if err := s.reserveClusterChange(ctx, change.cluster, next, "moving the database onto the "+string(change.orgTier)+" plan", func() error {
		// Read again while the storage is held: another change may have taken the room (EXC-1191).
		if err := s.requireRoomForPlan(ctx, inst, change.cluster, change.plan, change.disk); err != nil {
			return err
		}
		return s.growDisk(ctx, inst, change.disk, func() error {
			return s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, next)
		})
	}); err != nil {
		putBack()
		return started(fmt.Errorf("apply the %s plan to the cluster: %w", change.orgTier, err))
	}
	previousTier := inst.Tier
	inst.Tier = change.orgTier
	if err := s.store.UpdateIfStatus(inst, inst.Status); err != nil {
		inst.Tier = previousTier
		putBack()
		return started(errors.Join(fmt.Errorf("record the %s plan: %w", change.orgTier, err), s.restoreSizing(ctx, inst, change.cluster)))
	}
	return s.recordPlanCopies(ctx, inst, change.plan)
}

// applyMySQLPlan moves a MySQL database onto the plan and records the copies it now runs.
func (s *ProvisioningService) applyMySQLPlan(ctx context.Context, inst *domain.DatabaseInstance, orgTier domain.TierType, plan config.TierConfig) error {
	if err := s.applyMySQLTier(ctx, inst, orgTier, plan); err != nil {
		return err
	}
	return s.recordPlanCopies(ctx, inst, plan)
}

// retieredCluster is the cluster on the plan. With per-database copies off the
// replication rule follows the plan's own count, as it always did; on, it follows
// the copies that are ready.
func (s *ProvisioningService) retieredCluster(ctx context.Context, cluster *unstructured.Unstructured, plan config.TierConfig, disk string) *unstructured.Unstructured {
	if !s.perDatabaseCopies(ctx) {
		return k8s.WithTierReady(cluster, plan, disk, plan.Instances)
	}
	return k8s.WithTier(cluster, plan, disk)
}

// restoreSizing puts back the size a tier change replaced when the change
// could not be recorded, so tuning and resizing, which the recorded tier
// bounds, match the cluster. It outlives a caller that gave up.
func (s *ProvisioningService) restoreSizing(ctx context.Context, inst *domain.DatabaseInstance, previous *unstructured.Unstructured) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revertTimeout)
	defer cancel()
	current, err := s.projectCluster(ctx, inst)
	if err != nil {
		return fmt.Errorf("put the previous size back: %w", err)
	}
	restored := k8s.WithSizingOf(current, previous)
	if planned, ok := k8s.ReadPlanChange(previous); ok {
		restored = k8s.WithPlanChange(restored, planned)
	}
	if state, held := k8s.ReadDiskReadOnly(previous); held {
		restored = k8s.WithDiskReadOnly(restored, state)
	}
	if err := s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, restored); err != nil {
		return fmt.Errorf("put the previous size back: %w", err)
	}
	return nil
}

// revertTimeout bounds putting a cluster back after a change failed to record.
const revertTimeout = 30 * time.Second

// planDisk is the disk the cluster gets on the plan: its current one when that
// is within the plan, grown to the plan's start when below it. A disk above the
// plan's maximum is refused, as is growth the volumes cannot take.
func (s *ProvisioningService) planDisk(ctx context.Context, inst *domain.DatabaseInstance,
	cluster *unstructured.Unstructured, plan config.TierConfig) (string, error) {
	current, err := k8s.ClusterPlanDisk(cluster)
	if err != nil {
		return "", err
	}
	start, err := resource.ParseQuantity(plan.StorageSize)
	if err != nil {
		return "", fmt.Errorf(planDiskFormat, plan.StorageSize, err)
	}
	within, err := diskWithinPlan(current, plan)
	if err != nil {
		return "", err
	}
	if !within {
		return "", fmt.Errorf("%w: the plan allows up to %s and the disk is %s", ErrDiskAbovePlanMax, plan.MaxStorageSize, current.String())
	}
	if current.Cmp(start) >= 0 {
		return current.String(), nil
	}
	if err := s.k8sClient.ClusterVolumesExpandable(ctx, inst.Namespace, cluster.GetName()); err != nil {
		return "", err
	}
	return plan.StorageSize, nil
}

// databasesSize is what the project's databases take on disk, read on the
// primary; nil when it cannot be read, which is shown as unknown.
func (s *ProvisioningService) databasesSize(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) *int64 {
	primary, _, _ := unstructured.NestedString(cluster.Object, "status", "currentPrimary")
	if primary == "" {
		return nil
	}
	out, err := s.k8sClient.ExecInPod(ctx, inst.Namespace, primary, "postgres",
		[]string{"psql", "-U", "postgres", "-tAc", "SELECT sum(pg_database_size(datname)) FROM pg_database"})
	if err != nil {
		log.Printf("WARN: read database size for %s: %v", inst.ProjectID, err)
		return nil
	}
	size, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return nil
	}
	return &size
}

// requireRoomForPlan refuses a plan unless enough untainted nodes have room
// for an instance of its size. A node already running one of the cluster's
// instances needs room only for the growth; its current requests are counted.
func (s *ProvisioningService) requireRoomForPlan(ctx context.Context, inst *domain.DatabaseInstance,
	cluster *unstructured.Unstructured, plan config.TierConfig, disk string) error {
	cpu, _, _ := unstructured.NestedString(cluster.Object, "spec", "resources", "requests", "cpu")
	memory, _, _ := unstructured.NestedString(cluster.Object, "spec", "resources", "requests", "memory")
	hosts, err := s.instanceNodes(ctx, inst.Namespace, cluster.GetName())
	if err != nil {
		return err
	}
	current, err := k8s.ClusterStorageSize(cluster)
	if err != nil {
		return err
	}
	// disk is the plan's; the servers hold the volume, room included.
	volume, err := k8s.ClusterStorageSize(k8s.WithPlanDisk(cluster, disk))
	if err != nil {
		return err
	}
	ask, err := diskAskOf(s.databaseClass(inst, cluster), volume.String(), current.String())
	if err != nil {
		return err
	}
	if ask.Holds, err = s.k8sClient.ClaimNodes(ctx, inst.Namespace, cluster.GetName()); err != nil {
		return withDetail(ErrNodePlacementUnknown, "%v", err)
	}
	return s.requireRoomOnNodes(ctx, hosts, plan, cpu, memory, ask)
}

// requireRoomOnNodes counts the untainted nodes that can take one instance of
// the plan's size, given the nodes already running one with the requests it has now.
// A node must also have the disk: room for a whole volume if it holds no copy yet,
// for the growth if it does, as the LVM driver reports it; a copy that cannot
// grow is a refusal of its own. ask.Want 0 checks no disk.
func (s *ProvisioningService) requireRoomOnNodes(ctx context.Context, hosts map[string]bool, plan config.TierConfig, cpu, memory string, ask diskAsk) error {
	wantCPU, wantMemory, err := quantities(plan.CPU, plan.Memory)
	if err != nil {
		return fmt.Errorf("plan size: %w", err)
	}
	hasCPU, hasMemory, err := quantities(cpu, memory)
	if err != nil {
		hasCPU, hasMemory = 0, 0
	}
	capacity, err := s.k8sClient.GetClusterCapacity(ctx)
	if err != nil {
		return withDetail(ErrNodePlacementUnknown, "%v", err)
	}
	var room map[string]int64
	if ask.Want > 0 {
		if room, err = s.volumeRoom(ctx, ask.Class); err != nil {
			return err
		}
	}
	roomy := 0
	var refused, cannotGrow []string
	for _, node := range capacity.Nodes {
		why, growth := s.nodeRefusal(node, hosts[node.Name], nodeNeed{wantCPU, wantMemory, hasCPU, hasMemory}, room, ask)
		switch {
		case growth:
			cannotGrow = append(cannotGrow, node.Name+": "+why)
			fallthrough
		case why != "":
			refused = append(refused, node.Name+": "+why)
		default:
			roomy++
		}
	}
	if len(cannotGrow) > 0 {
		return withDetail(ErrDiskRoomShort, "a copy cannot grow its disk (%s)", strings.Join(cannotGrow, "; "))
	}
	if roomy < plan.Instances {
		return withDetail(ErrPlanDoesNotFit, "%d of the %d instances would find a node (%s; the check reads CPU, memory, pod slots, taints and disk room)",
			roomy, plan.Instances, strings.Join(refused, "; "))
	}
	return nil
}

// nodeNeed is the size an instance is asked to have, and the size the instances already running have.
type nodeNeed struct{ wantCPU, wantMemory, hasCPU, hasMemory int64 }

// nodeRefusal says why a node cannot take its share of the plan ("" when it can): a node running an
// instance needs room only for the growth, any other for a whole instance, in CPU, memory and disk.
// growth is true when the reason is that the copy it already holds cannot grow its disk.
func (s *ProvisioningService) nodeRefusal(node k8s.NodeCapacity, host bool, need nodeNeed, room map[string]int64, ask diskAsk) (why string, growth bool) {
	needCPU, needMemory := need.wantCPU, need.wantMemory
	if host {
		needCPU, needMemory = max(0, need.wantCPU-need.hasCPU), max(0, need.wantMemory-need.hasMemory)
	}
	// A volume stays where it is, pod or not, and is asked about first: its growth is what cannot move.
	holds := host || ask.Holds[node.Name]
	disk := ""
	if room != nil {
		disk = noDiskBecause(room, node.Name, holds, ask)
	}
	if disk != "" && holds {
		return disk, true
	}
	// A node already running an instance needs no new slot; any other needs one.
	if why = noRoomBecause(node, host, needCPU, needMemory, s.capacityHeadroomPercent); why != "" {
		return why, false
	}
	return disk, false
}

// noRoomBecause says why a node cannot take an instance needing this much, or "" when it can.
// A node already running one of the cluster's instances (host) needs no new pod slot.
func noRoomBecause(node k8s.NodeCapacity, host bool, needCPU, needMemory int64, headroomPercent int) string {
	switch {
	case node.Tainted:
		return "tainted, instances cannot be placed on it"
	case !host && !node.HasPodSlots(1):
		return "no free pod slot"
	case host && needCPU == 0 && needMemory == 0:
		return ""
	case node.Fits(needCPU, needMemory, headroomPercent):
		return ""
	case !node.Fits(needCPU, 0, headroomPercent):
		return fmt.Sprintf("not enough CPU (needs %dm)", needCPU)
	default:
		return fmt.Sprintf("not enough memory (needs %d MiB)", needMemory>>20)
	}
}

// instanceNodes names the nodes the cluster's instances run on now.
func (s *ProvisioningService) instanceNodes(ctx context.Context, namespace, clusterName string) (map[string]bool, error) {
	return s.podNodes(ctx, namespace, instancePodSelector(clusterName))
}

// podNodes names the nodes the pods a selector matches run on.
func (s *ProvisioningService) podNodes(ctx context.Context, namespace, selector string) (map[string]bool, error) {
	pods, err := s.k8sClient.GetPods(ctx, namespace, selector)
	if err != nil {
		return nil, withDetail(ErrNodePlacementUnknown, "%v", err)
	}
	nodes := map[string]bool{}
	for _, pod := range pods {
		if pod.Spec.NodeName != "" {
			nodes[pod.Spec.NodeName] = true
		}
	}
	return nodes, nil
}

// quantities reads a CPU and a memory quantity as millicores and bytes.
func quantities(cpu, memory string) (int64, int64, error) {
	cpuQuantity, err := resource.ParseQuantity(cpu)
	if err != nil {
		return 0, 0, fmt.Errorf("cpu %q: %w", cpu, err)
	}
	memoryQuantity, err := resource.ParseQuantity(memory)
	if err != nil {
		return 0, 0, fmt.Errorf("memory %q: %w", memory, err)
	}
	return cpuQuantity.MilliValue(), memoryQuantity.Value(), nil
}

// TuneParameters sets the project's tenant Postgres settings to exactly
// params, each within the bounds its plan allows. An empty set restores the
// defaults.
func (s *ProvisioningService) TuneParameters(ctx context.Context, projectID string, params map[string]string) error {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return err
	}
	inst, release, err := s.holdProject(ctx, projectID, OperationTune, requireActive)
	if err != nil {
		return err
	}
	defer release()
	if err := s.requireKubernetes(inst); err != nil {
		return err
	}
	if err := requirePostgres(inst); err != nil {
		return err
	}
	recorder, ok := s.store.(storage.ProjectParametersStore)
	if !ok {
		return errors.New("the project store cannot record Postgres settings")
	}
	tier, err := s.tierConfig(ctx, inst.Tier)
	if err != nil {
		return err
	}
	params = config.NormalizeTenantParameters(params)
	if err := config.ValidateTenantParameters(params, tier); err != nil {
		return err
	}
	cluster, err := s.projectCluster(ctx, inst)
	if err != nil {
		return err
	}
	previous := k8s.TenantParameters(cluster)
	if err := s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, k8s.WithTenantParameters(cluster, params)); err != nil {
		return fmt.Errorf("apply the settings to the cluster: %w", err)
	}
	recorded := params
	// pgaudit is not the tenant's to tune, but the record is what a restore reads.
	if audit, ok := inst.Parameters[k8s.AuditLogParameter]; ok {
		recorded = maps.Clone(params)
		if recorded == nil {
			recorded = map[string]string{}
		}
		recorded[k8s.AuditLogParameter] = audit
	}
	if err := recorder.UpdateParametersIfStatus(projectID, recorded, inst.Status); err != nil {
		return errors.Join(fmt.Errorf("record the settings: %w", err), s.restoreTenantParameters(ctx, inst, previous))
	}
	return nil
}

// restoreTenantParameters puts back the settings a tuning replaced when the
// tuning could not be recorded, so the record and the cluster agree.
func (s *ProvisioningService) restoreTenantParameters(ctx context.Context, inst *domain.DatabaseInstance, previous map[string]string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revertTimeout)
	defer cancel()
	cluster, err := s.projectCluster(ctx, inst)
	if err != nil {
		return fmt.Errorf("put the previous settings back: %w", err)
	}
	if err := s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, k8s.WithTenantParameters(cluster, previous)); err != nil {
		return fmt.Errorf("put the previous settings back: %w", err)
	}
	return nil
}

func (s *ProvisioningService) requireKubernetes(inst *domain.DatabaseInstance) error {
	if s.k8sClient == nil || (inst.DeploymentMode != "" && inst.DeploymentMode != domain.ModeK8s) {
		return ErrKubernetesOnly
	}
	return nil
}

func (s *ProvisioningService) projectCluster(ctx context.Context, inst *domain.DatabaseInstance) (*unstructured.Unstructured, error) {
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		return nil, fmt.Errorf(errGetCRDFmt, err)
	}
	return cluster.DeepCopy(), nil
}
