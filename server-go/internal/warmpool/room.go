package warmpool

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// ErrNoRoom is a wake the database's server has no room for: growing it would
// take from what awake databases were sold. The caller waits and asks again.
var ErrNoRoom = errors.New("warmpool: the server has no room to wake the database at its sold size")

// NodeCapacityReader reads what one server has and what is requested on it.
type NodeCapacityReader interface {
	GetNodeCapacity(ctx context.Context, name string) (k8s.NodeCapacity, error)
}

// Room checks, before a wake grows anything, that the server holding the disk
// has room for what the wake adds: the sold size less what the pod holds now
// (all of it for a cold database), within the admission headroom (EXC-995).
// Wakes on one server take turns, so two cannot pass one reading; the kubelet's
// resize admission is the guard across replicas.
type Room struct {
	capacity NodeCapacityReader
	disks    DiskInspector
	headroom int
	mu       sync.Mutex
	turns    map[string]chan struct{}
}

// NewRoom returns the room check.
func NewRoom(capacity NodeCapacityReader, disks DiskInspector, headroomPercent int) (*Room, error) {
	if capacity == nil || disks == nil {
		return nil, errors.New("warmpool: the room check needs capacity and the disks' servers")
	}
	if headroomPercent < 0 || headroomPercent >= 100 {
		return nil, errors.New("warmpool: headroom must be 0-99 percent")
	}
	return &Room{capacity: capacity, disks: disks, headroom: headroomPercent, turns: map[string]chan struct{}{}}, nil
}

// Reserve takes the server's turn and checks its room for the wake. The caller
// releases the turn once the kubelet applied the sold size, or the wake failed.
func (r *Room) Reserve(ctx context.Context, db Database, pod PodState) (func(), error) {
	node := pod.Node
	if node == "" {
		var err error
		if node, err = r.disks.DiskNode(ctx, db.Disk()); err != nil {
			return nil, err
		}
	}
	release, err := r.turn(ctx, node)
	if err != nil {
		return nil, err
	}
	if err := r.check(ctx, node, wakeNeed(db, pod)); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// wakeNeed is what the wake adds to the server's requests; a pod that does not
// exist requests nothing, so a cold database needs its whole sold size.
func wakeNeed(db Database, pod PodState) Size {
	return Size{CPUMilli: max(0, db.Sold.CPUMilli-pod.Requested.CPUMilli), MemBytes: max(0, db.Sold.MemBytes-pod.Requested.MemBytes)}
}

func (r *Room) check(ctx context.Context, node string, need Size) error {
	n, err := r.capacity.GetNodeCapacity(ctx, node)
	if err != nil {
		return fmt.Errorf("read the room on %s: %w", node, err)
	}
	usable := k8s.ClusterCapacity{
		AllocatableCPUMilli: n.AllocatableCPUMilli, AllocatableMemBytes: n.AllocatableMemBytes,
		RequestedCPUMilli: n.RequestedCPUMilli, RequestedMemBytes: n.RequestedMemBytes, HeadroomPercent: r.headroom,
	}
	if need.CPUMilli > usable.FreeCPUMilli() || need.MemBytes > usable.FreeMemBytes() {
		return fmt.Errorf("%w: %s needs %dm and %d bytes", ErrNoRoom, node, need.CPUMilli, need.MemBytes)
	}
	return nil
}

// turn waits for the server's turn, or for ctx.
func (r *Room) turn(ctx context.Context, node string) (func(), error) {
	r.mu.Lock()
	turn, ok := r.turns[node]
	if !ok {
		turn = make(chan struct{}, 1)
		r.turns[node] = turn
	}
	r.mu.Unlock()
	select {
	case turn <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-turn }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
