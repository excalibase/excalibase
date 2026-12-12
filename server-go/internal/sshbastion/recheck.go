package sshbastion

import (
	"context"
	"slices"
	"sync"
	"time"
)

const (
	defaultRecheckInterval  = 30 * time.Second
	defaultRecheckMaxMissed = 3
	defaultTunnelLifetime   = 12 * time.Hour
	recheckTimeout          = 10 * time.Second
	// maxRecheckBatch is the most session ids the control plane takes at once.
	maxRecheckBatch = 4096

	// Close reasons of a tunnel the bastion ended on its own.
	reasonRecheck       = "recheck"
	reasonRecheckMissed = "recheck_missed"
	reasonLifetime      = "lifetime"
)

// liveTunnel is one forward the bastion holds open; kill ends it and the first
// reason given wins.
type liveTunnel struct {
	opened time.Time
	kill   func()
	once   sync.Once
	mu     sync.Mutex
	reason string
}

func (t *liveTunnel) close(reason string) {
	t.once.Do(func() {
		t.mu.Lock()
		t.reason = reason
		t.mu.Unlock()
		t.kill()
	})
}

// closedFor is why the bastion ended the tunnel, or "" when the client or the
// database did.
func (t *liveTunnel) closedFor() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.reason
}

// liveSet is every forward of this replica by session id, and the rechecks
// missed in a row.
type liveSet struct {
	mu      sync.Mutex
	tunnels map[string]*liveTunnel
	missed  int
}

func newLiveSet() *liveSet { return &liveSet{tunnels: map[string]*liveTunnel{}} }

// track holds a forward as live until the returned func is called.
func (s *Server) track(sessionID string, kill func()) (*liveTunnel, func()) {
	tunnel := &liveTunnel{opened: s.now(), kill: kill}
	s.live.mu.Lock()
	s.live.tunnels[sessionID] = tunnel
	s.live.mu.Unlock()
	return tunnel, func() {
		s.live.mu.Lock()
		defer s.live.mu.Unlock()
		if s.live.tunnels[sessionID] == tunnel {
			delete(s.live.tunnels, sessionID)
		}
	}
}

func (s *Server) liveSessionIDs() []string {
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	ids := make([]string, 0, len(s.live.tunnels))
	for id := range s.live.tunnels {
		ids = append(ids, id)
	}
	return ids
}

// closeLive ends the named tunnels.
func (s *Server) closeLive(ids []string, reason string) {
	s.live.mu.Lock()
	var doomed []*liveTunnel
	for _, id := range ids {
		if tunnel, ok := s.live.tunnels[id]; ok {
			doomed = append(doomed, tunnel)
		}
	}
	s.live.mu.Unlock()
	for _, tunnel := range doomed {
		tunnel.close(reason)
	}
}

// closeExpired ends the tunnels at their hard lifetime. The bastion alone
// decides it, so it holds while the control plane is down.
func (s *Server) closeExpired() {
	now := s.now()
	var expired []string
	s.live.mu.Lock()
	for id, tunnel := range s.live.tunnels {
		if now.Sub(tunnel.opened) >= s.bans.tunnelLifetime {
			expired = append(expired, id)
		}
	}
	s.live.mu.Unlock()
	s.closeLive(expired, reasonLifetime)
}

// recheckOnce ends tunnels past their lifetime, then asks the control plane
// about the rest, in batches it takes, and ends the ones it names. A round
// where any batch fails is missed; the third missed in a row ends every
// tunnel, so none runs unchecked for longer than three intervals. A round
// with no tunnels is not missed and clears the count.
func (s *Server) recheckOnce(ctx context.Context) {
	s.closeExpired()
	ids := s.liveSessionIDs()
	if len(ids) == 0 {
		s.setMissed(0)
		return
	}
	missed := false
	var closeIDs []string
	for batch := range slices.Chunk(ids, s.recheckBatch) {
		named, err := s.recheckBatchOnce(ctx, batch)
		if err != nil {
			missed = true
			continue
		}
		closeIDs = append(closeIDs, named...)
	}
	s.closeLive(closeIDs, reasonRecheck)
	if missed {
		s.missedRecheck()
		return
	}
	s.setMissed(0)
}

func (s *Server) recheckBatchOnce(ctx context.Context, batch []string) ([]string, error) {
	checkCtx, cancel := context.WithTimeout(ctx, recheckTimeout)
	defer cancel()
	return s.rechecker.Recheck(checkCtx, batch)
}

func (s *Server) setMissed(missed int) {
	s.live.mu.Lock()
	s.live.missed = missed
	s.live.mu.Unlock()
}

func (s *Server) missedRecheck() {
	s.live.mu.Lock()
	s.live.missed++
	all := s.live.missed >= s.bans.recheckMaxMissed
	if all {
		s.live.missed = 0
	}
	s.live.mu.Unlock()
	s.missedRechecks.Add(1)
	if all {
		s.logger.Error("control plane missed rechecks in a row; closing every tunnel", "missed", s.bans.recheckMaxMissed)
		s.closeLive(s.liveSessionIDs(), reasonRecheckMissed)
	}
}

// runRecheck rechecks every interval until ctx ends.
func (s *Server) runRecheck(ctx context.Context) {
	ticker := time.NewTicker(s.bans.recheckInterval)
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
