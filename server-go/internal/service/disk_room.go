package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ErrDiskRoomShort refuses a disk change when a server that must hold the volume
// has no room for it: the volumes are cut on the server their copy runs on (EXC-1056).
var ErrDiskRoomShort = errors.New(domain.MsgNoRoomToGrow)

// diskAsk is the disk one copy needs on a server: Want in all, of which a server
// already holding a copy has Have.
type diskAsk struct {
	Class      string
	Want, Have int64
	// Holds names the servers already holding a volume of the database, pod or not.
	Holds map[string]bool
}

// diskAskOf is the ask of a cluster whose disk goes from have to want, both quantities.
func diskAskOf(class, want, have string) (diskAsk, error) {
	wantBytes, err := resource.ParseQuantity(want)
	if err != nil {
		return diskAsk{}, fmt.Errorf("disk %q: %w", want, err)
	}
	haveBytes, err := resource.ParseQuantity(have)
	if err != nil {
		return diskAsk{}, fmt.Errorf("disk %q: %w", have, err)
	}
	return diskAsk{Class: class, Want: wantBytes.Value(), Have: haveBytes.Value()}, nil
}

// databaseClass is the storage class a database's volumes are cut on: its cluster's, else the one its row
// records, else the platform's default for new databases.
func (s *ProvisioningService) databaseClass(inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) string {
	if cluster != nil {
		if class, _, _ := unstructured.NestedString(cluster.Object, "spec", "storage", "storageClass"); class != "" {
			return class
		}
	}
	if inst != nil && inst.StorageClass != "" {
		return inst.StorageClass
	}
	return s.storageClasses.Default
}

// volumeRoom is each server's room for one volume of the class, or nil when the install has no
// per-server report. A report that cannot be read is never taken as room.
func (s *ProvisioningService) volumeRoom(ctx context.Context, class string) (map[string]int64, error) {
	if s.k8sClient == nil {
		return nil, nil
	}
	room, err := s.k8sClient.NodeVolumeRoom(ctx, class)
	if err != nil {
		return nil, withDetail(ErrNodePlacementUnknown, "%v", err)
	}
	return room, nil
}

// noDiskBecause says why a server cannot take the disk, or "" when it can. A server already
// holding a copy needs room for the growth only; any other for the whole volume. Nothing is held
// back here: the platform storage budget keeps the reserve, and the scheduler places a volume on
// the room the server reports, so this check answers only whether the volume would be placed.
func noDiskBecause(room map[string]int64, node string, host bool, ask diskAsk) string {
	need := ask.Want
	if host {
		need = max(0, ask.Want-ask.Have)
	}
	if need == 0 {
		return ""
	}
	if room[node] >= need {
		return ""
	}
	return fmt.Sprintf("not enough disk room (needs %s)", gibibytes(need))
}

// gibibytes writes a size in whole GiB, rounded up.
func gibibytes(bytes int64) string {
	const gibibyte = int64(1) << 30
	return fmt.Sprintf("%dGi", (bytes+gibibyte-1)/gibibyte)
}

// requireStorageRoom admits a new database's disks: within the platform's storage budget, then on servers
// that each have room for a volume (EXC-1056). tier's disk is the plan's; what is asked for is the volume.
func (s *ProvisioningService) requireStorageRoom(ctx context.Context, class string, tier config.TierConfig) error {
	tier.StorageSize = volumeSize(tier.StorageSize)
	if err := s.RequireStorageForDatabase(ctx, tier.Instances, tier.StorageSize); err != nil {
		return err
	}
	return s.RequireDiskSpread(ctx, class, tier)
}

// RequireDiskSpread refuses a new database unless as many untainted servers as it has copies each
// have room for a volume of its disk and, on that same server, for a copy's CPU and memory: the pod
// needs all three in one place. One copy has nothing to spread but still needs one such server.
func (s *ProvisioningService) RequireDiskSpread(ctx context.Context, class string, tier config.TierConfig) error {
	size, err := resource.ParseQuantity(tier.StorageSize)
	if err != nil {
		return fmt.Errorf("database disk %q: %w", tier.StorageSize, err)
	}
	room, err := s.volumeRoom(ctx, class)
	if err != nil || room == nil {
		return err
	}
	capacity, err := s.k8sClient.GetClusterCapacity(ctx)
	if err != nil {
		return withDetail(ErrNodePlacementUnknown, "%v", err)
	}
	holdsCopy := s.copyFits(tier)
	ask := diskAsk{Class: class, Want: size.Value()}
	roomy := 0
	for _, node := range capacity.Nodes {
		if !node.Tainted && noDiskBecause(room, node.Name, false, ask) == "" && holdsCopy(node) {
			roomy++
		}
	}
	if want := max(tier.Instances, 1); roomy < want {
		log.Printf("INFO: provision refused (per-server room): class=%s copies=%d cpu=%s memory=%s disk=%s servers with room=%d", class, want, tier.CPU, tier.Memory, tier.StorageSize, roomy)
		return ErrNotEnoughCapacity
	}
	return nil
}

// warnTierParse logs a plan size nothing could read; the check that needed it asks nothing.
const warnTierParse = "WARN: tier resource parse failed (proceeding anyway): %v"

// copyFits says whether a server has the CPU and memory of one copy of the tier. A server that reports
// no size is unknown, not full, and a size that cannot be read asks nothing (as requireSlotsAndOneServer).
func (s *ProvisioningService) copyFits(tier config.TierConfig) func(k8s.NodeCapacity) bool {
	cpu, memory, err := quantities(tier.CPU, tier.Memory)
	if err != nil {
		log.Printf(warnTierParse, err)
		return func(k8s.NodeCapacity) bool { return true }
	}
	return func(node k8s.NodeCapacity) bool {
		if node.AllocatableCPUMilli == 0 || node.AllocatableMemBytes == 0 {
			return true
		}
		return node.Fits(cpu, memory, s.capacityHeadroomPercent)
	}
}

// diskHosts is the servers holding a copy of the database: where its pods run and where its volumes are. A
// sleeping database has volumes and no pod.
func (s *ProvisioningService) diskHosts(ctx context.Context, namespace, clusterName, podSelector string) (map[string]bool, error) {
	hosts, err := s.podNodes(ctx, namespace, podSelector)
	if err != nil {
		return nil, err
	}
	placed, err := s.k8sClient.ClaimNodes(ctx, namespace, clusterName)
	if err != nil {
		return nil, withDetail(ErrNodePlacementUnknown, "%v", err)
	}
	maps.Copy(hosts, placed)
	return hosts, nil
}

// requireDiskGrowth refuses a bigger disk unless every server holding a copy has room to grow its volume.
func (s *ProvisioningService) requireDiskGrowth(ctx context.Context, namespace, clusterName, class, podSelector string,
	current, requested resource.Quantity) error {
	if requested.Cmp(current) <= 0 {
		return nil
	}
	room, err := s.volumeRoom(ctx, class)
	if err != nil || room == nil {
		return err
	}
	hosts, err := s.diskHosts(ctx, namespace, clusterName, podSelector)
	if err != nil {
		return err
	}
	ask := diskAsk{Class: class, Want: requested.Value(), Have: current.Value()}
	need := ask.Want - ask.Have
	if short := k8s.VolumeShort(room, hosts, need); len(short) > 0 {
		return withDetail(ErrDiskRoomShort, "growing to %s (no room for %s on %s)", requested.String(), gibibytes(need), strings.Join(short, ", "))
	}
	return nil
}

// waitingForRoomMessage is what the scheduler says of a pod that finds no server with room for its volume
// (the VolumeBinding plugin's "node(s) did not have enough free storage").
const waitingForRoomMessage = "did not have enough free storage"

// copiesWaitingForRoom counts the database's copies whose pod is Pending because no server has room for its
// volume. A pod list that fails counts none: the answer is a hint, never a reason to fail the read.
func (s *ProvisioningService) copiesWaitingForRoom(ctx context.Context, inst *domain.DatabaseInstance, selector string) int64 {
	pods, err := s.k8sClient.GetPods(ctx, inst.Namespace, selector)
	if err != nil {
		log.Printf("WARN: read the copies of %s waiting for room: %v", inst.ProjectID, err)
		return 0
	}
	var waiting int64
	for i := range pods {
		if podWaitsForRoom(&pods[i]) {
			waiting++
		}
	}
	return waiting
}

func podWaitsForRoom(pod *corev1.Pod) bool {
	if pod.Status.Phase != corev1.PodPending {
		return false
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse &&
			strings.Contains(condition.Message, waitingForRoomMessage) {
			return true
		}
	}
	return false
}

// instancePodSelector matches the pods of a Postgres cluster's copies.
func instancePodSelector(clusterName string) string {
	return "cnpg.io/cluster=" + clusterName + ",cnpg.io/podRole=instance"
}

// requireMySQLDiskGrowth is requireDiskGrowth for a MySQL cluster moving to the disk a plan gives it.
func (s *ProvisioningService) requireMySQLDiskGrowth(ctx context.Context, inst *domain.DatabaseInstance,
	cluster *unstructured.Unstructured, disk string) error {
	current, err := k8s.MySQLClusterDisk(cluster)
	if err != nil {
		return err
	}
	asked, err := k8s.WithMySQLDisk(cluster, disk)
	if err != nil {
		return err
	}
	// The servers hold volumes, so they are asked about volumes, room included.
	requested, err := k8s.MySQLClusterDisk(asked)
	if err != nil {
		return fmt.Errorf("MySQL plan disk %q: %w", disk, err)
	}
	return s.requireDiskGrowth(ctx, inst.Namespace, k8s.MySQLClusterName(inst.Infra), s.databaseClass(inst, nil), k8s.MySQLPodSelector(inst.Infra), current, requested)
}
