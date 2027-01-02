package service

import (
	"context"
	"log"
	"sync/atomic"
)

// besideLoop runs a check next to the metrics loop: the loop feeds the bill and the charts, so it never waits for
// the check, and a check that hangs or panics takes nothing down with it.
type besideLoop struct {
	check   LoopSampler
	running atomic.Bool
}

// start runs the check once, unless the one before has not ended.
func (b *besideLoop) start(ctx context.Context) {
	if b.check == nil {
		return
	}
	if !b.running.CompareAndSwap(false, true) {
		log.Printf("WARN: replica check: the one before has not ended, so this one is left out")
		return
	}
	go func() {
		defer b.running.Store(false)
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Printf("ERROR: replica check panicked: %v", recovered)
			}
		}()
		b.check.Sample(ctx)
	}()
}

// SetReplicaCheck adds the check of the read replicas, begun after each minute's samples. It is set before
// StartSampler.
func (s *MetricsService) SetReplicaCheck(check LoopSampler) { s.replicaCheck.check = check }
