package readiness_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/readiness"
)

type fakeDB struct{ err error }

func (f fakeDB) PingContext(context.Context) error { return f.err }

type hangingDB struct{}

func (hangingDB) PingContext(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

type fakeVault struct {
	initialized bool
	sealed      bool
	err         error
}

func (f fakeVault) CheckInitialized() (bool, error) { return f.initialized, f.err }
func (f fakeVault) Sealed() bool                    { return f.sealed }

func serve(c *readiness.Checker) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return rec
}

func TestReady_WhenDatabaseAnswersAndVaultIsOpen(t *testing.T) {
	c := readiness.New(fakeDB{}, fakeVault{initialized: true}, readiness.Options{})
	rec := serve(c)
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("got %d %q, want 200 ok", rec.Code, rec.Body.String())
	}
}

func TestNotReady(t *testing.T) {
	cases := []struct {
		name    string
		checker func() *readiness.Checker
		reason  string
	}{
		{"database down", func() *readiness.Checker {
			return readiness.New(fakeDB{err: errors.New("boom password=hunter2")}, fakeVault{initialized: true}, readiness.Options{})
		}, "database unavailable"},
		{"database hangs", func() *readiness.Checker {
			return readiness.New(hangingDB{}, fakeVault{initialized: true}, readiness.Options{PingTimeout: 20 * time.Millisecond})
		}, "database unavailable"},
		{"vault sealed after init", func() *readiness.Checker {
			return readiness.New(fakeDB{}, fakeVault{initialized: true, sealed: true}, readiness.Options{})
		}, "vault sealed"},
		{"vault state unreadable", func() *readiness.Checker {
			return readiness.New(fakeDB{}, fakeVault{err: errors.New("read barrier: secret detail")}, readiness.Options{})
		}, "vault state unavailable"},
		{"draining", func() *readiness.Checker {
			c := readiness.New(fakeDB{}, fakeVault{initialized: true}, readiness.Options{})
			c.Drain()
			return c
		}, "draining"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serve(tc.checker())
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", rec.Code)
			}
			if rec.Body.String() != tc.reason {
				t.Fatalf("body = %q, want %q", rec.Body.String(), tc.reason)
			}
			if strings.Contains(rec.Body.String(), "hunter2") || strings.Contains(rec.Body.String(), "secret detail") {
				t.Fatalf("body leaks an internal error: %q", rec.Body.String())
			}
		})
	}
}

func TestReady_WhenTheVaultIsNotInitializedYet(t *testing.T) {
	// First install: the bootstrap Job initializes the vault through the Service,
	// so a pod that is not ready here could never be reached to do it.
	c := readiness.New(fakeDB{}, fakeVault{initialized: false, sealed: true}, readiness.Options{})
	if rec := serve(c); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestReady_WhenSealedAndTheOperatorUnsealsByHand(t *testing.T) {
	// Manual unseal goes through the Service; a sealed pod must be reachable.
	c := readiness.New(fakeDB{}, fakeVault{initialized: true, sealed: true}, readiness.Options{SealedIsReady: true})
	if rec := serve(c); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestReady_WithoutALocalVault(t *testing.T) {
	c := readiness.New(fakeDB{}, nil, readiness.Options{})
	if rec := serve(c); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestDrain_StaysDrained(t *testing.T) {
	c := readiness.New(fakeDB{}, nil, readiness.Options{})
	c.Drain()
	c.Drain()
	if rec := serve(c); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

// blockingVault answers CheckInitialized once, then hangs the way a call that
// waits for a pooled connection does when the pool is full.
type blockingVault struct {
	calls   atomic.Int32
	release chan struct{}
	sealed  atomic.Bool
}

func (b *blockingVault) CheckInitialized() (bool, error) {
	if b.calls.Add(1) == 1 {
		return true, nil
	}
	<-b.release
	return true, nil
}
func (b *blockingVault) Sealed() bool { return b.sealed.Load() }

func TestReady_AnInitializedVaultIsNotReadFromTheDatabaseAgain(t *testing.T) {
	vault := &blockingVault{release: make(chan struct{})}
	defer close(vault.release)
	c := readiness.New(fakeDB{}, vault, readiness.Options{PingTimeout: 50 * time.Millisecond})
	if rec := serve(c); rec.Code != http.StatusOK {
		t.Fatalf("first probe = %d, want 200", rec.Code)
	}
	begin := time.Now()
	for i := 0; i < 3; i++ {
		if rec := serve(c); rec.Code != http.StatusOK {
			t.Fatalf("probe %d = %d, want 200: the vault never un-initializes, so a full pool must not fail readiness", i+2, rec.Code)
		}
	}
	if took := time.Since(begin); took > 40*time.Millisecond {
		t.Fatalf("probes waited %v on the vault's store", took)
	}
	if vault.calls.Load() != 1 {
		t.Fatalf("vault store read %d times, want 1", vault.calls.Load())
	}
}

func TestReady_ASealedVaultIsStillCaughtAfterTheInitializedStateIsCached(t *testing.T) {
	vault := &blockingVault{release: make(chan struct{})}
	defer close(vault.release)
	c := readiness.New(fakeDB{}, vault, readiness.Options{})
	serve(c)
	vault.sealed.Store(true)
	if rec := serve(c); rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "vault sealed" {
		t.Fatalf("got %d %q, want 503 vault sealed", rec.Code, rec.Body.String())
	}
}

type hangingVault struct {
	release chan struct{}
	calls   *atomic.Int32
}

func (h hangingVault) CheckInitialized() (bool, error) {
	h.calls.Add(1)
	<-h.release
	return true, nil
}
func (hangingVault) Sealed() bool { return false }

func TestNotReady_WhenTheVaultStateCannotBeReadInTime(t *testing.T) {
	vault := hangingVault{release: make(chan struct{}), calls: new(atomic.Int32)}
	defer close(vault.release)
	c := readiness.New(fakeDB{}, vault, readiness.Options{PingTimeout: 30 * time.Millisecond})
	begin := time.Now()
	rec := serve(c)
	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "vault state unavailable" {
		t.Fatalf("got %d %q, want 503 vault state unavailable", rec.Code, rec.Body.String())
	}
	if took := time.Since(begin); took > time.Second {
		t.Fatalf("probe took %v; the read must be bounded", took)
	}
	// A second probe while the first read still hangs must not pile up another goroutine.
	if rec := serve(c); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("second probe = %d, want 503", rec.Code)
	}
	if vault.calls.Load() != 1 {
		t.Fatalf("%d store reads started, want 1 while the first is outstanding", vault.calls.Load())
	}
}

// A probe that has its answer has finished with the read: the next probe must start its own. The
// read used to clear its "outstanding" flag after handing the answer over, so a probe right behind
// it could still see the flag set and answer from the stale read. Back-to-back probes expose the gap.
func TestReady_AnUninitializedVaultIsReadAgainEachProbe(t *testing.T) {
	const probes = 3000
	vault := &countingVault{}
	c := readiness.New(fakeDB{}, vault, readiness.Options{})
	for i := 0; i < probes; i++ {
		serve(c)
	}
	if got := vault.calls.Load(); got != probes {
		t.Fatalf("read %d times in %d probes, want every probe until it initializes", got, probes)
	}
}

type countingVault struct{ calls atomic.Int32 }

func (c *countingVault) CheckInitialized() (bool, error) { c.calls.Add(1); return false, nil }
func (*countingVault) Sealed() bool                      { return true }

// slowVault answers its first reads, then holds the next one until released.
type slowVault struct {
	initialized bool
	sealed      bool
	hold        chan struct{}
	started     chan struct{}
	calls       atomic.Int32
	slowFrom    int32
}

func (s *slowVault) CheckInitialized() (bool, error) {
	if s.calls.Add(1) >= s.slowFrom {
		s.started <- struct{}{}
		<-s.hold
	}
	return s.initialized, nil
}
func (s *slowVault) Sealed() bool { return s.sealed }

func TestReady_ADuringAReadGetsTheLastKnownAnswer(t *testing.T) {
	// Not initialized yet (first install), so every probe reads the store.
	vault := &slowVault{initialized: false, sealed: true, hold: make(chan struct{}), started: make(chan struct{}, 4), slowFrom: 2}
	defer close(vault.hold)
	c := readiness.New(fakeDB{}, vault, readiness.Options{PingTimeout: 40 * time.Millisecond})
	if rec := serve(c); rec.Code != http.StatusOK {
		t.Fatalf("first probe = %d, want 200", rec.Code)
	}
	// This read hangs: the probe times out, and its read stays outstanding.
	serve(c)
	<-vault.started
	if rec := serve(c); rec.Code != http.StatusOK {
		t.Fatalf("a probe during a running read = %d %q, want the last known answer (200)", rec.Code, rec.Body.String())
	}
}

func TestNotReady_ADuringAReadWithNoAnswerYet(t *testing.T) {
	vault := &slowVault{hold: make(chan struct{}), started: make(chan struct{}, 4), slowFrom: 1}
	defer close(vault.hold)
	c := readiness.New(fakeDB{}, vault, readiness.Options{PingTimeout: 40 * time.Millisecond})
	serve(c)
	<-vault.started
	if rec := serve(c); rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "vault state unavailable" {
		t.Fatalf("got %d %q, want 503 vault state unavailable: nothing is known yet", rec.Code, rec.Body.String())
	}
}
