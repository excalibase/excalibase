package duework

import (
	"cmp"
	"context"
	"errors"
	"log"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// NewRouteDispatcher is a dispatcher for routes of steps, with places of its own on this server; claim says how many of
// them one organization may hold over all servers and how long a job rests that servers died with.
func NewRouteDispatcher(cfg Config, runner *Runner, claim storage.RouteClaim, witness Witness) *Dispatcher {
	claim.Known, claim.GoOn = runner.Known(), runner.goOn()
	claim.Closings, claim.Spare = cmp.Or(claim.Closings, 2), cmp.Or(claim.Spare, max(cfg.Concurrency/2, 1))
	cfg.Store = routeRows{runner: runner, claim: claim, gate: &Gate{Store: runner.Store, Witness: witness}, blind: &atomic.Bool{}}
	cfg.Handlers = map[string]Handler{storage.DueProject: runner}
	cfg.AtOnce = true
	return New(cfg)
}

// Handle carries the claimed job on. The runner writes the row's end itself, so the dispatcher has nothing to settle.
func (r *Runner) Handle(ctx context.Context, work storage.DueWork) Outcome {
	// safely: when even giving the row back breaks, its lease ends and another server takes it; this one lives on.
	if err := safely(func() error { return r.Run(ctx, *work.Job) }); err != nil {
		log.Printf("route %s of %s: %s", work.Job.Route, work.ProjectID, logsafe.Note(err.Error()))
	}
	return Outcome{Settled: true}
}

// routeRows lets the dispatcher claim and extend routes; everything else about a row is the runner's.
type routeRows struct {
	storage.DueWorkStore
	runner *Runner
	claim  storage.RouteClaim
	gate   *Gate
	// blind: the last look failed, so our database may have been away.
	blind *atomic.Bool
}

// afterOutage lets the servers that still hold a row whose lease ran out in an outage give it back before anybody takes
// it for the row of a dead server. They try twice a second.
const afterOutage = 2 * time.Second

func (r routeRows) ClaimDueWork(ctx context.Context, owner string, _ time.Time, lease time.Duration, limit int, _ []string) ([]storage.DueWork, error) {
	// The whole look has an end: a silent cluster or database may cost a turn, never this server's queue.
	ctx, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	older, err := r.gate.Older(ctx)
	if err != nil {
		r.blind.Store(true)
		return nil, err
	}
	if r.blind.Swap(false) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(afterOutage):
		}
	}
	claim := r.claim
	claim.Stopped = older
	claim.Owner, claim.Lease, claim.Limit = owner, lease, limit
	jobs, err := r.runner.Store.ClaimRoutes(ctx, claim)
	if err != nil {
		r.blind.Store(true)
		// The claim may be saved and only its answer lost. Its name is used once, so whatever carries it is given back,
		// without counting a death; when that fails too, the lease ends by itself.
		freeCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		return nil, errors.Join(err, r.runner.Store.FreeClaim(freeCtx, owner))
	}
	if len(jobs) > 0 && !older {
		// Noted outside before anything is done, or a restored database could not be told from this one.
		if err := r.gate.Open(ctx); err != nil {
			for _, job := range jobs {
				_ = r.runner.putBack(ctx, job, 5*time.Second, "the queue's number could not be noted")
			}
			return nil, err
		}
	}
	rows := make([]storage.DueWork, 0, len(jobs))
	for _, job := range jobs {
		rows = append(rows, storage.DueWork{Kind: storage.DueProject, ProjectID: job.ProjectID, Attempts: job.Attempts, Owner: job.Owner, Job: &job})
	}
	return rows, err
}

func (r routeRows) ExtendDueWork(ctx context.Context, _, projectID, owner string, _ time.Time, lease time.Duration) (bool, error) {
	return r.runner.Store.ExtendRoute(ctx, storage.RouteJob{ProjectID: projectID, Owner: owner}, lease)
}
