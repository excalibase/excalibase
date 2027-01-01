package service

import (
	"context"
	"errors"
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

type waitUntilKey struct{}

// WaitUntil bounds how long an operation waits for its turn and its lease: whoever asked is told something then, and
// it must be the truth. It outlives context.WithoutCancel and does not end a run that has its lease.
func WaitUntil(ctx context.Context, until time.Time) context.Context {
	return context.WithValue(ctx, waitUntilKey{}, until)
}

// waitingUntil is ctx with that limit. Late, after a long stop of apps, there is still time for one try.
func waitingUntil(ctx context.Context) (context.Context, context.CancelFunc) {
	until, ok := ctx.Value(waitUntilKey{}).(time.Time)
	if !ok || holdsLease(ctx) {
		return ctx, func() {}
	}
	if soonest := time.Now().Add(passWait); until.Before(soonest) {
		until = soonest
	}
	return context.WithDeadline(ctx, until)
}

// holdsLease reports a run that was handed a lease on the way here.
func holdsLease(ctx context.Context) bool {
	lease, ok := ctx.Value(runLeaseKey{}).(*runLease)
	return ok && lease.alive != nil
}

// ownLeaseAlive says the run's own lease is still held. No record, or no answer in time, is a no.
func ownLeaseAlive(ctx context.Context) bool {
	lease, ok := ctx.Value(runLeaseKey{}).(*runLease)
	// Not cancelled with the caller: a cancelled question ends the session it is asked on.
	return ok && lease.alive != nil && answerWithin(context.WithoutCancel(ctx), leaseTryLimit, false, lease.alive)
}

// errLeaseLost ends a run whose lease went, with our database's session, while the run went on: another server may be
// at the project by now. It writes nothing; InterruptedWork finishes the project.
var errLeaseLost = errors.New("the lease on the project was lost; it is finished by whoever holds it next")

// leaseLost is errLeaseLost once the lease a run took is gone; nil for a run that records none.
func leaseLost(ctx context.Context) error {
	if lease, ok := ctx.Value(runLeaseKey{}).(*runLease); ok && lease.alive != nil && !ownLeaseAlive(ctx) {
		return errLeaseLost
	}
	return nil
}

// whileHeld does one write of a project's row for a run, right after asking whether the run's lease is still its own.
// Every write of a pause, a resume or a deletion goes through it (TestEveryWriteOfARunAsksForItsLease), so a run
// that hung while somebody else went on writes nothing. A question is still needed before a step outside the row.
func whileHeld(ctx context.Context, write func() error) error {
	if err := leaseLost(ctx); err != nil {
		return err
	}
	return write()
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
