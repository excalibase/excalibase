package mcpserver

import (
	"context"
	"crypto/sha256"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// memoryConfirmStore holds tokens in this process: right for one replica, for a
// platform with no database to share, and for tests.
type memoryConfirmStore struct {
	mu      sync.Mutex
	pending map[[sha256.Size]byte]storage.MCPConfirmation
}

func newMemoryConfirmStore() *memoryConfirmStore {
	return &memoryConfirmStore{pending: map[[sha256.Size]byte]storage.MCPConfirmation{}}
}

func keyOf(hash []byte) [sha256.Size]byte {
	var key [sha256.Size]byte
	copy(key[:], hash)
	return key
}

func (m *memoryConfirmStore) PutMCPConfirmation(_ context.Context, token storage.MCPConfirmation, now time.Time, maxPerUser, maxTotal int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	held := 0
	for key, other := range m.pending {
		switch {
		case !now.Before(other.Expires):
			delete(m.pending, key)
		case other.UserID == token.UserID:
			held++
		}
	}
	if held >= maxPerUser {
		return storage.ErrMCPConfirmUserFull
	}
	if len(m.pending) >= maxTotal {
		return storage.ErrMCPConfirmStoreFull
	}
	m.pending[keyOf(token.TokenHash)] = token
	return nil
}

func (m *memoryConfirmStore) TakeMCPConfirmation(_ context.Context, hash []byte, userID, session string) (storage.MCPConfirmation, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := keyOf(hash)
	held, ok := m.pending[key]
	if !ok || held.UserID != userID || held.Session != session {
		return storage.MCPConfirmation{}, false, nil
	}
	delete(m.pending, key)
	return held, true, nil
}

var _ storage.MCPConfirmStore = (*memoryConfirmStore)(nil)
