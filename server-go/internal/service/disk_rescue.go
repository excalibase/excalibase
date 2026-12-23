package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A Free database that fills its disk gets this much more, once in its life (owner, 24 Dec 2026). It is
// room to delete and vacuum in, not room for data: the marks are read as if it were not there.
const rescueBytes = guardGiB

const planDiskFormat = "plan disk %q: %w"

const (
	staffNoRescueMetric = "database.disk.noroom"
	staffDownMetric     = "database.disk.full"
	staffNotGrownMetric = "database.disk.notgrown"
	// guardGrowGrace is how long a volume may take to grow before it counts as refused.
	guardGrowGrace = 3 * time.Minute
)

// rescueDisk is the disk a database on the plan has once it was given the rescue gigabyte.
func rescueDisk(plan config.TierConfig) (resource.Quantity, error) {
	start, err := resource.ParseQuantity(plan.StorageSize)
	if err != nil {
		return resource.Quantity{}, fmt.Errorf(planDiskFormat, plan.StorageSize, err)
	}
	start.Add(*resource.NewQuantity(rescueBytes, resource.BinarySI))
	return start, nil
}

// diskWithinPlan says a disk is one the plan can hold: up to its maximum, or, on a plan whose disk never
// grows, that disk with the rescue gigabyte.
func diskWithinPlan(disk resource.Quantity, plan config.TierConfig) (bool, error) {
	limit, err := resource.ParseQuantity(plan.MaxStorageSize)
	if err != nil {
		return false, fmt.Errorf("plan maximum disk %q: %w", plan.MaxStorageSize, err)
	}
	if disk.Cmp(limit) <= 0 {
		return true, nil
	}
	if plan.MaxStorageSize != plan.StorageSize {
		return false, nil
	}
	rescued, err := rescueDisk(plan)
	if err != nil {
		return false, err
	}
	return disk.Cmp(rescued) == 0, nil
}

// rescueState is where a database stands with its one extra gigabyte. The cluster's note is the record of
// it. target is the disk asked for, and grown says the volume itself reads as that large: a disk that was
// only recorded, or asked for and refused by the storage, has not grown.
type rescueState struct {
	due, given, grown bool
	target            resource.Quantity
}

// rescueOf reads it. size is what df reads of the volume, zero when it was not read.
func (g *DiskGuard) rescueOf(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured, size int64) (rescueState, error) {
	if inst.Tier != domain.Free {
		return rescueState{}, nil
	}
	if asked, given := k8s.DiskRescue(cluster); given {
		target, err := resource.ParseQuantity(asked)
		if err != nil {
			return rescueState{}, fmt.Errorf("rescued disk %q of %s: %w", asked, inst.ProjectID, err)
		}
		// A volume never reads as larger than asked for, so one that reads larger than the old size grew.
		return rescueState{given: true, grown: size > target.Value()-rescueBytes, target: target}, nil
	}
	plan, err := g.projects.tierConfig(ctx, inst.Tier)
	if err != nil {
		return rescueState{}, err
	}
	start, err := resource.ParseQuantity(plan.StorageSize)
	if err != nil {
		return rescueState{}, fmt.Errorf(planDiskFormat, plan.StorageSize, err)
	}
	have, err := k8s.ClusterStorageSize(cluster)
	if err != nil {
		return rescueState{}, err
	}
	// A disk already above the plan's was grown before, by a copy or restore of a rescued one.
	return rescueState{due: have.Cmp(start) <= 0}, nil
}

// withoutRescue is the reading as if the extra gigabyte were not there.
func (space diskSpace) withoutRescue() diskSpace {
	space.size -= rescueBytes
	space.available = max(0, space.available-rescueBytes)
	return space
}

// regrow asks again for a volume that was noted as grown and does not read so: a claim that already asks
// for the size is left alone.
func (g *DiskGuard) regrow(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured, state rescueState) error {
	if !state.given || state.grown {
		return nil
	}
	before := state.target.DeepCopy()
	before.Sub(*resource.NewQuantity(rescueBytes, resource.BinarySI))
	name := cluster.GetName()
	if err := g.projects.requireDiskGrowth(ctx, inst.Namespace, name, g.projects.databaseClass(inst, cluster), instancePodSelector(name), before, state.target); err != nil {
		return err
	}
	return g.projects.k8sClient.GrowClusterVolumes(ctx, inst.Namespace, cluster.GetName(), state.target.String())
}

// grant gives the database its gigabyte: recorded, asked of the cluster and, when the operator has
// stopped the cluster for want of room, of its volumes too. A server or a platform budget without room
// leaves the database as it is and tells the platform's admins.
func (g *DiskGuard) grant(ctx context.Context, inst *domain.DatabaseInstance) error {
	current, release, err := g.projects.holdProject(ctx, inst.ProjectID, OperationDiskGuard, requireActive)
	if errors.Is(err, ErrProjectOperationRunning) {
		return nil
	}
	if err != nil {
		return err
	}
	defer release()
	cluster, err := g.projects.projectCluster(ctx, current)
	if err != nil {
		return err
	}
	state, err := g.rescueOf(ctx, current, cluster, 0)
	if err != nil || !state.due {
		return err
	}
	err = g.grow(ctx, current, cluster)
	g.staffAlert(ctx, staffNoRescueMetric, current, err != nil,
		"Project %s: its database disk is nearly full and could not be given its extra gigabyte. It is read-only; make room on its server")
	if err == nil {
		log.Printf("disk guard: project %s was given its extra gigabyte", current.ProjectID)
	}
	return err
}

func (g *DiskGuard) grow(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
	have, err := k8s.ClusterStorageSize(cluster)
	if err != nil {
		return err
	}
	size := have.DeepCopy()
	size.Add(*resource.NewQuantity(rescueBytes, resource.BinarySI))
	name := cluster.GetName()
	if err := g.projects.k8sClient.ClusterVolumesExpandable(ctx, inst.Namespace, name); err != nil {
		return err
	}
	if err := g.projects.requireDiskGrowth(ctx, inst.Namespace, name, g.projects.databaseClass(inst, cluster), instancePodSelector(name), have, size); err != nil {
		return err
	}
	grown := k8s.WithDiskRescue(cluster, size.String())
	err = g.projects.reserveClusterChange(ctx, cluster, grown, "the rescue gigabyte of a full database", func() error {
		return g.projects.growDisk(ctx, inst, size.String(), func() error {
			if err := g.projects.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, grown); err != nil {
				return fmt.Errorf("write the cluster: %w", err)
			}
			return nil
		})
	})
	if err != nil || !k8s.ClusterDiskFull(cluster) {
		return err
	}
	// Outside the record above: the cluster asks for the size now, so the record says it too. A claim that
	// could not be grown is asked again on the next look.
	return g.projects.k8sClient.GrowClusterVolumes(ctx, inst.Namespace, name, size.String())
}

// down is a database the operator has stopped on its full disk. Nothing can be read from it, so it gets
// its gigabyte, if it still has it coming, and its volumes are grown; a person is told either way.
func (g *DiskGuard) down(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
	g.staffAlert(ctx, staffDownMetric, inst, true, "Project %s: its database is down on a full disk")
	state, err := g.rescueOf(ctx, inst, cluster, 0)
	if err != nil {
		return err
	}
	if state.due {
		return g.grant(ctx, inst)
	}
	if !state.given {
		return nil
	}
	// Given already: the volumes may not have been asked yet.
	return g.regrow(ctx, inst, cluster, state)
}
