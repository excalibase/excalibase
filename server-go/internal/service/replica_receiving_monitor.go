package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	replicaReceivingMetricPrefix = "replica.receiving:"
	// replicaAlarmAfter is longer than a restart or a failover of the source, and soon enough to act while most
	// sources still keep what the replica lacks.
	replicaAlarmAfter = 10 * time.Minute
	// replicaPassLimit bounds one check of all replicas together, so it ends before the next minute's.
	replicaPassLimit = 45 * time.Second
	// replicaReaders is how many replicas are asked at once.
	replicaReaders = 8
	// replicaGoodLooks is how many looks in a row must find a replica receiving: one that can never catch up still
	// connects for an instant at every try.
	replicaGoodLooks = 2
	// replicaClockStale is the gap between two looks after which an old failure no longer counts: this server may
	// have been without the lead for hours.
	replicaClockStale = 5 * time.Minute
)

// ReplicaReceivingMonitor raises one platform alert for a read replica that receives nothing from its source and so
// answers with old data (EXC-1604). The time a replica has been failing is kept in memory: a restart starts it
// again, which delays a new alert; an open one stays open. That a replica receives nothing is its own answer, so the
// time runs also while its source says nothing.
type ReplicaReceivingMonitor struct {
	projects *ProvisioningService
	alerts   *failureAlerts
	now      func() time.Time
	// lagOf asks one replica.
	lagOf func(ctx context.Context, replica *domain.DatabaseInstance) (*domain.ReplicaLag, error)
	// good counts a replica's looks in a row that found it receiving.
	good map[string]int
	// lookedAt is when a replica last answered.
	lookedAt map[string]time.Time
	// lastAsked is where the next pass goes on, so replicas that hang do not hide the ones after them.
	lastAsked string

	mu sync.Mutex
	// asking holds the replicas whose question has not ended, so a replica that hangs is asked once.
	asking map[string]bool
}

func NewReplicaReceivingMonitor(projects *ProvisioningService, alerts *AlertingService, now func() time.Time) *ReplicaReceivingMonitor {
	return &ReplicaReceivingMonitor{projects: projects, now: now, lagOf: projects.ReplicaLag, good: map[string]int{}, lookedAt: map[string]time.Time{}, asking: map[string]bool{},
		alerts: newFailureAlerts(alerts, nil, replicaAlarmAfter, replicaReceivingMetricPrefix, describeCutOffReplica)}
}

// SetNotifier tells staff of every alert that opens or closes; without one it is only recorded.
func (m *ReplicaReceivingMonitor) SetNotifier(notifier AlertNotifier) { m.alerts.notifier = notifier }

func describeCutOffReplica(_ string, _ time.Duration, cause error) string { return cause.Error() }

type replicaAnswer struct {
	replica *domain.DatabaseInstance
	// lag is nil for a replica that could not be asked.
	lag *domain.ReplicaLag
}

// Sample looks at every running replica once. One that could not be asked neither opens nor closes its alert.
func (m *ReplicaReceivingMonitor) Sample(ctx context.Context) {
	instances, err := m.projects.store.FindAll()
	if err != nil {
		log.Printf("ERROR: replica check: list projects: %v", err)
		return
	}
	var running []string
	var due []*domain.DatabaseInstance
	for _, inst := range instances {
		if inst.IsReadReplica() && inst.Status == string(domain.StatusActive) {
			running = append(running, inst.ProjectID)
			due = append(due, inst)
		}
	}
	m.forgetGone(running)
	now := m.now()
	failures, healthy := map[string]error{}, []string{}
	for _, answer := range m.ask(ctx, slices.DeleteFunc(due, beingPromoted)) {
		id := answer.replica.ProjectID
		m.forgetStaleClock(answer, now)
		switch cause, over := m.judge(answer); {
		case cause != nil && m.stillAReplica(id):
			failures[id] = cause
			if answer.lag.State == domain.ReplicaLost {
				m.alerts.failAtOnce(id, now)
			}
		case over:
			healthy = append(healthy, id)
		}
	}
	m.alerts.track(ctx, now, failures, healthy, running...)
}

func beingPromoted(inst *domain.DatabaseInstance) bool {
	return inst.CurrentStage == domain.StagePromoting
}

func (m *ReplicaReceivingMonitor) forgetGone(running []string) {
	for id := range m.good {
		if !slices.Contains(running, id) {
			delete(m.good, id)
		}
	}
	for id := range m.lookedAt {
		if !slices.Contains(running, id) {
			delete(m.lookedAt, id)
		}
	}
}

// forgetStaleClock drops what was seen of a replica too long ago, so one short break hours later alarms nobody.
func (m *ReplicaReceivingMonitor) forgetStaleClock(answer replicaAnswer, now time.Time) {
	if answer.lag == nil {
		return
	}
	id := answer.replica.ProjectID
	if now.Sub(m.lookedAt[id]) > replicaClockStale {
		delete(m.alerts.failingSince, id)
		delete(m.good, id)
	}
	m.lookedAt[id] = now
}

// judge is why a replica counts as failing, or whether its alert is over; neither when nothing can be said.
func (m *ReplicaReceivingMonitor) judge(answer replicaAnswer) (cause error, over bool) {
	if answer.lag == nil {
		return nil, false
	}
	id := answer.replica.ProjectID
	if answer.lag.State == domain.ReplicaReceiving {
		m.good[id]++
		return nil, m.good[id] >= replicaGoodLooks
	}
	delete(m.good, id)
	if answer.lag.State == domain.ReplicaSourceStopped {
		return nil, true
	}
	return errors.New(cutOffText(answer)), false
}

// stillAReplica reads the row again: asking takes seconds, and a replica that was deleted, paused or promoted
// meanwhile is not news for staff.
func (m *ReplicaReceivingMonitor) stillAReplica(projectID string) bool {
	inst, err := m.projects.store.FindByProjectID(projectID)
	return err == nil && inst != nil && inst.IsReadReplica() && inst.Status == string(domain.StatusActive) && !beingPromoted(inst)
}

func cutOffText(answer replicaAnswer) string {
	until := "an unknown time"
	if answer.lag.DataUntil != nil {
		until = answer.lag.DataUntil.Format("2006-01-02 15:04 UTC")
	}
	text := fmt.Sprintf("Read replica %s of %s receives no changes and answers with data up to %s", answer.replica.ProjectID, answer.replica.SourceProjectID, until)
	switch answer.lag.State {
	case domain.ReplicaLost:
		return text + ". Its source no longer keeps the changes it needs, so it cannot catch up: it has to be deleted and made again"
	case domain.ReplicaUnknown:
		return text + "; what is missing is not known: its source could not be asked. Check both databases"
	}
	return text + ". Repair it soon: once its source drops the changes it needs, it has to be made again"
}

// ask puts the question to every replica, replicaReaders at a time, and gives up on the rest at replicaPassLimit.
func (m *ReplicaReceivingMonitor) ask(ctx context.Context, replicas []*domain.DatabaseInstance) []replicaAnswer {
	ctx, cancel := context.WithTimeout(ctx, replicaPassLimit)
	defer cancel()
	due := m.inTurn(replicas)
	answers := make(chan replicaAnswer, len(due))
	var started atomic.Int64
	for range min(replicaReaders, len(due)) {
		go func() {
			for ctx.Err() == nil {
				index := int(started.Add(1)) - 1
				if index >= len(due) {
					return
				}
				answers <- m.askOne(ctx, due[index])
			}
		}()
	}
	got := make([]replicaAnswer, 0, len(due))
	for len(got) < len(due) {
		select {
		case answer := <-answers:
			got = append(got, answer)
		case <-ctx.Done():
			log.Printf("WARN: replica check: %d of %d replicas answered within %s", len(got), len(due), replicaPassLimit)
			m.lastAsked = due[max(min(int(started.Load()), len(due)), 1)-1].ProjectID
			return got
		}
	}
	return got
}

// inTurn is the replicas nobody is still asking, beginning after the last one the pass before reached.
func (m *ReplicaReceivingMonitor) inTurn(replicas []*domain.DatabaseInstance) []*domain.DatabaseInstance {
	m.mu.Lock()
	defer m.mu.Unlock()
	due := slices.DeleteFunc(slices.Clone(replicas), func(inst *domain.DatabaseInstance) bool { return m.asking[inst.ProjectID] })
	slices.SortFunc(due, func(a, b *domain.DatabaseInstance) int { return cmp.Compare(a.ProjectID, b.ProjectID) })
	first := slices.IndexFunc(due, func(inst *domain.DatabaseInstance) bool { return inst.ProjectID > m.lastAsked })
	if first <= 0 {
		return due
	}
	return slices.Concat(due[first:], due[:first])
}

func (m *ReplicaReceivingMonitor) askOne(ctx context.Context, replica *domain.DatabaseInstance) (answer replicaAnswer) {
	answer.replica = replica
	m.setAsking(replica.ProjectID, true)
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("ERROR: replica check: %s panicked: %v", replica.ProjectID, recovered)
		}
		m.setAsking(replica.ProjectID, false)
	}()
	lag, err := m.lagOf(ctx, replica)
	if err != nil {
		log.Printf("replica check: %s could not be asked: %v", replica.ProjectID, err)
		return answer
	}
	answer.lag = lag
	return answer
}

func (m *ReplicaReceivingMonitor) setAsking(projectID string, asking bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if asking {
		m.asking[projectID] = true
		return
	}
	delete(m.asking, projectID)
}
