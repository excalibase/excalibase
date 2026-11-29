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

// serveUntilStopped serves every listener until ctx ends, then shuts down in
// order: draining first (readiness fails, so the Service stops sending new
// requests), then each server stops accepting and lets its in-flight requests
// finish, for at most grace. A request still running after that is cut. It
// returns nil after a stop and the failure of a listener that broke on its own.
func serveUntilStopped(ctx context.Context, servers []listenerServer, grace time.Duration, drain func()) error {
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
	drain()
	shutDownAll(servers, grace)
	closeListeners(servers)
	return nil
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
