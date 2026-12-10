package sshtunnel

import "sync"

// FairGate bounds the authorize calls in flight on one control-plane replica,
// per user and in total. A user at their own cap is refused at once, so one
// user's flood takes at most perUser slots and never queues anyone else.
type FairGate struct {
	mu       sync.Mutex
	perUser  int
	total    int
	inFlight map[string]int
	all      int
}

// NewFairGate admits at most perUser calls of one user and total calls in all.
func NewFairGate(perUser, total int) *FairGate {
	return &FairGate{perUser: perUser, total: total, inFlight: map[string]int{}}
}

// Acquire takes a slot for the user, or refuses at once; release gives it
// back and does nothing when called again.
func (g *FairGate) Acquire(userID string) (release func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.all >= g.total || g.inFlight[userID] >= g.perUser {
		return func() {
			// Nothing was taken, so there is nothing to give back.
		}, false
	}
	g.inFlight[userID]++
	g.all++
	var once sync.Once
	return func() { once.Do(func() { g.release(userID) }) }, true
}

func (g *FairGate) release(userID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.all--
	g.inFlight[userID]--
	if g.inFlight[userID] <= 0 {
		delete(g.inFlight, userID)
	}
}
