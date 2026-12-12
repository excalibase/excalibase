package warmpool

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Sleeper is a sleeping serverless database on the server that holds its disk.
type Sleeper struct {
	Disk DiskID
	Node string
	// CPUMilli and MemBytes are the size it was sold: what its pod must hold awake.
	CPUMilli int64
	MemBytes int64
	// Warm is whether its fenced pod exists now.
	Warm bool
	// IdleSince is its last activity; the most recently active wake first.
	IdleSince time.Time
}

// Policy sizes the warm pool on a server.
type Policy struct {
	// WarmCPUMilli and WarmMemBytes are what a warm pod requests once shrunk.
	WarmCPUMilli int64
	WarmMemBytes int64
	// WakeSlots is how many warm databases may grow back to their sold size at
	// once. Room for that many is kept free, so a wake never waits for capacity
	// and never takes it from an awake database.
	WakeSlots int
	// HeadroomPercent is the buffer admission keeps (k8s.ClusterCapacity).
	HeadroomPercent int
	// ReservePods are pod slots kept for always-on work.
	ReservePods int64
}

// NodePlan is what one server's warm pool should change.
type NodePlan struct {
	Node string
	// Warm are databases to make warm, in order; Keep stay warm; Cool go back to
	// hibernation and give their pod slot and requests back.
	Warm []DiskID
	Keep []DiskID
	Cool []DiskID
}

type resources struct{ cpu, mem int64 }

func (r resources) fits(budget resources) bool { return r.cpu <= budget.cpu && r.mem <= budget.mem }

func (p Policy) validate() error {
	switch {
	case p.WakeSlots < 1:
		return errors.New("warmpool: at least one wake slot is required")
	case p.WarmCPUMilli < 0 || p.WarmMemBytes <= 0:
		return errors.New("warmpool: a warm pod needs a memory request and no negative CPU")
	case p.HeadroomPercent < 0 || p.HeadroomPercent >= 100:
		return errors.New("warmpool: headroom must be 0-99 percent")
	case p.ReservePods < 0:
		return errors.New("warmpool: reserved pod slots cannot be negative")
	}
	return nil
}

// footprint is what the warm pod requests, never more than the database was sold.
func (p Policy) footprint(s Sleeper) resources {
	return resources{cpu: min(p.WarmCPUMilli, s.CPUMilli), mem: min(p.WarmMemBytes, s.MemBytes)}
}

// PlanNode decides which sleeping databases on node stay or become warm. It plans
// only into what awake databases leave free: the warm pods already there are
// taken out of the node's requests first. Candidates are then added, most
// recently active first, while all of these fit at once:
//   - every warm pod's shrunk size;
//   - the creation of every pod still to be made, at its full sold size, because
//     CNPG creates them together and each shrinks only once fenced;
//   - room for WakeSlots wakes: a warm database grows by its growth, and a
//     database left cold (or cooled) needs its full sold size, on this server only.
//
// A database turned away later can need more room to wake than the ones already
// accepted left, so the least recently active warm ones are cooled until the
// whole plan fits.
func PlanNode(node k8s.NodeCapacity, sleepers []Sleeper, policy Policy) (NodePlan, error) {
	if err := policy.validate(); err != nil {
		return NodePlan{}, err
	}
	local, err := sleepersOn(node.Name, sleepers)
	if err != nil {
		return NodePlan{}, err
	}
	budget, podBudget := poolBudget(node, local, policy)
	fits := func(warm, cold []Sleeper) bool {
		return int64(len(warm)) <= podBudget && policy.cost(warm, cold).fits(budget)
	}
	var warm, cold []Sleeper
	for _, candidate := range local {
		if fits(append(slices.Clip(warm), candidate), cold) {
			warm = append(warm, candidate)
			continue
		}
		cold = append(cold, candidate)
	}
	for len(warm) > 0 && !fits(warm, cold) {
		cold = append(cold, warm[len(warm)-1])
		warm = warm[:len(warm)-1]
	}
	plan := NodePlan{Node: node.Name}
	for _, s := range warm {
		plan.addWarm(s)
	}
	for _, s := range cold {
		plan.addCold(s)
	}
	return plan, nil
}

// cost is what the pool needs with warm kept warm and cold left to wake at full size.
func (p Policy) cost(warm, cold []Sleeper) resources {
	var need, wake resources
	for _, s := range warm {
		fp := p.footprint(s)
		growth := resources{cpu: s.CPUMilli - fp.cpu, mem: s.MemBytes - fp.mem}
		need = need.plus(fp)
		if !s.Warm {
			need = need.plus(growth)
		}
		wake = larger(wake, growth)
	}
	for _, s := range cold {
		wake = larger(wake, resources{cpu: s.CPUMilli, mem: s.MemBytes})
	}
	slots := int64(p.WakeSlots)
	return need.plus(resources{cpu: slots * wake.cpu, mem: slots * wake.mem})
}

func (r resources) plus(o resources) resources {
	return resources{cpu: r.cpu + o.cpu, mem: r.mem + o.mem}
}

func larger(a, b resources) resources {
	return resources{cpu: max(a.cpu, b.cpu), mem: max(a.mem, b.mem)}
}

func (n *NodePlan) addWarm(s Sleeper) {
	if s.Warm {
		n.Keep = append(n.Keep, s.Disk)
		return
	}
	n.Warm = append(n.Warm, s.Disk)
}

func (n *NodePlan) addCold(s Sleeper) {
	if s.Warm {
		n.Cool = append(n.Cool, s.Disk)
	}
}

// poolBudget is what the node leaves for the warm pool: usable capacity and pod
// slots less everything but the pool's own warm pods.
func poolBudget(node k8s.NodeCapacity, local []Sleeper, policy Policy) (resources, int64) {
	var held resources
	var warmPods int64
	for _, s := range local {
		if s.Warm {
			fp := policy.footprint(s)
			held = resources{cpu: held.cpu + fp.cpu, mem: held.mem + fp.mem}
			warmPods++
		}
	}
	usable := k8s.ClusterCapacity{
		AllocatableCPUMilli: node.AllocatableCPUMilli, AllocatableMemBytes: node.AllocatableMemBytes,
		RequestedCPUMilli: node.RequestedCPUMilli - held.cpu, RequestedMemBytes: node.RequestedMemBytes - held.mem,
		HeadroomPercent: policy.HeadroomPercent,
	}
	budget := resources{cpu: usable.FreeCPUMilli(), mem: usable.FreeMemBytes()}
	podBudget := int64(len(local))
	if node.AllocatablePods > 0 {
		podBudget = node.AllocatablePods - (node.Pods - warmPods) - policy.ReservePods
	}
	return budget, podBudget
}

// sleepersOn returns the node's sleepers, most recently active first.
func sleepersOn(nodeName string, sleepers []Sleeper) ([]Sleeper, error) {
	var local []Sleeper
	for _, s := range sleepers {
		if s.Node != nodeName {
			continue
		}
		if s.CPUMilli <= 0 || s.MemBytes <= 0 {
			return nil, fmt.Errorf("warmpool: %s has no sold size", s.Disk.Key())
		}
		local = append(local, s)
	}
	slices.SortFunc(local, func(a, b Sleeper) int {
		if byTime := b.IdleSince.Compare(a.IdleSince); byTime != 0 {
			return byTime
		}
		return strings.Compare(a.Disk.Key(), b.Disk.Key())
	})
	return local, nil
}
