package service

import (
	"context"
	"errors"
	"log"
	"time"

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

// SetPodSlots makes a resume check that the database's pods have slots to start in. lock keeps every other resume out,
// on all servers, from the count until RESUMING is written; nil does so in this process alone.
func (s *PauseService) SetPodSlots(source PodSlotReader, lock func(ctx context.Context, key string) (func(), error)) {
	s.podSlots = source
	if lock != nil {
		s.roomLock = lock
	}
}

const (
	// roomLockKey is a wire format: servers keep one another out only while they agree on it.
	roomLockKey = "pod-room"
	// roomLockWait bounds the wait for the count of others, roomReadLimit the cluster's answer. Past either the
	// resume goes on, as it does when the slots cannot be read.
	roomLockWait, roomReadLimit = 10 * time.Second, 5 * time.Second
	// resumeHoldsRoom is how long a resume may take to show its pods. One older, or failed, keeps no place: it
	// would keep the others out for ever.
	resumeHoldsRoom = 10 * time.Minute
)

// processRoomLock is the lock of a server that is alone.
func processRoomLock() func(context.Context, string) (func(), error) {
	one := make(chan struct{}, 1)
	return func(ctx context.Context, _ string) (func(), error) {
		if err := enter(ctx, one); err != nil {
			return nil, err
		}
		return func() { <-one }, nil
	}
}

// requirePodSlotsToResume refuses a resume with no slot for the database's
// instances and watcher. It checks only a project whose workload is stopped:
// one already RESUMING, retried after a stall, has its pods, and refusing it
// for the slots they hold would leave it half resumed for ever. A capacity
// read that fails does not refuse; the resume itself reports what then happens.
// The caller calls written once RESUMING is on the row: from then on the row keeps the place for every server.
func (s *PauseService) requirePodSlotsToResume(ctx context.Context, inst *domain.DatabaseInstance) (written func(), err error) {
	written = func() {
		// No lock was taken, so there is none to let go.
	}
	if s.podSlots == nil || inst.DeploymentMode != domain.ModeK8s || inst.Status == string(domain.StatusResuming) {
		return written, nil
	}
	waiting, stop := context.WithTimeout(ctx, roomLockWait)
	defer stop()
	if release, err := s.roomLock(waiting, roomLockKey); err != nil {
		log.Printf("WARN: resume %s: counted without the lock: %v", inst.ProjectID, err)
	} else {
		written = release
	}
	reading, done := context.WithTimeout(ctx, roomReadLimit)
	defer done()
	capacity, err := s.podSlots.GetClusterCapacity(reading)
	if err != nil {
		log.Printf("resume %s: pod slots unknown: %v", inst.ProjectID, err)
		return written, nil
	}
	if err := requirePodSlots(capacity, podsToResume(inst)+s.podsOfOtherResumes(inst.ProjectID, capacity), "resume of "+inst.ProjectID); err != nil {
		written()
		return nil, err
	}
	return written, nil
}

// podsToResume is what the database runs, not what its plan offers (EXC-952), and the watcher.
func podsToResume(inst *domain.DatabaseInstance) int64 {
	instances := 1
	if tier, err := config.GetTierConfig(inst.Tier); err == nil {
		instances = tier.Instances
	}
	if inst.Copies != nil {
		instances = *inst.Copies
	}
	return int64(max(instances, 1) + resumeSidecarPods)
}

// podsOfOtherResumes is what the resumes under way, on any server, still have to start.
func (s *PauseService) podsOfOtherResumes(projectID string, capacity k8s.ClusterCapacity) int64 {
	rows, err := s.instances.FindAll()
	if err != nil {
		log.Printf("resume %s: other resumes unknown: %v", projectID, err)
		return 0
	}
	var missing int64
	for _, o := range rows {
		if o.ProjectID == projectID || o.Status != string(domain.StatusResuming) || o.DeploymentMode != domain.ModeK8s ||
			o.FailureReason != "" || o.UpdatedAt == nil || time.Since(o.UpdatedAt.Time) > resumeHoldsRoom {
			continue
		}
		missing += max(0, podsToResume(o)-capacity.DatabasePodsIn[o.Namespace])
	}
	return missing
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
