package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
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
	return runServePlan(ctx, shutdownPlan{Grace: grace, Drain: drain}, servers...)
}

func runServePlan(ctx context.Context, plan shutdownPlan, servers ...listenerServer) <-chan error {
	done := make(chan error, 1)
	go func() { done <- serveUntilStopped(ctx, servers, plan) }()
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

func TestServeUntilStopped_KeepsServingDuringTheDrainDelay(t *testing.T) {
	srv := listenOnFreePort(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("served")) }))
	var drainedAt atomic.Int64
	ctx, stop := context.WithCancel(context.Background())
	begin := time.Now()
	done := runServePlan(ctx, shutdownPlan{
		Grace: time.Second, DrainDelay: 300 * time.Millisecond,
		Drain: func() { drainedAt.Store(time.Now().UnixNano()) },
	}, srv)
	time.Sleep(30 * time.Millisecond)
	stop()
	time.Sleep(100 * time.Millisecond)
	if drainedAt.Load() == 0 {
		t.Fatal("readiness must flip as soon as the stop begins")
	}
	resp, err := http.Get("http://" + srv.listener.Addr().String())
	if err != nil {
		t.Fatalf("a request during the drain delay was refused: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "served" {
		t.Fatalf("got %q during the drain delay", body)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if took := time.Since(begin); took < 300*time.Millisecond {
		t.Fatalf("stopped after %v, before the drain delay passed", took)
	}
}

func TestServeUntilStopped_EndsStreamsWhenShutdownBeginsButNotOrdinaryRequests(t *testing.T) {
	streamsEnd := make(chan struct{})
	var ended sync.Once
	streamStarted, requestStarted := make(chan struct{}), make(chan struct{})
	streamEnded := make(chan time.Time, 1)
	release := make(chan struct{})
	handler := custommw.EndStreamsOnShutdown(streamsEnd)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			close(streamStarted)
			<-r.Context().Done()
			streamEnded <- time.Now()
			return
		}
		close(requestStarted)
		<-release
		_, _ = w.Write([]byte("finished"))
	}))
	srv := listenOnFreePort(t, handler)
	ctx, stop := context.WithCancel(context.Background())
	done := runServePlan(ctx, shutdownPlan{
		Grace: 5 * time.Second, DrainDelay: 200 * time.Millisecond,
		EndStreams: func() { ended.Do(func() { close(streamsEnd) }) },
	}, srv)

	go func() {
		req, _ := http.NewRequest(http.MethodGet, "http://"+srv.listener.Addr().String()+"/stream", nil)
		req.Header.Set("Accept", "text/event-stream")
		if resp, err := http.DefaultClient.Do(req); err == nil {
			// Held open: closing the body would end the stream from the client side.
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	answer := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + srv.listener.Addr().String() + "/work")
		if err != nil {
			answer <- "error: " + err.Error()
			return
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		answer <- string(body)
	}()
	<-streamStarted
	<-requestStarted
	begin := time.Now()
	stop()

	endedAt := <-streamEnded
	if gap := endedAt.Sub(begin); gap < 150*time.Millisecond {
		t.Fatalf("the stream ended %v after the stop began, before the drain delay let the Service drop the pod", gap)
	}
	select {
	case err := <-done:
		t.Fatalf("serve returned (%v) while an ordinary request was still running", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if got := <-answer; got != "finished" {
		t.Fatalf("ordinary request got %q", got)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A stopping replica gives its claims up once its requests are done, so another
// replica takes the deploys it was watching at its next sweep, not after the lease.
func TestServeUntilStopped_ReleasesWhatItHoldsAfterTheRequestsFinish(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	srv := listenOnFreePort(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
	}))
	var released atomic.Bool
	var requestsDoneWhenReleased atomic.Bool
	finished := make(chan struct{})
	ctx, stop := context.WithCancel(context.Background())
	done := runServePlan(ctx, shutdownPlan{Grace: 5 * time.Second, Release: func() {
		released.Store(true)
		select {
		case <-finished:
			requestsDoneWhenReleased.Store(true)
		default:
		}
	}}, srv)
	go func() {
		resp, err := http.Get("http://" + srv.listener.Addr().String())
		if err == nil {
			resp.Body.Close()
		}
		close(finished)
	}()
	<-started
	stop()
	time.Sleep(100 * time.Millisecond)
	if released.Load() {
		t.Fatal("claims were released while a request was still running")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !released.Load() || !requestsDoneWhenReleased.Load() {
		t.Fatalf("released=%v after the requests finished=%v, want both", released.Load(), requestsDoneWhenReleased.Load())
	}
}

func TestStartServerReleasesTheDeployClaimsOfTheService(t *testing.T) {
	body, err := readWiringSource()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "Release: boundedRelease(cfg.ProvisioningReplicas, backgroundStopLimit, os.Exit, releaseTogether(releaseDeployClaims(") {
		t.Error("main does not hand the deploy claims to the shutdown plan")
	}
	if !strings.Contains(string(body), "waitForMigrationRuns(deps.migrationSvc)") {
		t.Error("main does not hold the shutdown for the migrations this replica runs")
	}
	if !strings.Contains(string(body), "NewPostgresDeployStore(sqlStore.DB()).WithClaimDB(heartbeatDB(sqlStore))") {
		t.Error("deploy claims go through the request pool: a full pool would stop their renewals")
	}
	if releaseDeployClaims(nil) == nil {
		t.Error("no deploy service must still give a callable release")
	}
}

// EXC-916: a running backup may hold the stop for minutes; the pod must end
// inside its grace period so the limit is the platform's, not a SIGKILL.
func TestEndWithinEndsAStopThatHangs(t *testing.T) {
	ended, released := make(chan int, 1), false
	endWithin(10*time.Millisecond, func(code int) { ended <- code }, func() { released = true })()
	select {
	case code := <-ended:
		if code != 0 || !released {
			t.Fatalf("exit %d, released %v", code, released)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stop was never ended")
	}
}

// EXC-916 review: one replica waits for its background work as before, so a
// single host's backup is never cut and left IN_PROGRESS; two are bounded.
func TestOnlyTwoReplicasCutTheirBackgroundWork(t *testing.T) {
	for replicas, wantCut := range map[int]bool{1: false, 2: true} {
		ended, released := make(chan int, 1), false
		boundedRelease(replicas, 10*time.Millisecond, func(code int) { ended <- code }, func() { released = true })()
		if !released {
			t.Fatalf("%d replicas: release was not run", replicas)
		}
		// A cut that is due gets time on a busy machine; one that is not has 200ms to show itself.
		wait := 200 * time.Millisecond
		if wantCut {
			wait = 5 * time.Second
		}
		select {
		case <-ended:
			if !wantCut {
				t.Fatalf("%d replicas: the stop was cut", replicas)
			}
		case <-time.After(wait):
			if wantCut {
				t.Fatalf("%d replicas: the stop was never ended", replicas)
			}
		}
	}
}
