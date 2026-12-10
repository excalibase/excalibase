package auth

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// touchingLookup is a service account key lookup that also records last use.
type touchingLookup struct {
	*saLookup
	touches atomic.Int32
	gate    chan struct{}
	mu      sync.Mutex
	keyIDs  []string
}

func (l *touchingLookup) TouchServiceAccountKeyLastUsed(ctx context.Context, keyID string, _ time.Time) error {
	l.touches.Add(1)
	l.mu.Lock()
	l.keyIDs = append(l.keyIDs, keyID)
	l.mu.Unlock()
	if l.gate != nil {
		select {
		case <-l.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func newTouchingFixture(t *testing.T) (*touchingLookup, ServiceAccountKey) {
	t.Helper()
	lookup, key := newServiceAccountKeyFixture(t)
	return &touchingLookup{saLookup: lookup}, key
}

func verifyNow(t *testing.T, lookup ServiceAccountKeyLookup, raw string) error {
	t.Helper()
	_, err := VerifyServiceAccountKey(context.Background(), lookup, nil, failureAddr, raw, time.Now())
	return err
}

func TestServiceAccountKeyLastUsedIsWrittenForAKeyNeverUsed(t *testing.T) {
	lookup, key := newTouchingFixture(t)
	if err := verifyNow(t, lookup, key.Raw); err != nil {
		t.Fatal(err)
	}
	waitForLastUsedWrites()
	if got := lookup.touches.Load(); got != 1 || lookup.keyIDs[0] != key.KeyID {
		t.Fatalf("touches = %d %v, want one for %s", got, lookup.keyIDs, key.KeyID)
	}
}

func TestServiceAccountKeyLastUsedIsWrittenOncePerWindow(t *testing.T) {
	lookup, key := newTouchingFixture(t)
	stored := lookup.keys[key.KeyID]
	recent := time.Now().Add(-lastUsedThrottle / 2)
	stored.LastUsed = &recent
	for range 5 {
		if err := verifyNow(t, lookup, key.Raw); err != nil {
			t.Fatal(err)
		}
	}
	waitForLastUsedWrites()
	if got := lookup.touches.Load(); got != 0 {
		t.Fatalf("a key used inside the window was written %d times", got)
	}
	old := time.Now().Add(-2 * lastUsedThrottle)
	stored.LastUsed = &old
	// The fake never stores the new time, so hold the first write open across the burst.
	lookup.gate = make(chan struct{})
	for range 5 {
		if err := verifyNow(t, lookup, key.Raw); err != nil {
			t.Fatal(err)
		}
	}
	close(lookup.gate)
	waitForLastUsedWrites()
	if got := lookup.touches.Load(); got != 1 {
		t.Fatalf("a stale key's burst of 5 requests wrote %d times, want 1", got)
	}
}

func TestServiceAccountKeyLastUsedIsNeverWrittenForARefusedKey(t *testing.T) {
	spoilers := map[string]func(*domain.ServiceAccountKey){
		"revoked":          func(k *domain.ServiceAccountKey) { k.Status = domain.TokenStatusRevoked },
		"expired":          func(k *domain.ServiceAccountKey) { k.ExpiresAt = time.Now().Add(-time.Second) },
		"disabled account": func(k *domain.ServiceAccountKey) { k.AccountDisabled = true },
		"suspended org":    func(k *domain.ServiceAccountKey) { k.OrgSuspended = true },
		"suspended maker":  func(k *domain.ServiceAccountKey) { k.MakerSuspended = true },
		"wrong secret":     func(k *domain.ServiceAccountKey) { k.SecretHash = HashAccessKeySecret("another-secret") },
	}
	for name, spoil := range spoilers {
		t.Run(name, func(t *testing.T) {
			lookup, key := newTouchingFixture(t)
			spoil(lookup.keys[key.KeyID])
			if err := verifyNow(t, lookup, key.Raw); err == nil {
				t.Fatal("the key was accepted")
			}
			waitForLastUsedWrites()
			if got := lookup.touches.Load(); got != 0 {
				t.Fatalf("a refused key was recorded as used %d times", got)
			}
		})
	}
}

func TestServiceAccountKeyLastUsedNeverBlocksTheRequest(t *testing.T) {
	lookup, key := newTouchingFixture(t)
	lookup.gate = make(chan struct{})
	defer close(lookup.gate)
	done := make(chan error, 1)
	go func() { done <- verifyNow(t, lookup, key.Raw) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("the request waited on the last-used write")
	}
}

func TestServiceAccountKeyLastUsedConcurrentRequestsShareOneWrite(t *testing.T) {
	lookup, key := newTouchingFixture(t)
	lookup.gate = make(chan struct{})
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = verifyNow(t, lookup, key.Raw)
		}()
	}
	wg.Wait()
	close(lookup.gate)
	waitForLastUsedWrites()
	if got := lookup.touches.Load(); got != 1 {
		t.Fatalf("20 concurrent requests wrote %d times, want 1", got)
	}
}

func TestServiceAccountKeyLastUsedFailureDoesNotFailTheRequest(t *testing.T) {
	lookup, key := newServiceAccountKeyFixture(t)
	failing := &failingToucher{saLookup: lookup}
	if err := verifyNow(t, failing, key.Raw); err != nil {
		t.Fatalf("a failed bookkeeping write failed the request: %v", err)
	}
	waitForLastUsedWrites()
}

type failingToucher struct{ *saLookup }

func (*failingToucher) TouchServiceAccountKeyLastUsed(context.Context, string, time.Time) error {
	return context.DeadlineExceeded
}
