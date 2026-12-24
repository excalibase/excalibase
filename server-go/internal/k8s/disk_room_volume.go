package k8s

import (
	"maps"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// DiskRoomAnnotation says how much of a database's volume is the platform's room above the
// plan's disk (EXC-1260). A database made before has none, and no change gives it any unasked.
const DiskRoomAnnotation = "excalibase.io/disk-room"

// diskRoomOf is the room the cluster's volumes were given, zero for none.
func diskRoomOf(cluster *unstructured.Unstructured) resource.Quantity {
	room, err := resource.ParseQuantity(cluster.GetAnnotations()[DiskRoomAnnotation])
	if err != nil {
		return resource.Quantity{}
	}
	return room
}

// volumeForPlanDisk is the volume for a plan disk of planDisk on a cluster that has room, and
// records the room on it. The room never shrinks: a volume cannot.
func volumeForPlanDisk(cluster *unstructured.Unstructured, planDisk string) string {
	plan, err := resource.ParseQuantity(planDisk)
	if err != nil {
		return planDisk
	}
	room, err := config.DiskRoom(planDisk)
	if err != nil {
		return planDisk
	}
	if held := diskRoomOf(cluster); held.Cmp(room) > 0 {
		room = held
	}
	annotations := maps.Clone(cluster.GetAnnotations())
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[DiskRoomAnnotation] = room.String()
	cluster.SetAnnotations(annotations)
	plan.Add(room)
	return plan.String()
}

// hasDiskRoom says whether the cluster was made with room.
func hasDiskRoom(cluster *unstructured.Unstructured) bool {
	room := diskRoomOf(cluster)
	return !room.IsZero()
}

// ClusterPlanDisk is the part of each volume that is the plan's disk.
func ClusterPlanDisk(cluster *unstructured.Unstructured) (resource.Quantity, error) {
	size, err := ClusterStorageSize(cluster)
	if err != nil {
		return resource.Quantity{}, err
	}
	size.Sub(diskRoomOf(cluster))
	return resource.ParseQuantity(size.String())
}

// WithPlanDisk is a copy of the cluster whose plan disk is planDisk; one made with room keeps it.
func WithPlanDisk(cluster *unstructured.Unstructured, planDisk string) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	if hasDiskRoom(changed) {
		planDisk = volumeForPlanDisk(changed, planDisk)
	}
	return WithStorageSize(changed, planDisk)
}
