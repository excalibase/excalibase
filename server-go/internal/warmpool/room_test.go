package warmpool

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

type roomCapacity struct {
	nodes []k8s.NodeCapacity
	err   error
	reads int
}

// GetNodeCapacity is the only read the room check makes: one server.
func (f *roomCapacity) GetNodeCapacity(_ context.Context, name string) (k8s.NodeCapacity, error) {
	f.reads++
	for _, node := range f.nodes {
		if node.Name == name {
			return node, f.err
		}
	}
	return k8s.NodeCapacity{}, errors.Join(errors.New("no such server"), f.err)
}

type diskNodes map[DiskID]string

func (d diskNodes) DiskNode(_ context.Context, disk DiskID) (string, error) {
	node, ok := d[disk]
	if !ok {
		return "", ErrNotLocal
	}
	return node, nil
}

func (diskNodes) DiskPods(context.Context, DiskID) ([]string, error) { return nil, nil }

// node with 4000m / 8 GiB allocatable and the given requests already placed.
func roomNode(name string, cpu, mem int64) k8s.NodeCapacity {
	return k8s.NodeCapacity{Name: name, AllocatableCPUMilli: 4000, AllocatableMemBytes: 8192 * mib, RequestedCPUMilli: cpu, RequestedMemBytes: mem}
}

func newTestRoom(t *testing.T, capacity *roomCapacity, headroom int) *Room {
	t.Helper()
	room, err := NewRoom(capacity, diskNodes{testDatabase().Disk(): testNode}, headroom)
	if err != nil {
		t.Fatal(err)
	}
	return room
}

var warmPod = PodState{Exists: true, Running: true, Node: testNode, Allocated: warmSize, Requested: warmSize, Settled: true}

// A warm pod already holds its warm size; the wake adds the rest of its sold size.
func TestRoom_AWarmWakeNeedsOnlyItsGrowth(t *testing.T) {
	need := soldSize.CPUMilli - warmSize.CPUMilli
	room := newTestRoom(t, &roomCapacity{nodes: []k8s.NodeCapacity{roomNode(testNode, 4000-need, 0)}}, 0)
	release, err := room.Reserve(context.Background(), testDatabase(), warmPod)
	if err != nil {
		t.Fatalf("exactly enough room refused: %v", err)
	}
	release()
	room = newTestRoom(t, &roomCapacity{nodes: []k8s.NodeCapacity{roomNode(testNode, 4000-need+1, 0)}}, 0)
	if _, err := room.Reserve(context.Background(), testDatabase(), warmPod); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("one millicore short: %v", err)
	}
}

// A cold database has no pod: the wake needs its whole sold size on the server
// holding its disk.
func TestRoom_AColdWakeNeedsItsWholeSoldSizeOnItsDisksServer(t *testing.T) {
	full := 8192*mib - soldSize.MemBytes
	capacity := &roomCapacity{nodes: []k8s.NodeCapacity{roomNode("elsewhere", 0, 0), roomNode(testNode, 0, full+1)}}
	if _, err := newTestRoom(t, capacity, 0).Reserve(context.Background(), testDatabase(), PodState{}); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("a full disk server with room elsewhere: %v", err)
	}
	capacity.nodes[1] = roomNode(testNode, 0, full)
	release, err := newTestRoom(t, capacity, 0).Reserve(context.Background(), testDatabase(), PodState{})
	if err != nil {
		t.Fatal(err)
	}
	release()
}

// Admission's headroom is kept: room inside it is not room.
func TestRoom_KeepsTheHeadroom(t *testing.T) {
	capacity := &roomCapacity{nodes: []k8s.NodeCapacity{roomNode(testNode, 3500, 0)}}
	if _, err := newTestRoom(t, capacity, 10).Reserve(context.Background(), testDatabase(), PodState{}); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("a wake took the headroom: %v", err)
	}
}

func TestRoom_RefusesWhatItCannotRead(t *testing.T) {
	failed := errors.New("api down")
	if _, err := newTestRoom(t, &roomCapacity{err: failed}, 0).Reserve(context.Background(), testDatabase(), warmPod); !errors.Is(err, failed) {
		t.Fatalf("capacity error: %v", err)
	}
	if _, err := newTestRoom(t, &roomCapacity{}, 0).Reserve(context.Background(), testDatabase(), warmPod); err == nil || errors.Is(err, ErrNoRoom) {
		t.Fatalf("a server missing from the capacity: %v", err)
	}
	other := testDatabase()
	other.Pod = "other-1"
	if _, err := newTestRoom(t, &roomCapacity{nodes: []k8s.NodeCapacity{roomNode(testNode, 0, 0)}}, 0).Reserve(context.Background(), other, PodState{}); !errors.Is(err, ErrNotLocal) {
		t.Fatalf("a disk with no server: %v", err)
	}
}

// Two wakes on one server cannot both pass one reading: the second waits until
// the first has grown (released), then reads again.
func TestRoom_WakesOnOneServerTakeTurns(t *testing.T) {
	capacity := &roomCapacity{nodes: []k8s.NodeCapacity{roomNode(testNode, 0, 0)}}
	room := newTestRoom(t, capacity, 0)
	release, err := room.Reserve(context.Background(), testDatabase(), warmPod)
	if err != nil {
		t.Fatal(err)
	}
	waiting, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := room.Reserve(waiting, testDatabase(), warmPod); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a second wake on the server did not wait: %v", err)
	}
	release()
	second, err := room.Reserve(context.Background(), testDatabase(), warmPod)
	if err != nil {
		t.Fatal(err)
	}
	second()
	if capacity.reads != 2 {
		t.Fatalf("capacity read %d times, want once per wake that got its turn", capacity.reads)
	}
}

// A wake turned away gives its turn back, so the next one is not stuck behind it.
func TestRoom_AWakeTurnedAwayGivesItsTurnBack(t *testing.T) {
	room := newTestRoom(t, &roomCapacity{nodes: []k8s.NodeCapacity{roomNode(testNode, 4000, 0)}}, 0)
	for range 2 {
		waiting, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := room.Reserve(waiting, testDatabase(), warmPod)
		cancel()
		if !errors.Is(err, ErrNoRoom) {
			t.Fatalf("got %v, want ErrNoRoom both times", err)
		}
	}
}
