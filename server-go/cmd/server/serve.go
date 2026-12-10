package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"
)

// listenerServer is an HTTP server and the socket it serves, opened up front
// so a port already in use fails the start before anything else runs.
type listenerServer struct {
	server   *http.Server
	listener net.Listener
}

// shutdownPlan is how a stop proceeds.
type shutdownPlan struct {
	// Grace is how long requests already running get to finish before they are cut.
	Grace time.Duration
	// DrainDelay is how long the pod keeps serving after readiness fails, so
	// the Service and the edge stop sending requests before the listeners close.
	DrainDelay time.Duration
	// Drain flips readiness to not ready.
	Drain func()
	// EndStreams ends streams and upgraded connections as shutdown begins.
	EndStreams func()
	// Release gives up what this replica holds for others to take over (deploy claims), once its requests are done.
	Release func()
}

// backgroundStopLimit is how long what runs behind the requests gets to stop
// once they are done: handing over app deploys (10 s), then builds (10 s), sweeps
// and schedules. A scheduled backup may be waited on for ten minutes, so without
// it the stop would end in Kubernetes' SIGKILL.
// Kubernetes' grace period must exceed DrainDelay + Grace + this.
const backgroundStopLimit = 30 * time.Second

// endWithin is release, with the process ended when all that follows it takes longer than limit.
func endWithin(limit time.Duration, exit func(int), release func()) func() {
	return func() {
		time.AfterFunc(limit, func() {
			log.Printf("WARN: shutdown: background work still running after %s was cut", limit)
			exit(0)
		})
		if release != nil {
			release()
		}
	}
}

// boundedRelease is release, cut after limit from two replicas up, where another
// pod takes the work over. One replica waits for its own as before: a single
// host's backup cut there would stay IN_PROGRESS for good.
func boundedRelease(replicas int, limit time.Duration, exit func(int), release func()) func() {
	if replicas > 1 {
		return endWithin(limit, exit, release)
	}
	return func() {
		if release != nil {
			release()
		}
	}
}

// serveUntilStopped serves every listener until ctx ends, then stops in order:
// Drain (readiness fails), DrainDelay (the pod keeps serving while its address
// leaves the Service and the edge), then each server stops accepting, EndStreams
// ends the streams, and requests already running get Grace to finish; one still
// running after that is cut. It returns nil after a stop and the failure of a
// listener that broke on its own.
func serveUntilStopped(ctx context.Context, servers []listenerServer, plan shutdownPlan) error {
	if plan.EndStreams != nil {
		for _, entry := range servers {
			entry.server.RegisterOnShutdown(plan.EndStreams)
		}
	}
	failed := make(chan error, len(servers))
	for _, entry := range servers {
		go func(entry listenerServer) {
			err := entry.server.Serve(entry.listener)
			if !errors.Is(err, http.ErrServerClosed) {
				failed <- fmt.Errorf("%s: %w", entry.listener.Addr(), err)
			}
		}(entry)
	}
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	if plan.Drain != nil {
		plan.Drain()
	}
	waitOrFail(failed, plan.DrainDelay)
	shutDownAll(servers, plan.Grace)
	closeListeners(servers)
	if plan.Release != nil {
		plan.Release()
	}
	return nil
}

// waitOrFail holds for delay. A listener that breaks meanwhile is not worth
// racing the shutdown for: the stop is already under way.
func waitOrFail(failed <-chan error, delay time.Duration) {
	if delay <= 0 {
		return
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			return
		case err := <-failed:
			log.Printf("WARN: a listener failed while draining: %v", err)
		}
	}
}

func shutDownAll(servers []listenerServer, grace time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	results := make(chan error, len(servers))
	for _, entry := range servers {
		go func(server *http.Server) { results <- server.Shutdown(ctx) }(entry.server)
	}
	for range servers {
		if err := <-results; err != nil {
			log.Printf("WARN: shutdown: requests still running after %s were cut: %v", grace, err)
			closeAll(servers)
		}
	}
}

func closeAll(servers []listenerServer) {
	for _, entry := range servers {
		_ = entry.server.Close()
	}
}

// closeListeners makes the stop final even for a server whose Serve had not
// started yet when Shutdown ran: that Serve returns at once, but closes its
// socket only when it gets scheduled.
func closeListeners(servers []listenerServer) {
	for _, entry := range servers {
		_ = entry.listener.Close()
	}
}

// openListeners binds every server's address, closing the ones already open
// when a later one fails.
func openListeners(servers ...*http.Server) ([]listenerServer, error) {
	opened := make([]listenerServer, 0, len(servers))
	for _, server := range servers {
		listener, err := net.Listen("tcp", server.Addr)
		if err != nil {
			for _, entry := range opened {
				_ = entry.listener.Close()
			}
			return nil, fmt.Errorf("listen %s: %w", server.Addr, err)
		}
		opened = append(opened, listenerServer{server: server, listener: listener})
	}
	return opened, nil
}
