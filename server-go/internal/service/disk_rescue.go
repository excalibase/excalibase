package service

import (
	"context"
	"errors"
	"fmt"
	"log"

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

// rescueState is where a database stands with its one extra gigabyte. The project's recorded disk is
// the record of it: it survives a restore, a copy and a plan change, and a disk never shrinks.
type rescueState struct{ due, given bool }

func (g *DiskGuard) rescueOf(ctx context.Context, inst *domain.DatabaseInstance) (rescueState, error) {
	if inst.Tier != domain.Free {
		return rescueState{}, nil
	}
	plan, err := g.projects.tierConfig(ctx, inst.Tier)
	if err != nil {
		return rescueState{}, err
	}
	rescued, err := rescueDisk(plan)
	if err != nil {
		return rescueState{}, err
	}
	start, err := resource.ParseQuantity(plan.StorageSize)
	if err != nil {
		return rescueState{}, fmt.Errorf(planDiskFormat, plan.StorageSize, err)
	}
	// A Free disk never grew, so a project from before the disk was recorded has the plan's.
	recorded := start
	if inst.StorageSize != "" {
		if recorded, err = resource.ParseQuantity(inst.StorageSize); err != nil {
			return rescueState{}, fmt.Errorf("recorded disk %q of %s: %w", inst.StorageSize, inst.ProjectID, err)
		}
	}
	return rescueState{due: recorded.Cmp(start) <= 0, given: recorded.Cmp(rescued) == 0}, nil
}

// withoutRescue is the reading as if the extra gigabyte were not there.
func (space diskSpace) withoutRescue() diskSpace {
	space.size -= rescueBytes
	space.available = max(0, space.available-rescueBytes)
	return space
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
	state, err := g.rescueOf(ctx, current)
	if err != nil || !state.due {
		return err
	}
	cluster, err := g.projects.projectCluster(ctx, current)
	if err != nil {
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
	plan, err := g.projects.tierConfig(ctx, inst.Tier)
	if err != nil {
		return err
	}
	size, err := rescueDisk(plan)
	if err != nil {
		return err
	}
	have, err := k8s.ClusterStorageSize(cluster)
	if err != nil {
		return err
	}
	name := cluster.GetName()
	if err := g.projects.k8sClient.ClusterVolumesExpandable(ctx, inst.Namespace, name); err != nil {
		return err
	}
	if err := g.projects.requireDiskGrowth(ctx, inst.Namespace, name, g.projects.databaseClass(inst, cluster), instancePodSelector(name), have, size); err != nil {
		return err
	}
	grown := k8s.WithStorageSize(cluster, size.String())
	return g.projects.reserveClusterChange(ctx, cluster, grown, "the rescue gigabyte of a full database", func() error {
		return g.projects.growDisk(ctx, inst, size.String(), func() error {
			return g.writeGrown(ctx, inst, grown, size.String(), k8s.ClusterDiskFull(cluster))
		})
	})
}

func (g *DiskGuard) writeGrown(ctx context.Context, inst *domain.DatabaseInstance, grown *unstructured.Unstructured, size string, down bool) error {
	if err := g.projects.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, grown); err != nil {
		return fmt.Errorf("write the cluster: %w", err)
	}
	if !down {
		return nil
	}
	return g.projects.k8sClient.GrowClusterVolumes(ctx, inst.Namespace, grown.GetName(), size)
}

// down is a database the operator has stopped on its full disk. Nothing can be read from it, so it gets
// its gigabyte, if it still has it coming, and its volumes are grown; a person is told either way.
func (g *DiskGuard) down(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
	g.staffAlert(ctx, staffDownMetric, inst, true, "Project %s: its database is down on a full disk")
	state, err := g.rescueOf(ctx, inst)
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
	size, err := k8s.ClusterStorageSize(cluster)
	if err != nil {
		return err
	}
	return g.projects.k8sClient.GrowClusterVolumes(ctx, inst.Namespace, cluster.GetName(), size.String())
}

// rescued says the project's recorded disk is the Free disk with the extra gigabyte.
func rescued(inst *domain.DatabaseInstance) bool {
	if inst.Tier != domain.Free {
		return false
	}
	plan, err := config.GetTierConfig(inst.Tier)
	if err != nil {
		return false
	}
	want, wantErr := rescueDisk(plan)
	recorded, recordedErr := resource.ParseQuantity(inst.StorageSize)
	return wantErr == nil && recordedErr == nil && recorded.Cmp(want) == 0
}
