package main

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
)

// EXC-1419: people waiting for their turn when a pod stops are still answered,
// by the grace a stopping pod gives requests already running.
func TestAStoppingServerAnswersThoseWaitingInLine(t *testing.T) {
	t.Cleanup(auth.ConfigurePasswordGate(1, 10*time.Second))
	const people = 10
	srv := listenOnFreePort(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := auth.RunInPasswordGate("203.0.113.9", func() { time.Sleep(50 * time.Millisecond) }); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	ctx, stop := context.WithCancel(context.Background())
	done := runServe(ctx, 5*time.Second, func() {}, srv)
	codes := make(chan int, people)
	var wg sync.WaitGroup
	for range people {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := http.Get("http://" + srv.listener.Addr().String())
			if err != nil {
				codes <- 0
				return
			}
			res.Body.Close()
			codes <- res.StatusCode
		}()
	}
	for deadline := time.Now().Add(2 * time.Second); auth.PasswordGateWaiting() < people-1; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("only %d wait in line", auth.PasswordGateWaiting())
		}
	}
	stop()
	wg.Wait()
	for range people {
		if code := <-codes; code != http.StatusOK {
			t.Errorf("a waiting request got %d", code)
		}
	}
	if err := <-done; err != nil {
		t.Fatalf("serve returned %v", err)
	}
}
