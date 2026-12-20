package sshtunnel

import (
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/pgkeepalive"
	"github.com/lib/pq"
)

const (
	listenMinRetry = time.Second
	listenMaxRetry = time.Minute
)

// ListenConnections is the platform-database connections the listener holds.
const ListenConnections = 1

// NewListener prepares one connection to the platform database. It does not
// connect: pq connects in the background and remakes a lost connection, then
// sends a nil notification, which the Pusher takes as "something may have been
// missed". Call Listen on it from a goroutine, because Listen waits for a
// connection and Close ends that wait.
//
// The connection carries the pools' keepalive numbers on both ends: the
// database ends the session of a pod that vanished, and the pod notices a
// database that vanished, within 25 s, then reconnects (EXC-1024).
func NewListener(databaseURL string) *pq.Listener {
	return pq.NewDialListener(pgkeepalive.Dialer{}, pgkeepalive.WithSession(databaseURL), listenMinRetry, listenMaxRetry, func(event pq.ListenerEventType, err error) {
		if err != nil {
			log.Printf("WARN: ssh tunnel listener event %d: %v", event, err)
		}
	})
}

// Listen subscribes to NotifyChannel, waiting for the first connection.
func Listen(listener *pq.Listener) error {
	if err := listener.Listen(NotifyChannel); err != nil {
		return fmt.Errorf("listen on %s: %w", NotifyChannel, err)
	}
	return nil
}
