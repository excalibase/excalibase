package warmpool

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	gib  = int64(1) << 30
	mib  = int64(1) << 20
	base = "2026-12-12T00:00:00Z"
)

var testPolicy = Policy{WarmCPUMilli: 20, WarmMemBytes: 128 * mib, WakeSlots: 1, ReservePods: 2}

func at(minutes int) time.Time {
	start, _ := time.Parse(time.RFC3339, base)
	return start.Add(time.Duration(minutes) * time.Minute)
}

func sleeper(n int, warm bool, idleSince time.Time) Sleeper {
	return Sleeper{
		Disk:     DiskID{Namespace: fmt.Sprintf("proj-%d", n), PVC: fmt.Sprintf("proj-%d-postgres-1", n)},
		Node:     testNode,
		CPUMilli: 500, MemBytes: 512 * mib,
		Warm: warm, IdleSince: idleSince,
	}
}

func node(cpuMilli, memBytes, requestedCPU, requestedMem int64) k8s.NodeCapacity {
	return k8s.NodeCapacity{
		Name: testNode, AllocatableCPUMilli: cpuMilli, AllocatableMemBytes: memBytes,
		RequestedCPUMilli: requestedCPU, RequestedMemBytes: requestedMem,
		AllocatablePods: 200, Pods: 20,
	}
}

func keys(disks []DiskID) []string {
	out := make([]string, 0, len(disks))
	for _, disk := range disks {
		out = append(out, disk.PVC)
	}
	slices.Sort(out)
	return out
}

func TestPlanWarmsTheMostRecentlyActiveFirst(t *testing.T) {
	// 2 CPU / 2 GiB free; each new warm pod is created at its sold size (500m / 512Mi)
	// before it shrinks, and one wake's growth stays free.
	sleepers := []Sleeper{sleeper(1, false, at(1)), sleeper(2, false, at(30)), sleeper(3, false, at(20))}
	plan, err := PlanNode(node(2000, 2*gib, 0, 0), sleepers, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, disk := range plan.Warm {
		order = append(order, disk.PVC)
	}
	if want := []string{"proj-2-postgres-1", "proj-3-postgres-1", "proj-1-postgres-1"}; !slices.Equal(order, want) {
		t.Fatalf("warm %v, want %v", order, want)
	}
}

// What awake databases hold is never planned away: with the node full of awake
// databases nothing is warmed, and the warm pods already there are cooled.
func TestPlanNeverTakesCapacityAwakeDatabasesHold(t *testing.T) {
	warmFootprintCPU, warmFootprintMem := testPolicy.WarmCPUMilli, testPolicy.WarmMemBytes
	full := node(4000, 4*gib, 4000+warmFootprintCPU, 4*gib+warmFootprintMem)
	plan, err := PlanNode(full, []Sleeper{sleeper(1, true, at(5)), sleeper(2, false, at(9))}, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Warm) != 0 || len(plan.Keep) != 0 {
		t.Fatalf("warmed into awake capacity: %+v", plan)
	}
	if got := keys(plan.Cool); !slices.Equal(got, []string{"proj-1-postgres-1"}) {
		t.Fatalf("cool %v", got)
	}
}

// Room for one wake to grow back to its sold size is always kept.
func TestPlanKeepsRoomForAWakeToGrow(t *testing.T) {
	// 1000m free: a new warm pod needs 500m while CNPG creates it, and the cold
	// one left behind needs its full 500m to wake; a second warm pod would need 1500m.
	plan, err := PlanNode(node(1000, 8*gib, 0, 0), []Sleeper{sleeper(1, false, at(1)), sleeper(2, false, at(2))}, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(plan.Warm); !slices.Equal(got, []string{"proj-2-postgres-1"}) {
		t.Fatalf("warm %v", got)
	}
	tight, err := PlanNode(node(979, 8*gib, 0, 0), []Sleeper{sleeper(1, false, at(1))}, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if len(tight.Warm) != 0 {
		t.Fatalf("warmed without room to wake: %+v", tight)
	}
}

// A warm pod that already exists costs only its shrunk size; one still to be made
// needs its full size while CNPG creates it.
func TestPlanCountsAnExistingWarmPodAtItsShrunkSize(t *testing.T) {
	// Requested includes the existing warm pod's 20m / 128Mi.
	capacity := node(1000, 8*gib, 20, 128*mib)
	plan, err := PlanNode(capacity, []Sleeper{sleeper(1, true, at(1)), sleeper(2, true, at(2))}, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(plan.Keep); !slices.Equal(got, []string{"proj-1-postgres-1", "proj-2-postgres-1"}) {
		t.Fatalf("keep %v, cool %v", got, keys(plan.Cool))
	}
}

func TestPlanLeavesPodSlotsForAlwaysOnWork(t *testing.T) {
	capacity := node(64000, 64*gib, 0, 0)
	capacity.AllocatablePods, capacity.Pods = 10, 7
	sleepers := []Sleeper{sleeper(1, false, at(1)), sleeper(2, false, at(2)), sleeper(3, false, at(3))}
	plan, err := PlanNode(capacity, sleepers, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(plan.Warm); !slices.Equal(got, []string{"proj-3-postgres-1"}) {
		t.Fatalf("warm %v", got)
	}
}

func TestPlanCoolsTheLeastRecentWhenRoomShrinks(t *testing.T) {
	capacity := node(1000, 8*gib, 40, 256*mib)
	plan, err := PlanNode(capacity, []Sleeper{sleeper(1, true, at(1)), sleeper(2, true, at(2))}, Policy{WarmCPUMilli: 20, WarmMemBytes: 128 * mib, WakeSlots: 2})
	if err != nil {
		t.Fatal(err)
	}
	// Two wakes growing at once need 960m; with both warm (40m) that is 1000m, so both fit.
	if len(plan.Keep) != 2 {
		t.Fatalf("keep %v cool %v", keys(plan.Keep), keys(plan.Cool))
	}
	// With one wake slot, both warm need 40m + 480m. A smaller proj-1 left cold needs only
	// its 300m to wake, so on 510m the plan keeps proj-2 and cools the least recent.
	small := sleeper(1, true, at(1))
	small.CPUMilli = 300
	smaller := node(510, 8*gib, 40, 256*mib)
	plan, err = PlanNode(smaller, []Sleeper{small, sleeper(2, true, at(2))}, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(plan.Cool); !slices.Equal(got, []string{"proj-1-postgres-1"}) {
		t.Fatalf("cool %v keep %v", got, keys(plan.Keep))
	}
}

func TestPlanIgnoresDatabasesOnOtherServers(t *testing.T) {
	elsewhere := sleeper(1, true, at(1))
	elsewhere.Node = "node-b"
	plan, err := PlanNode(node(8000, 8*gib, 0, 0), []Sleeper{elsewhere}, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Warm)+len(plan.Keep)+len(plan.Cool) != 0 {
		t.Fatalf("planned another server's database: %+v", plan)
	}
}

func TestPlanAppliesTheHeadroomBuffer(t *testing.T) {
	policy := testPolicy
	policy.HeadroomPercent = 50
	// 2000m is 1000m after the 50% buffer: one new pod (500m) plus the other's cold wake (500m).
	plan, err := PlanNode(node(2000, 64*gib, 0, 0), []Sleeper{sleeper(1, false, at(1)), sleeper(2, false, at(2))}, policy)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Warm) != 1 {
		t.Fatalf("warm %v", keys(plan.Warm))
	}
}

func TestPlanBreaksTiesByDisk(t *testing.T) {
	sleepers := []Sleeper{sleeper(2, false, at(1)), sleeper(1, false, at(1))}
	plan, err := PlanNode(node(1000, 8*gib, 0, 0), sleepers, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(plan.Warm); !slices.Equal(got, []string{"proj-1-postgres-1"}) {
		t.Fatalf("warm %v", got)
	}
}

func TestPlanRefusesABadPolicy(t *testing.T) {
	for _, policy := range []Policy{
		{WarmCPUMilli: 20, WarmMemBytes: mib, WakeSlots: 0},
		{WarmCPUMilli: -1, WarmMemBytes: mib, WakeSlots: 1},
		{WarmCPUMilli: 20, WarmMemBytes: 0, WakeSlots: 1},
		{WarmCPUMilli: 20, WarmMemBytes: mib, WakeSlots: 1, HeadroomPercent: 100},
		{WarmCPUMilli: 20, WarmMemBytes: mib, WakeSlots: 1, ReservePods: -1},
	} {
		if _, err := PlanNode(node(1000, gib, 0, 0), nil, policy); err == nil {
			t.Errorf("accepted %+v", policy)
		}
	}
}

func TestPlanRefusesASleeperWithoutASize(t *testing.T) {
	bad := sleeper(1, false, at(1))
	bad.MemBytes = 0
	if _, err := PlanNode(node(1000, gib, 0, 0), []Sleeper{bad}, testPolicy); err == nil {
		t.Fatal("a database without a sold size was planned")
	}
}

func TestPlanCountsMemoryAsWellAsCPU(t *testing.T) {
	// Plenty of CPU, but 895 MiB of memory: a new pod needs 512Mi to be created plus 384Mi to grow.
	plan, err := PlanNode(node(64000, 895*mib, 0, 0), []Sleeper{sleeper(1, false, at(1))}, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Warm) != 0 {
		t.Fatalf("warmed past the memory left: %v", keys(plan.Warm))
	}
}

// The node's pod count includes the warm pods themselves; they are the pool's own slots.
func TestPlanCountsTheWarmPodsOwnSlotsAsThePools(t *testing.T) {
	capacity := node(64000, 64*gib, 40, 256*mib)
	capacity.AllocatablePods, capacity.Pods = 10, 10
	plan, err := PlanNode(capacity, []Sleeper{sleeper(1, true, at(1)), sleeper(2, true, at(2))}, Policy{WarmCPUMilli: 20, WarmMemBytes: 128 * mib, WakeSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Keep) != 2 || len(plan.Cool) != 0 {
		t.Fatalf("keep %v cool %v", keys(plan.Keep), keys(plan.Cool))
	}
}

// A database sold smaller than the warm size is warm at its sold size.
func TestPlanNeverCountsAWarmPodAboveItsSoldSize(t *testing.T) {
	small := func(n int) Sleeper {
		s := sleeper(n, false, at(n))
		s.CPUMilli, s.MemBytes = 10, 64*mib
		return s
	}
	plan, err := PlanNode(node(64000, 128*mib, 0, 0), []Sleeper{small(1), small(2)}, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Warm) != 2 {
		t.Fatalf("warm %v", keys(plan.Warm))
	}
}

// Every pod still to be made is created at its sold size, all at once: their
// creation costs add up, they are not checked one at a time (review of PR 1001).
func TestPlanAddsUpTheCreationOfEveryNewWarmPod(t *testing.T) {
	sleepers := []Sleeper{sleeper(1, false, at(1)), sleeper(2, false, at(2)), sleeper(3, false, at(3))}
	plan, err := PlanNode(node(1200, 8*gib, 0, 0), sleepers, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(plan.Warm); !slices.Equal(got, []string{"proj-3-postgres-1"}) {
		t.Fatalf("warm %v: three pods created at 500m each do not fit in 1200m", got)
	}
}

// A database that stays cold wakes at its full sold size and only on this
// server, so the room for that is kept before any warm pod is placed.
func TestPlanKeepsRoomForAColdDatabaseToWake(t *testing.T) {
	big := sleeper(99, false, at(0))
	big.CPUMilli, big.MemBytes = 4000, 4*gib
	sleepers := []Sleeper{big}
	for n := 1; n <= 20; n++ {
		sleepers = append(sleepers, sleeper(n, false, at(n)))
	}
	plan, err := PlanNode(node(6000, 64*gib, 0, 0), sleepers, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	warmed := int64(len(plan.Warm))
	if slices.Contains(plan.Warm, big.Disk) {
		t.Fatalf("the big database was warmed ahead of more recent ones: %+v", plan.Warm)
	}
	// While they are created each new pod holds 500m; the big one still needs 4000m to wake.
	if warmed == 0 || warmed*500+4000 > 6000 {
		t.Fatalf("warmed %d: the 4-CPU sleeper cannot wake beside them", warmed)
	}
}
