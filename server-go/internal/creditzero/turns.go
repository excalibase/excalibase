package creditzero

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"slices"
	"time"
)

// turnWait is how long a pass waits for its turns. One that lasts longer runs on, and the passes after it leave its org
// out until it has ended.
const turnWait = 45 * time.Second

// standing says whether a turn may still act. A turn can outlive its pass, and with it the lead or the metering.
type standing func(ctx context.Context) bool

func always(context.Context) bool { return true }

// turn is the pauses or resumes of one org, one after the other. err is read once ended is closed.
type turn struct {
	ended chan struct{}
	err   error
}

// WithTurns sets how many orgs are paused or resumed side by side; New starts with one.
func (e *Enforcer) WithTurns(turns int) *Enforcer {
	e.slots = make(chan struct{}, max(1, turns))
	return e
}

// eachOrg looks at every org, then gives those with work their turns. It begins behind the org served last, so the
// orgs at the end of the list are reached however long the ones before them take.
func (e *Enforcer) eachOrg(ctx context.Context, look func(OrgState) (func(context.Context) error, error)) error {
	notedErr := e.store.RecordStopped(ctx)
	orgs, err := e.store.Orgs(ctx)
	if err != nil {
		return fmt.Errorf("list orgs: %w", err)
	}
	served := slices.IndexFunc(orgs, func(o OrgState) bool { return o.OrgID == e.lastServed })
	orgs = slices.Concat(orgs[served+1:], orgs[:served+1])
	failures := append(e.endedTurns(), notedErr, e.store.PurgeOrphans(ctx))
	work := make([]func(context.Context) error, len(orgs))
	for i, org := range orgs {
		work[i], err = look(org)
		failures = append(failures, err)
	}
	waiting, stop := context.WithTimeout(ctx, e.turnWait)
	defer stop()
	for i, org := range orgs {
		if work[i] == nil || e.turns[org.OrgID] != nil {
			continue
		}
		select {
		case e.slots <- struct{}{}:
		case <-waiting.Done():
			return e.waitForTurns(waiting, failures)
		}
		e.turns[org.OrgID] = e.start(ctx, org.OrgID, work[i])
		e.lastServed = org.OrgID
	}
	return e.waitForTurns(waiting, failures)
}

// start runs one org's work. A crash in it ends this turn alone.
func (e *Enforcer) start(ctx context.Context, orgID string, work func(context.Context) error) *turn {
	t := &turn{ended: make(chan struct{})}
	go func() {
		defer func() {
			if crash := recover(); crash != nil {
				t.err = fmt.Errorf("org %s: its turn crashed: %v\n%s", orgID, crash, debug.Stack())
			}
			<-e.slots
			close(t.ended)
		}()
		t.err = work(ctx)
	}()
	return t
}

// endedTurns forgets the turns that are over and returns how they ended.
func (e *Enforcer) endedTurns() []error {
	var failures []error
	for orgID, t := range e.turns {
		select {
		case <-t.ended:
			failures = append(failures, t.err)
			delete(e.turns, orgID)
		default:
		}
	}
	return failures
}

func (e *Enforcer) waitForTurns(waiting context.Context, failures []error) error {
	for _, t := range e.turns {
		select {
		case <-t.ended:
		case <-waiting.Done():
		}
	}
	failures = append(failures, e.endedTurns()...)
	for orgID := range e.turns {
		log.Printf("credit zero: org %s is still at work; the next pass leaves it out until that ends", orgID)
	}
	return errors.Join(failures...)
}
