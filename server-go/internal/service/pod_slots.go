package service

import (
	"context"
	"errors"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// ErrNoPodSlots refuses work the nodes' pod limit cannot take. Without the
// check the pods sit Pending with "Too many pods" and nobody is told (EXC-747).
// The numbers go to the log only.
var ErrNoPodSlots = errors.New(domain.MsgNoRoom)

const (
	// projectSidecarPods are the pods every project runs beside its database
	// instances: the CDC watcher and the function runtime.
	projectSidecarPods = 2
	// resumeSidecarPods are those a resume starts again: a pause stops the
	// database and the watcher, and leaves the function runtime running.
	resumeSidecarPods = 1
)

// PodSlotReader reads the nodes' pod slots.
type PodSlotReader interface {
	GetClusterCapacity(ctx context.Context) (k8s.ClusterCapacity, error)
}

// SetPodSlots makes a resume check that the database's pods have slots to start in.
func (s *PauseService) SetPodSlots(source PodSlotReader) { s.podSlots = source }

// requirePodSlotsToResume refuses a resume with no slot for the database's
// instances and watcher. It checks only a project whose workload is stopped:
// one already RESUMING, retried after a stall, has its pods, and refusing it
// for the slots they hold would leave it half resumed for ever. A capacity
// read that fails does not refuse; the resume itself reports what then happens.
// Resumes under way count with the pods the cluster does not show yet; the returned func ends this one's part.
func (s *PauseService) requirePodSlotsToResume(ctx context.Context, inst *domain.DatabaseInstance) (func(), error) {
	if s.podSlots == nil || inst.DeploymentMode != domain.ModeK8s || inst.Status == string(domain.StatusResuming) {
		return func() {}, nil
	}
	instances := 1
	if tier, err := config.GetTierConfig(inst.Tier); err == nil {
		instances = max(tier.Instances, 1)
	}
	if inst.Copies != nil {
		// What the database runs is what it needs slots for, not what its plan offers (EXC-952).
		instances = max(*inst.Copies, 1)
	}
	need := int64(instances + resumeSidecarPods)
	order := s.room.enter(inst.Namespace, need)
	leave := func() { s.room.leave(order) }
	capacity, err := s.podSlots.GetClusterCapacity(ctx)
	if err != nil {
		log.Printf("resume %s: pod slots unknown: %v", inst.ProjectID, err)
		return leave, nil
	}
	if err := requirePodSlots(capacity, need+s.room.ahead(order, capacity), "resume of "+inst.ProjectID); err != nil {
		leave()
		return nil, err
	}
	return leave, nil
}

// requirePodSlots refuses when the nodes report a pod limit and fewer than
// count slots are free. A cluster that reports none is not refused.
func requirePodSlots(capacity k8s.ClusterCapacity, count int64, who string) error {
	if count <= 0 || !capacity.PodSlotsKnown() || capacity.FreePods() >= count {
		return nil
	}
	log.Printf("INFO: %s refused (pod slots): need=%d free=%d pods=%d allocatable=%d",
		who, count, capacity.FreePods(), capacity.Pods, capacity.AllocatablePods)
	return ErrNoPodSlots
}
