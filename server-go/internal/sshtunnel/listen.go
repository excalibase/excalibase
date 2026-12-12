package sshtunnel

import (
	"fmt"
	"log"
	"time"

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
func NewListener(databaseURL string) *pq.Listener {
	return pq.NewListener(databaseURL, listenMinRetry, listenMaxRetry, func(event pq.ListenerEventType, err error) {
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
