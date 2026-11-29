package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func listenOnFreePort(t *testing.T, handler http.Handler) listenerServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return listenerServer{server: &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}, listener: ln}
}

func runServe(ctx context.Context, grace time.Duration, drain func(), servers ...listenerServer) <-chan error {
	done := make(chan error, 1)
	go func() { done <- serveUntilStopped(ctx, servers, grace, drain) }()
	return done
}

func TestServeUntilStopped_LetsAnInFlightRequestFinish(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	srv := listenOnFreePort(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_, _ = w.Write([]byte("finished"))
	}))
	ctx, stop := context.WithCancel(context.Background())
	done := runServe(ctx, 5*time.Second, func() {}, srv)

	answer := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + srv.listener.Addr().String())
		if err != nil {
			answer <- "error: " + err.Error()
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		answer <- string(body)
	}()
	<-started
	stop()

	select {
	case err := <-done:
		t.Fatalf("serve returned (%v) while a request was still running", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if got := <-answer; got != "finished" {
		t.Fatalf("in-flight request got %q, want it to finish", got)
	}
	if err := <-done; err != nil {
		t.Fatalf("serve returned %v after a clean drain", err)
	}
}

func TestServeUntilStopped_DrainsBeforeItStopsAccepting(t *testing.T) {
	srv := listenOnFreePort(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	var drainedWhileAccepting atomic.Bool
	ctx, stop := context.WithCancel(context.Background())
	done := runServe(ctx, time.Second, func() {
		conn, err := net.DialTimeout("tcp", srv.listener.Addr().String(), time.Second)
		if err == nil {
			drainedWhileAccepting.Store(true)
			_ = conn.Close()
		}
	}, srv)
	time.Sleep(50 * time.Millisecond)
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !drainedWhileAccepting.Load() {
		t.Fatal("the drain callback ran after the listener had closed; readiness must flip first")
	}
}

func TestServeUntilStopped_StopsAcceptingAfterShutdown(t *testing.T) {
	srv := listenOnFreePort(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	ctx, stop := context.WithCancel(context.Background())
	done := runServe(ctx, time.Second, func() {}, srv)
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if conn, err := net.DialTimeout("tcp", srv.listener.Addr().String(), 200*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatal("the listener still accepts after shutdown")
	}
}

func TestServeUntilStopped_CutsARequestThatOutlastsTheGracePeriod(t *testing.T) {
	started, cut := make(chan struct{}), make(chan struct{})
	srv := listenOnFreePort(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(cut)
	}))
	ctx, stop := context.WithCancel(context.Background())
	done := runServe(ctx, 150*time.Millisecond, func() {}, srv)
	go func() { _, _ = http.Get("http://" + srv.listener.Addr().String()) }()
	<-started
	begin := time.Now()
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v; a forced close is logged, not an error", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("serve did not return after the grace period")
	}
	if took := time.Since(begin); took < 100*time.Millisecond {
		t.Fatalf("returned in %v, before the grace period ran out", took)
	}
	select {
	case <-cut:
	case <-time.After(time.Second):
		t.Fatal("the request that outlasted the grace period was never cut")
	}
}

func TestServeUntilStopped_ReturnsAListenerFailure(t *testing.T) {
	srv := listenOnFreePort(t, http.NotFoundHandler())
	_ = srv.listener.Close()
	done := runServe(context.Background(), time.Second, func() {}, srv)
	select {
	case err := <-done:
		if err == nil || errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("got %v, want the listener's failure", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a failed listener did not stop the server")
	}
}

func TestServeUntilStopped_ServesEveryListener(t *testing.T) {
	first := listenOnFreePort(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("one")) }))
	second := listenOnFreePort(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("two")) }))
	ctx, stop := context.WithCancel(context.Background())
	done := runServe(ctx, time.Second, func() {}, first, second)
	for listener, want := range map[string]string{first.listener.Addr().String(): "one", second.listener.Addr().String(): "two"} {
		resp, err := http.Get("http://" + listener)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(body) != want {
			t.Errorf("%s answered %q, want %q", listener, body, want)
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
