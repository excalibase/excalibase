// Package locktest is a lock source that behaves like the platform database's
// advisory locks: a key is held by one caller at a time, whoever asks, so two
// service instances handed the same Source contend as two replicas would.
package locktest

import (
	"context"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Source hands out locks over one shared key space, like Store.LifecycleLock.
type Source struct {
	mu   sync.Mutex
	held map[int64]*lease
}

// NewSource starts an empty key space.
func NewSource() *Source { return &Source{held: map[int64]*lease{}} }

// Lock is the lock for key; it matches the signature of Store.LifecycleLock.
func (s *Source) Lock(key int64) storage.LeaderLock { return keyLock{source: s, key: key} }

// Holders is how many keys are held now.
func (s *Source) Holders() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.held)
}

type keyLock struct {
	source *Source
	key    int64
}

func (l keyLock) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	l.source.mu.Lock()
	defer l.source.mu.Unlock()
	if l.source.held[l.key] != nil {
		return nil, false, nil
	}
	mine := &lease{source: l.source, key: l.key}
	l.source.held[l.key] = mine
	return mine, true, nil
}

type lease struct {
	source *Source
	key    int64
	once   sync.Once
}

func (l *lease) Release(context.Context) error {
	l.once.Do(func() {
		l.source.mu.Lock()
		defer l.source.mu.Unlock()
		delete(l.source.held, l.key)
	})
	return nil
}

func (l *lease) Valid(context.Context) bool {
	l.source.mu.Lock()
	defer l.source.mu.Unlock()
	// As the real one: whether this lease still holds the key, not whether anybody does.
	return l.source.held[l.key] == l
}
