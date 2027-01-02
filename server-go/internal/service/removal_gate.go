package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"
)

// ErrPlatformDatabaseOlder says that what our database asks to remove may be alive by now.
var ErrPlatformDatabaseOlder = errors.New("the platform database may be older than the work done; staff have to look first")

// ErrOlderNotKnown says that nobody could tell whether it is: the note outside our database did not answer, or cannot be read.
var ErrOlderNotKnown = errors.New("whether the platform database is older than the work done is not known right now")

// gateAnswers is how long a click or a pass waits for an answer of the queue.
const gateAnswers = 5 * time.Second

// RemovalGate says whether our own database came back older than the work done (from a backup, or on a copy without the
// last saves). The passes that remove or replace something go by its rows alone, so they wait then. nil: nobody watches.
type RemovalGate func(ctx context.Context) (older bool, err error)

// mayRemove is asked first by every such pass; nil: go on. Not known is a no too: the pass comes again.
func (g RemovalGate) mayRemove(ctx context.Context) error {
	if g == nil {
		return nil
	}
	ctx, done := context.WithTimeout(ctx, gateAnswers)
	defer done()
	older, err := g(ctx)
	switch {
	case err != nil:
		err = fmt.Errorf(wrappedPair, ErrOlderNotKnown, err)
	case older:
		err = ErrPlatformDatabaseOlder
	default:
		return nil
	}
	log.Printf("nothing is removed in this pass: %v", err)
	return err
}

// RefuseRemoving is the gate for who removes by our rows outside this package; nil: go on.
func (s *ProvisioningService) RefuseRemoving(ctx context.Context) error {
	return s.older.mayRemove(ctx)
}

// SetRemovalGate wires the gate of the service's own passes.
func (s *ProvisioningService) SetRemovalGate(gate RemovalGate) { s.older = gate }

// RemovalGate is the same gate, for the sweeps beside the service.
func (s *ProvisioningService) RemovalGate() RemovalGate {
	if s == nil {
		return nil // a server wired without it removes nothing
	}
	return s.older
}
