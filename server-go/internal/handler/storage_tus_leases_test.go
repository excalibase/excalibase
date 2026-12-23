package handler

import (
	"context"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// leasingStore is the catalogue the pods share, with the leases the platform
// database gives them.
type leasingStore struct {
	*inMemoryBucketStoreForTest

	mu     sync.Mutex
	leases map[string]lease
}

type lease struct {
	holder string
	until  time.Time
}

func newLeasingStore(cat *inMemoryBucketStoreForTest) storagesvc.BucketStore {
	return &leasingStore{inMemoryBucketStoreForTest: cat, leases: map[string]lease{}}
}

func (s *leasingStore) AcquireUploadLease(_ context.Context, key, holder string, ttl time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if held, ok := s.leases[key]; ok && held.holder != holder && time.Now().Before(held.until) {
		return false, nil
	}
	s.leases[key] = lease{holder: holder, until: time.Now().Add(ttl)}
	return true, nil
}

func (s *leasingStore) RenewUploadLease(_ context.Context, key, holder string, ttl time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leases[key].holder != holder {
		return false, nil
	}
	s.leases[key] = lease{holder: holder, until: time.Now().Add(ttl)}
	return true, nil
}

func (s *leasingStore) ReleaseUploadLease(_ context.Context, key, holder string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leases[key].holder == holder {
		delete(s.leases, key)
	}
	return nil
}
