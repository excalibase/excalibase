package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
)

// An office signs in at the same moment on a half processor: a check takes 37 ms there, one at a time.
func TestPasswordGateLetsAnOfficeInOneAfterAnother(t *testing.T) {
	defer ConfigurePasswordGate(1, lineWait)()
	var in atomic.Int64
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if RunInPasswordGate("203.0.113.9", func() { time.Sleep(37 * time.Millisecond) }) == nil {
				in.Add(1)
			}
		}()
	}
	wg.Wait()
	if in.Load() != 50 {
		t.Fatalf("%d of 50 got a turn", in.Load())
	}
}

// Sign-up and password change join the same line, as the address they came from.
func TestHashingWaitsInTheSameLineAsItsAddress(t *testing.T) {
	defer ConfigurePasswordGate(1, 10*time.Second)()
	free, taken := make(chan struct{}), make(chan struct{})
	go func() { _ = RunInPasswordGate("holder", func() { close(taken); <-free }) }()
	<-taken
	if _, ok, _ := HashPasswordIfIdle("anything"); ok {
		t.Fatal("a renewal took a held place")
	}

	var from context.Context
	handler := clientaddr.Middleware(nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { from = r.Context() }))
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.RemoteAddr = "203.0.113.9:1"
	handler.ServeHTTP(httptest.NewRecorder(), req)
	ctx, cancel := context.WithCancel(from)
	done := make(chan error, 1)
	go func() { _, err := HashPassword(ctx, "a password"); done <- err }()
	for deadline := time.Now().Add(2 * time.Second); PasswordGateWaiting() != 1; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("hashing did not wait")
		}
	}
	line := currentGate()
	line.mu.Lock()
	queued := len(line.queues["203.0.113.9"])
	line.mu.Unlock()
	if queued != 1 {
		t.Fatalf("not queued as its address: %d", queued)
	}
	cancel()
	if err := <-done; !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v", err)
	}
	close(free)
	if hash, err := HashPassword(context.Background(), "a password"); err != nil || NeedsRehash(hash) {
		t.Fatalf("hash after the line: %v", err)
	}
	if _, ok, err := HashPasswordIfIdle("anything"); !ok || err != nil {
		t.Fatalf("an idle line refused the renewal: %v %v", ok, err)
	}
}

// The check for an unknown account costs what a real one costs and never matches.
func TestNoPasswordHashIsOfTodaysCostAndMatchesNothing(t *testing.T) {
	ok, err := VerifyPassword(context.Background(), "", NoPasswordHash, "")
	if ok || err != nil || NeedsRehash(NoPasswordHash) {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}
