package vault

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// MemoryStore is a process-local VaultStore for tests. It mirrors the
// Postgres store's semantics (nil-on-missing reads, sorted prefix listing,
// empty DeletePrefix rejected) and survives Close so a second Vault handle on
// the same store behaves like a restart.
type MemoryStore struct {
	mu      sync.RWMutex
	barrier []byte
	meta    []byte
	secrets map[string][]byte
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{secrets: map[string][]byte{}}
}

func (s *MemoryStore) GetBarrier() ([]byte, []byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneBytes(s.barrier), cloneBytes(s.meta), nil
}

func (s *MemoryStore) PutBarrierIfAbsent(encryptedBarrier, meta []byte) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.barrier != nil {
		return false, nil
	}
	s.barrier = cloneBytes(encryptedBarrier)
	s.meta = cloneBytes(meta)
	return true, nil
}

func (s *MemoryStore) ReplaceBarrier(old, encryptedBarrier, meta []byte) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.barrier == nil || !bytes.Equal(s.barrier, old) {
		return false, nil
	}
	s.barrier = cloneBytes(encryptedBarrier)
	s.meta = cloneBytes(meta)
	return true, nil
}

func (s *MemoryStore) GetSecret(path string) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneBytes(s.secrets[path]), nil
}

func (s *MemoryStore) PutSecret(path string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.secrets[path] = cloneBytes(data)
	return nil
}

func (s *MemoryStore) PutSecretIfAbsent(path string, data []byte) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.secrets[path]; exists {
		return false, nil
	}
	s.secrets[path] = cloneBytes(data)
	return true, nil
}

func (s *MemoryStore) ReplaceSecretIf(path string, old, data []byte) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, exists := s.secrets[path]
	if !exists || !bytes.Equal(current, old) {
		return false, nil
	}
	s.secrets[path] = cloneBytes(data)
	return true, nil
}

func (s *MemoryStore) DeleteSecret(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.secrets, path)
	return nil
}

func (s *MemoryStore) DeletePrefix(prefix string) (int, error) {
	if prefix == "" {
		return 0, fmt.Errorf("DeletePrefix: empty prefix not allowed")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	deleted := 0
	for path := range s.secrets {
		if strings.HasPrefix(path, prefix) {
			delete(s.secrets, path)
			deleted++
		}
	}
	return deleted, nil
}

func (s *MemoryStore) ListSecrets(prefix string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var paths []string
	for path := range s.secrets {
		if strings.HasPrefix(path, prefix) {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	return paths, nil
}

func (s *MemoryStore) Close() error {
	return nil
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}
