package warmpool

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

var (
	// ErrWrongNode refuses to wake a database away from the server holding its
	// local disk: a one-copy database wakes only there (owner, 12-12).
	ErrWrongNode = errors.New("warmpool: the disk is on another server")
	// ErrDiskInUse refuses a disk another pod mounts: two postmasters on one data
	// directory corrupt it, and Kubernetes lets two pods share a ReadWriteOnce claim.
	ErrDiskInUse = errors.New("warmpool: another pod mounts the disk")
	// ErrNotMounted refuses a target pod that does not hold the disk.
	ErrNotMounted = errors.New("warmpool: the target pod does not mount the disk")
	// ErrNotLocal is a disk without a single server to wake on.
	ErrNotLocal = errors.New("warmpool: the disk is not pinned to one server")
)

// Target is the pod a database wakes in: its own CNPG instance pod, on a node.
type Target struct {
	Node      string
	Namespace string
	Pod       string
}

// Attacher gives a sleeping database's disk to the pod that will run Postgres on
// it, and takes it back when the database sleeps. Callers hold the disk's lease
// for both. Local disks are the only kind today; a network disk (NVMe over TCP,
// EXC-997) implements the same two calls.
type Attacher interface {
	Attach(ctx context.Context, lease Lease, target Target) error
	Detach(ctx context.Context, lease Lease, target Target) error
}

// DiskInspector reads where a disk is and which pods mount it.
type DiskInspector interface {
	// DiskNode is the server holding the disk, or ErrNotLocal.
	DiskNode(ctx context.Context, disk DiskID) (string, error)
	// DiskPods are the pods that mount the disk and have not finished.
	DiskPods(ctx context.Context, disk DiskID) ([]string, error)
}

// LocalDisk is the Attacher for a disk on the server's own storage. Kubernetes
// mounts it into the CNPG instance pod when that pod starts, so attaching moves
// nothing: it proves the disk is on the target's server and mounted in the target
// pod and nowhere else, at the moment it reads. A pod can still mount the claim
// right after, so a wake attaches again just before it lifts the fence, and new
// serverless claims are ReadWriteOncePod, which the scheduler enforces.
type LocalDisk struct {
	inspector DiskInspector
	guard     LeaseGuard
}

var _ Attacher = (*LocalDisk)(nil)

// NewLocalDisk returns the local-disk Attacher.
func NewLocalDisk(inspector DiskInspector, guard LeaseGuard) (*LocalDisk, error) {
	if inspector == nil || guard == nil {
		return nil, errors.New("warmpool: a disk inspector and a lease guard are both required")
	}
	return &LocalDisk{inspector: inspector, guard: guard}, nil
}

// Attach refuses unless the lease is live, the disk is on the target's server
// and the target pod is the only pod mounting it.
func (l *LocalDisk) Attach(ctx context.Context, lease Lease, target Target) error {
	if err := validTarget(lease.Disk, target); err != nil {
		return err
	}
	if _, err := l.guard.Guard(ctx, lease); err != nil {
		return err
	}
	node, err := l.inspector.DiskNode(ctx, lease.Disk)
	if err != nil {
		return fmt.Errorf("find %s: %w", lease.Disk.Key(), err)
	}
	if node != target.Node {
		return fmt.Errorf("%w: %s is on %s, not %s", ErrWrongNode, lease.Disk.Key(), node, target.Node)
	}
	pods, err := l.inspector.DiskPods(ctx, lease.Disk)
	if err != nil {
		return fmt.Errorf("list pods on %s: %w", lease.Disk.Key(), err)
	}
	return onlyPodOnDisk(lease.Disk, target.Pod, pods)
}

// Detach has nothing to unmount on a local disk: the fence stops Postgres and the
// disk stays with its pod. It still needs the live lease, like every disk step.
func (l *LocalDisk) Detach(ctx context.Context, lease Lease, target Target) error {
	if err := validTarget(lease.Disk, target); err != nil {
		return err
	}
	_, err := l.guard.Guard(ctx, lease)
	return err
}

func onlyPodOnDisk(disk DiskID, want string, pods []string) error {
	for _, pod := range pods {
		if pod != want {
			return fmt.Errorf("%w: %s mounts %s", ErrDiskInUse, pod, disk.Key())
		}
	}
	if !slices.Contains(pods, want) {
		return fmt.Errorf("%w: %s does not mount %s", ErrNotMounted, want, disk.Key())
	}
	return nil
}

func validTarget(disk DiskID, target Target) error {
	if target.Node == "" || target.Pod == "" {
		return fmt.Errorf("%w: a target needs a node and a pod", ErrInvalidDisk)
	}
	if target.Namespace != disk.Namespace {
		return fmt.Errorf("%w: pod in %q cannot mount a claim in %q", ErrInvalidDisk, target.Namespace, disk.Namespace)
	}
	return nil
}
