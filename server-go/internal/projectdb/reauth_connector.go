package projectdb

import (
	"context"
	"database/sql/driver"
	"errors"
	"log"
	"sync"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

// reauthConnector logs in with the credential a pool was opened with and, when
// the server refuses it, reads the credential again and retries once. Another
// replica rotates a project's credential in the shared vault, so this
// replica's pool can hold the old one until it is next opened; without the
// retry every statement on it fails until then.
// The string build and reread deal in is whatever identifies the credential: a
// Postgres connection string, a MySQL password.
type reauthConnector struct {
	build  func(dsn string) (driver.Connector, error)
	reread func(ctx context.Context) (string, error)
	// label names the project and role in the log; never the connection string.
	label string

	mu     sync.Mutex
	inner  driver.Connector
	dsn    string
	flight *rereadFlight
}

func (c *reauthConnector) Connect(ctx context.Context) (driver.Conn, error) {
	c.mu.Lock()
	inner, used := c.inner, c.dsn
	c.mu.Unlock()
	conn, err := inner.Connect(ctx)
	if !isAuthFailure(err) {
		return conn, err
	}
	fresh, ok := c.refreshed(ctx, used)
	if !ok {
		return nil, err
	}
	conn, retryErr := fresh.Connect(ctx)
	if retryErr != nil {
		return nil, retryErr
	}
	return conn, nil
}

// rereadFlight is one vault read that every login refused for the same credential
// waits on.
type rereadFlight struct {
	done chan struct{}
	next driver.Connector
	ok   bool
}

// refreshed returns the connector for the vault's current credential when
// refused is no longer it; false when the vault holds the one that was
// refused, cannot be read, or ctx ends first. One read runs at a time per
// connector, so a slow vault holds one read per pool, and a login refused for
// an older credential finds the newer one already swapped in rather than
// putting the older back.
func (c *reauthConnector) refreshed(ctx context.Context, refused string) (driver.Connector, bool) {
	c.mu.Lock()
	if c.dsn != refused {
		current := c.inner
		c.mu.Unlock()
		return current, true
	}
	flight := c.flight
	if flight == nil {
		flight = &rereadFlight{done: make(chan struct{})}
		c.flight = flight
		go c.read(flight, refused)
	}
	c.mu.Unlock()
	select {
	case <-flight.done:
		return flight.next, flight.ok
	case <-ctx.Done():
		return nil, false
	}
}

// read runs outside any one login's deadline, since several share it; each
// waiter leaves at its own.
func (c *reauthConnector) read(flight *rereadFlight, refused string) {
	flight.next, flight.ok = c.reload(refused)
	c.mu.Lock()
	c.flight = nil
	c.mu.Unlock()
	close(flight.done)
}

func (c *reauthConnector) reload(refused string) (driver.Connector, bool) {
	dsn, err := c.reread(context.Background())
	if err != nil {
		log.Printf("WARN: %s: login refused and the credential could not be read again: %v", c.label, err)
		return nil, false
	}
	if dsn == refused {
		return nil, false
	}
	next, err := c.build(dsn)
	if err != nil {
		log.Printf("WARN: %s: login refused and the reread credential is not usable: %v", c.label, err)
		return nil, false
	}
	c.mu.Lock()
	c.inner, c.dsn = next, dsn
	c.mu.Unlock()
	return next, true
}

func (c *reauthConnector) Driver() driver.Driver {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inner.Driver()
}

// mysqlAccessDenied is MySQL's ER_ACCESS_DENIED_ERROR.
const mysqlAccessDenied = 1045

// isAuthFailure is a login the server refused: Postgres class 28, invalid
// authorization, or MySQL's access denied.
func isAuthFailure(err error) bool {
	var pgErr *pq.Error
	if errors.As(err, &pgErr) {
		return pgErr.Code.Class() == "28"
	}
	var myErr *mysql.MySQLError
	return errors.As(err, &myErr) && myErr.Number == mysqlAccessDenied
}
