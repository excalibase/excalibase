package duework

import (
	"sync"
	"time"
)

// longPlaces is how many long copies a server runs at once; the other places are for steps that end soon.
const longPlaces = 2

// longRest is how long an organization leaves its place to others after a long copy; who was refused looks again every 5 s.
const longRest = 15 * time.Second

// longCopies shares a server's places for long copies. An organization has one at most: a customer with many big databases
// would take them all for hours. And when somebody else was refused, it does not take its place again at once: of many
// that wait, one of its own would nearly always be the first.
type longCopies struct {
	mu      sync.Mutex
	running map[string]bool
	ended   map[string]time.Time
	refused map[string]time.Time
}

// enter takes a place for a copy of org; without one it says why, and leave is nil.
func (l *longCopies) enter(org string, now time.Time) (leave func(), why string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.running == nil {
		l.running, l.ended, l.refused = map[string]bool{}, map[string]time.Time{}, map[string]time.Time{}
	}
	for _, times := range []map[string]time.Time{l.ended, l.refused} {
		for name, at := range times {
			if now.Sub(at) >= longRest {
				delete(times, name)
			}
		}
	}
	_, rests := l.ended[org]
	switch {
	case l.running[org]:
		return nil, "another long copy of this organization is running"
	case len(l.running) >= longPlaces:
		l.refused[org] = now
		return nil, "other long copies are running"
	case rests && l.othersWait(org):
		return nil, "another organization's long copy is next"
	}
	delete(l.refused, org)
	l.running[org] = true
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.running, org)
		l.ended[org] = time.Now()
	}, ""
}

func (l *longCopies) othersWait(org string) bool {
	for name := range l.refused {
		if name != org && !l.running[name] {
			return true
		}
	}
	return false
}
