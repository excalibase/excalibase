package service

import (
	"context"
	"errors"
	"log"
)

// ErrPlatformDatabaseOlder says that what our database asks to remove may be alive by now.
var ErrPlatformDatabaseOlder = errors.New("the platform database may be older than the work done; staff have to look first")

// RemovalGate says whether our own database came back older than the work done (from a backup, or on a copy without the
// last saves). The passes that remove or replace something go by its rows alone, so they wait then. nil: nobody watches.
type RemovalGate func(ctx context.Context) (older bool, err error)

// mayRemove is asked first by every such pass. Not known is a no: the pass comes again.
func (g RemovalGate) mayRemove(ctx context.Context) bool {
	if g == nil {
		return true
	}
	older, err := g(ctx)
	if err != nil || older {
		log.Printf("nothing is removed in this pass: database older than the work done: %v, %v", older, err)
		return false
	}
	return true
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
