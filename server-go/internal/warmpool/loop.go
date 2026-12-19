package warmpool

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Candidate is a sleeping serverless database and where its disk is.
type Candidate struct {
	DB      Database
	Sleeper Sleeper
}

// SleeperSource lists the sleeping serverless databases.
type SleeperSource interface {
	Sleepers(ctx context.Context) ([]Candidate, error)
}

// CapacityReader reads every node's allocatable and requests.
type CapacityReader interface {
	GetClusterCapacity(ctx context.Context) (k8s.ClusterCapacity, error)
}

// Leader says whether this replica runs the loop.
type Leader interface {
	IsLeader(ctx context.Context) (bool, error)
}

// PoolActions are what the loop asks of the pool.
type PoolActions interface {
	Warm(ctx context.Context, db Database) error
	Cool(ctx context.Context, db Database) error
}

// PlanMetrics reports what each pass planned.
type PlanMetrics interface {
	SetWarmPoolPlan(warm, keep, cool, deferred int)
}

// Backoff spaces out retries of a disk whose last action failed: Base, doubling
// per failure, never more than Max.
type Backoff struct {
	Base time.Duration
	Max  time.Duration
}

func (b Backoff) after(failures int) time.Duration {
	wait := b.Base
	for i := 1; i < failures && wait < b.Max; i++ {
		wait *= 2
	}
	return min(wait, b.Max)
}

// LoopConfig is what the loop runs on.
type LoopConfig struct {
	Pool     PoolActions
	Source   SleeperSource
	Capacity CapacityReader
	Leader   Leader
	Policy   Policy
	Backoff  Backoff
	Metrics  PlanMetrics
	Now      func() time.Time
}

// Loop runs the planner on the leading replica and carries out its plan: cool
// first, so the room they give back is there before anything is warmed.
type Loop struct {
	cfg      LoopConfig
	mu       sync.Mutex
	failures map[string]retry
}

type retry struct {
	count int
	next  time.Time
}

// PassReport is what one pass did.
type PassReport struct {
	Led      bool
	Warmed   int
	Cooled   int
	Deferred int
	// Cooling says, for each server that cooled databases, what it had to give them room.
	Cooling []string
	Failed  []error
}

// NewLoop returns the loop.
func NewLoop(cfg LoopConfig) (*Loop, error) {
	if cfg.Pool == nil || cfg.Source == nil || cfg.Capacity == nil || cfg.Leader == nil || cfg.Metrics == nil {
		return nil, errors.New("warmpool: the loop needs a pool, a source, capacity, a leader and metrics")
	}
	if err := cfg.Policy.validate(); err != nil {
		return nil, err
	}
	if cfg.Backoff.Base <= 0 || cfg.Backoff.Max < cfg.Backoff.Base {
		return nil, errors.New("warmpool: the loop needs a backoff base and a max no smaller")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Loop{cfg: cfg, failures: map[string]retry{}}, nil
}

// Start runs a pass now and then every interval, and returns the stop function.
func (l *Loop) Start(ctx context.Context, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			l.logPass(l.Pass(ctx))
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return cancel
}

func (l *Loop) logPass(report PassReport) {
	for _, err := range report.Failed {
		log.Printf("ERROR: serverless warm pool: %v", err)
	}
	for _, note := range report.Cooling {
		log.Printf("serverless warm pool: %s", note)
	}
	if report.Warmed+report.Cooled > 0 {
		log.Printf("serverless warm pool: %d warmed, %d cooled, %d waiting to retry", report.Warmed, report.Cooled, report.Deferred)
	}
}

// coolingNote is the server's room when the plan cooled databases: a warm database goes cold only when the
// requests on the server leave no room for it beside the wake slots, and a cold wake costs seconds more.
func (l *Loop) coolingNote(node k8s.NodeCapacity, plan NodePlan) string {
	return fmt.Sprintf("%s cooled %d of %d warm databases: cpu %dm requested of %dm allocatable, memory %d of %d MiB, pods %d of %d, %d%% headroom, %d wake slots",
		node.Name, len(plan.Cool), len(plan.Cool)+len(plan.Keep), node.RequestedCPUMilli, node.AllocatableCPUMilli,
		node.RequestedMemBytes>>20, node.AllocatableMemBytes>>20, node.Pods, node.AllocatablePods,
		l.cfg.Policy.HeadroomPercent, l.cfg.Policy.WakeSlots)
}

// Pass plans every node and carries the plans out.
func (l *Loop) Pass(ctx context.Context) PassReport {
	var report PassReport
	leading, err := l.cfg.Leader.IsLeader(ctx)
	if err != nil {
		report.Failed = append(report.Failed, fmt.Errorf("leadership: %w", err))
		return report
	}
	if !leading {
		return report
	}
	report.Led = true
	capacity, err := l.cfg.Capacity.GetClusterCapacity(ctx)
	if err != nil {
		report.Failed = append(report.Failed, fmt.Errorf("read capacity: %w", err))
		return report
	}
	candidates, err := l.cfg.Source.Sleepers(ctx)
	if err != nil {
		report.Failed = append(report.Failed, fmt.Errorf("list sleepers: %w", err))
		return report
	}
	byDisk := make(map[DiskID]Database, len(candidates))
	sleepers := make([]Sleeper, 0, len(candidates))
	for _, candidate := range candidates {
		byDisk[candidate.Sleeper.Disk] = candidate.DB
		sleepers = append(sleepers, candidate.Sleeper)
	}
	var warm, keep, cool int
	for _, node := range capacity.Nodes {
		plan, err := PlanNode(node, sleepers, l.cfg.Policy)
		if err != nil {
			report.Failed = append(report.Failed, fmt.Errorf("plan %s: %w", node.Name, err))
			continue
		}
		warm, keep, cool = warm+len(plan.Warm), keep+len(plan.Keep), cool+len(plan.Cool)
		if len(plan.Cool) > 0 {
			report.Cooling = append(report.Cooling, l.coolingNote(node, plan))
		}
		l.carryOut(ctx, plan, byDisk, &report)
	}
	l.cfg.Metrics.SetWarmPoolPlan(warm, keep, cool, report.Deferred)
	return report
}

func (l *Loop) carryOut(ctx context.Context, plan NodePlan, byDisk map[DiskID]Database, report *PassReport) {
	for _, disk := range plan.Cool {
		if l.act(ctx, byDisk[disk], l.cfg.Pool.Cool, report) {
			report.Cooled++
		}
	}
	for _, disk := range plan.Warm {
		if l.act(ctx, byDisk[disk], l.cfg.Pool.Warm, report) {
			report.Warmed++
		}
	}
}

// act runs one action unless the disk is waiting out a backoff, and reports
// whether it ran and succeeded.
func (l *Loop) act(ctx context.Context, db Database, action func(context.Context, Database) error, report *PassReport) bool {
	key := db.Disk().Key()
	now := l.cfg.Now()
	l.mu.Lock()
	waiting, backingOff := l.failures[key]
	l.mu.Unlock()
	if backingOff && now.Before(waiting.next) {
		report.Deferred++
		return false
	}
	err := action(ctx, db)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil {
		delete(l.failures, key)
		return true
	}
	count := waiting.count + 1
	l.failures[key] = retry{count: count, next: now.Add(l.cfg.Backoff.after(count))}
	report.Failed = append(report.Failed, fmt.Errorf("%s: %w", key, err))
	return false
}
