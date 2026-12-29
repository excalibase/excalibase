package service

import (
	"context"
	"time"
)

// EXC-1395: that somebody holds a project's lease does not say the run still does: another copy of the platform
// takes a dropped one. So the claim a run was handed records how to ask about that very lease.

type runLeaseKey struct{}

type runLease struct{ alive func(context.Context) bool }

// watchLease gives a run somewhere for its claim to record the lease.
func watchLease(ctx context.Context) context.Context {
	return context.WithValue(ctx, runLeaseKey{}, &runLease{})
}

// noteLease records the lease a claim handed out. The first one stands: it is the run's own.
func noteLease(ctx context.Context, alive func(context.Context) bool) {
	if lease, ok := ctx.Value(runLeaseKey{}).(*runLease); ok && lease.alive == nil {
		lease.alive = alive
	}
}

// ownLeaseAlive says the run's own lease is still held. No record, or no answer in time, is a no.
func ownLeaseAlive(ctx context.Context) bool {
	lease, ok := ctx.Value(runLeaseKey{}).(*runLease)
	// Not cancelled with the caller: a cancelled question ends the session it is asked on.
	return ok && lease.alive != nil && answerWithin(context.WithoutCancel(ctx), leaseTryLimit, false, lease.alive)
}

// answerWithin is ask's answer, or late where none came in time: a session on a lost network does not heed
// its deadline by itself.
func answerWithin[T any](ctx context.Context, limit time.Duration, late T, ask func(context.Context) T) T {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	answer := make(chan T, 1)
	go func() { answer <- ask(ctx) }()
	select {
	case got := <-answer:
		return got
	case <-ctx.Done():
		return late
	}
}
