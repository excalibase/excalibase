package importrun

import (
	"context"
	"fmt"
	"log"
	"time"
)

// ReapInterval is how often the leader looks for runs whose server stopped.
const ReapInterval = 30 * time.Second

// ReapOnce settles the RUNNING runs no server beats for, from what their transaction did. It returns how many.
// Only the leader calls it.
func (r *Runner) ReapOnce(ctx context.Context) (int, error) {
	running, err := r.store.Running(ctx)
	if err != nil {
		return 0, fmt.Errorf("list running imports: %w", err)
	}
	settled := 0
	for _, run := range running {
		if !r.orphaned(run) {
			continue
		}
		done, err := r.reap(ctx, run)
		if err != nil {
			log.Printf("WARN: table import %s of %s could not be settled yet: %v", run.ID, run.ProjectID, err)
			continue
		}
		if done {
			settled++
		}
	}
	return settled, nil
}

func silentFor(run Run) time.Duration {
	beat := run.HeartbeatAt
	if beat == nil {
		beat = run.StartedAt
	}
	if beat == nil {
		return giveUp + time.Second
	}
	return time.Since(beat.Time)
}

func (r *Runner) orphaned(run Run) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.held[run.ID] && silentFor(run) > leaseTTL
}

func (r *Runner) reap(ctx context.Context, run Run) (bool, error) {
	status, message, err := r.outcomeOf(ctx, run)
	if status == Running {
		return false, err
	}
	run.Status, run.Error, run.FinishedAt = status, message, stamp(time.Now())
	settled, err := r.store.Settle(ctx, run)
	if settled {
		r.tellLate(ctx, run)
	}
	return settled, err
}

// outcomeOf is what an orphaned run came to; Running means ask again on the next pass. A run with no transaction
// never wrote: it may not start one once it is settled.
func (r *Runner) outcomeOf(ctx context.Context, run Run) (Status, string, error) {
	exists, err := r.probe.Exists(run.ProjectID)
	if err != nil {
		return Running, "", err
	}
	if !exists {
		return Failed, projectGone, nil
	}
	if run.TxID == "" {
		return Failed, nothingImported, nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	status, err := r.probe.TxStatus(probeCtx, run.ProjectID, run.TxID)
	switch {
	case err == nil && status == txCommitted:
		return Completed, "", nil
	case err == nil && status == txAborted:
		return Failed, nothingImported, nil
	case silentFor(run) > giveUp:
		return Unknown, outcomeUnknown, nil
	case err == nil && status == txInProgress:
		return Running, "", r.probe.EndSessions(probeCtx, run.ProjectID, tagPrefix+run.ID)
	}
	return Running, "", err
}

// Leader says whether this replica leads.
type Leader interface {
	IsLeader(ctx context.Context) (bool, error)
}

// StartReaper reaps every interval while this replica leads, and returns the call that stops it.
func (r *Runner) StartReaper(ctx context.Context, leader Leader, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			r.reapIfLeader(ctx, leader)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		<-stopped
	}
}

func (r *Runner) reapIfLeader(ctx context.Context, leader Leader) {
	leading, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("import reaper: leadership check: %v", err)
		return
	}
	if !leading {
		return
	}
	if n, err := r.ReapOnce(ctx); err != nil {
		log.Printf("import reaper: %v", err)
	} else if n > 0 {
		log.Printf("import reaper: settled %d interrupted import(s)", n)
	}
}
