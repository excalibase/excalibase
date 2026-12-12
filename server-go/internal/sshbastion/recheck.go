package sshbastion

import (
	"context"
	"slices"
	"sync"
	"time"
)

const (
	// reasonRecheck closes a forward the control plane no longer allows;
	// reasonRecheckMissed closes every forward once the control plane missed
	// too many rechecks in a row.
	reasonRecheck       = "recheck"
	reasonRecheckMissed = "recheck_missed"
	// maxRecheckBatch is the most session ids the control plane takes at once.
	maxRecheckBatch         = 4096
	defaultRecheckInterval  = 30 * time.Second
	defaultRecheckMaxMissed = 3
	recheckCallTimeout      = 15 * time.Second
)

// liveForward is one open forward: its session and how to cut it.
type liveForward struct {
	sessionID string
	cut       func()
	once      sync.Once
	mu        sync.Mutex
	reason    string
}

// close cuts the forward once and keeps the first reason.
func (f *liveForward) close(reason string) {
	f.once.Do(func() {
		f.mu.Lock()
		f.reason = reason
		f.mu.Unlock()
		f.cut()
	})
}

// closedFor is why the bastion cut the forward, or "" when it was not cut.
func (f *liveForward) closedFor() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reason
}

// liveForwards is every open forward. Session ids are unique in practice,
// but the registry holds entries, not ids, so a repeated id never hides one.
type liveForwards struct {
	mu       sync.Mutex
	forwards map[*liveForward]struct{}
}

func newLiveForwards() *liveForwards {
	return &liveForwards{forwards: map[*liveForward]struct{}{}}
}

func (l *liveForwards) add(sessionID string, cut func()) *liveForward {
	forward := &liveForward{sessionID: sessionID, cut: cut}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.forwards[forward] = struct{}{}
	return forward
}

func (l *liveForwards) remove(forward *liveForward) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.forwards, forward)
}

// sessionIDs is every live session once, sorted.
func (l *liveForwards) sessionIDs() []string {
	l.mu.Lock()
	ids := make([]string, 0, len(l.forwards))
	for forward := range l.forwards {
		ids = append(ids, forward.sessionID)
	}
	l.mu.Unlock()
	slices.Sort(ids)
	return slices.Compact(ids)
}

// closeWhere cuts every forward whose session matches.
func (l *liveForwards) closeWhere(match func(sessionID string) bool, reason string) int {
	l.mu.Lock()
	var cut []*liveForward
	for forward := range l.forwards {
		if match(forward.sessionID) {
			cut = append(cut, forward)
		}
	}
	l.mu.Unlock()
	for _, forward := range cut {
		forward.close(reason)
	}
	return len(cut)
}

// runRecheck rechecks the live sessions every interval until ctx ends.
func (s *Server) runRecheck(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.recheckOnce(ctx)
		case <-ctx.Done():
			return
		}
	}
}

// recheckOnce asks about every live session and closes those the control
// plane names. A round where any batch fails is a miss; recheckMaxMissed
// misses in a row close every forward (fail closed), since a revoke the
// control plane could not report must not outlive it.
func (s *Server) recheckOnce(ctx context.Context) {
	ids := s.live.sessionIDs()
	if len(ids) == 0 {
		s.missedRechecks = 0
		return
	}
	toClose := map[string]bool{}
	missed := false
	for batch := range slices.Chunk(ids, s.recheckBatch) {
		closeIDs, err := s.recheckBatchOnce(ctx, batch)
		if err != nil {
			missed = true
			continue
		}
		for _, id := range closeIDs {
			toClose[id] = true
		}
	}
	if closed := s.live.closeWhere(func(id string) bool { return toClose[id] }, reasonRecheck); closed > 0 {
		s.logger.Info("forwards closed by recheck", "count", closed)
	}
	if !missed {
		s.missedRechecks = 0
		return
	}
	s.missedRechecks++
	s.logger.Warn("recheck failed", "missed_in_a_row", s.missedRechecks, "limit", s.recheckMaxMissed)
	if s.missedRechecks >= s.recheckMaxMissed {
		closed := s.live.closeWhere(func(string) bool { return true }, reasonRecheckMissed)
		s.logger.Error("control plane missed too many rechecks: every forward closed", "count", closed)
	}
}

func (s *Server) recheckBatchOnce(ctx context.Context, batch []string) ([]string, error) {
	callCtx, cancel := context.WithTimeout(ctx, recheckCallTimeout)
	defer cancel()
	return s.rechecker.Recheck(callCtx, batch)
}
