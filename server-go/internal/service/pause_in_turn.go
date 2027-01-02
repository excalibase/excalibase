package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	defaultLifecycleConns = 10
	// passWait is how long a pass waits for a place and a lease: other customers' projects are behind it, and it comes again.
	passWait = 2 * time.Second
)

// lifecyclePlaces bounds the pauses and resumes this process runs at once: fewer than the lease pool has
// connections, and one organisation holds only a part of them.
type lifecyclePlaces struct {
	all  chan struct{}
	part int
	orgs sync.Map
}

func newLifecyclePlaces(leaseConns int) *lifecyclePlaces {
	places := max(1, leaseConns-2)
	return &lifecyclePlaces{all: make(chan struct{}, places), part: max(1, places*5/8)}
}

// take waits for a place while ctx lives. The organisation's own part comes first, so its queue keeps nobody else waiting.
func (p *lifecyclePlaces) take(ctx context.Context, orgID string) (func(), error) {
	held, _ := p.orgs.LoadOrStore(orgID, make(chan struct{}, p.part))
	own := held.(chan struct{})
	if err := enter(ctx, own); err != nil {
		return nil, err
	}
	if err := enter(ctx, p.all); err != nil {
		<-own
		return nil, err
	}
	return func() { <-p.all; <-own }, nil
}

func enter(ctx context.Context, room chan struct{}) error {
	select {
	case room <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: no place came free: %v", storage.ErrPoolBusy, ctx.Err())
	}
}

// SetLeaseConns sizes the places to the pool the leases come from.
func (s *PauseService) SetLeaseConns(conns int) { s.places = newLifecyclePlaces(conns) }

// takeTurn takes the project's turn in this process. It is what keeps two runs of one project apart when the lease is
// lost with its connection. atOnce answers a project in use as busy instead of waiting.
func (s *PauseService) takeTurn(ctx context.Context, projectID string, atOnce bool) (func(), error) {
	held, _ := s.turns.LoadOrStore(projectID, make(chan struct{}, 1))
	turn := held.(chan struct{})
	select {
	case turn <- struct{}{}:
	default:
		if atOnce {
			return nil, fmt.Errorf(banBusyFormat, ErrProjectOperationRunning, projectID)
		}
		waitCtx, cancel := waitingUntil(ctx)
		defer cancel()
		if err := enter(waitCtx, turn); err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			return nil, fmt.Errorf(banBusyFormat, ErrProjectOperationRunning, projectID)
		}
	}
	return func() { <-turn }, nil
}

func (s *PauseService) takePlace(ctx context.Context, projectID string) (func(), error) {
	inst, err := s.instances.FindByProjectID(projectID)
	if err != nil {
		return nil, storage.ReadFailed(theProject, err)
	}
	orgID := ""
	if inst != nil {
		orgID = inst.OrgID
	}
	return s.places.take(ctx, orgID)
}

// begunRun is what is left of an operation once its row is written, detached from the caller. now=false only gives
// the lease back: the row then reads as one whose server stopped, and InterruptedWork finishes it.
type begunRun func(now bool) error

// beginOperation waits for its lease while the ctx it is given lives.
type beginOperation func(ctx context.Context) (begunRun, error)

// runInTurn begins an operation in its turn and runs it to its end. The caller waits as long as it stays. A pass
// (retry) leaves a project in use alone and hardly waits.
func (s *PauseService) runInTurn(ctx context.Context, projectID string, retry *stuckRetry, begin beginOperation) error {
	if retry != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, passWait)
		defer cancel()
	}
	endTurn, err := s.takeTurn(ctx, projectID, retry != nil)
	if err != nil {
		return err
	}
	defer endTurn()
	placeCtx, stop := waitingUntil(ctx)
	defer stop()
	leave, err := s.takePlace(placeCtx, projectID)
	if err != nil {
		return err
	}
	defer leave()
	run, err := begin(ctx)
	if err != nil || run == nil {
		return err
	}
	return run(true)
}

// errLeftToThePass ends a deletion's stop that is recorded and that InterruptedWork runs, for want of a free place.
var errLeftToThePass = errors.New("no place is free; the platform finishes it")

// runInTurnOrLeave is runInTurn for a deletion: its caller is answered 202 while it still waits, so a wait for a
// place is not kept in the memory of a server that may stop. It is recorded and left as startInTurn does.
func (s *PauseService) runInTurnOrLeave(ctx context.Context, projectID string, begin beginOperation) error {
	endTurn, err := s.takeTurn(ctx, projectID, false)
	if err != nil {
		return err
	}
	defer endTurn()
	limit := storage.PoolWait * 2 / 3
	if until, ok := ctx.Value(waitUntilKey{}).(time.Time); ok {
		limit = min(limit, time.Until(until)*2/3)
	}
	placeCtx, stop := context.WithTimeout(ctx, limit)
	defer stop()
	leave, err := s.takePlace(placeCtx, projectID)
	now := err == nil
	if err != nil && (ctx.Err() != nil || !errors.Is(err, storage.ErrPoolBusy)) {
		return err
	}
	if now {
		defer leave()
	}
	run, err := begin(ctx)
	if err != nil || run == nil {
		return err
	}
	if err := run(now); err != nil || now {
		return err
	}
	return errLeftToThePass
}

// startInTurn begins an operation and runs the rest detached; false when there is nothing to do. Its turn, place and
// lease share one limit, because the proxies in front give up at 100 s. When no place comes free in two thirds of it,
// the operation is recorded all the same and left to InterruptedWork, without done.
func (s *PauseService) startInTurn(ctx context.Context, projectID string, done func(error), begin beginOperation) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, storage.PoolWait)
	defer cancel()
	endTurn, err := s.takeTurn(ctx, projectID, true)
	if err != nil {
		return false, err
	}
	started := false
	defer func() {
		if !started {
			endTurn()
		}
	}()
	placeCtx, stop := context.WithTimeout(ctx, storage.PoolWait*2/3)
	defer stop()
	leave, err := s.takePlace(placeCtx, projectID)
	now := err == nil
	if err != nil && (ctx.Err() != nil || !errors.Is(err, storage.ErrPoolBusy)) {
		return false, err
	}
	defer func() {
		if now && !started {
			leave()
		}
	}()
	run, err := begin(ctx)
	if err != nil || run == nil {
		return false, err
	}
	if !now {
		return true, run(false)
	}
	started = true
	s.startInBackground(func() { leave(); endTurn() }, run, done)
	return true, nil
}
