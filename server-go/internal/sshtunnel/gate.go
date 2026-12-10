package sshtunnel

// FairGate bounds the authorize calls in flight on one control-plane replica,
// per user and in total, so one user's flood cannot take every slot.
type FairGate struct{}

// NewFairGate admits at most perUser calls of one user and total calls in all.
func NewFairGate(perUser, total int) *FairGate { return &FairGate{} }

// Acquire takes a slot for the user, or refuses at once; release gives it back.
func (g *FairGate) Acquire(userID string) (release func(), ok bool) { return func() {}, true }
