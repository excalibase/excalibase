package projectdb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/pgkeepalive"
	"github.com/excalibase/provisioning-poc/pkg/pgonce"
)

// ConnectTimeout bounds dial, TLS and login on a project database.
const ConnectTimeout = 10 * time.Second

// ProbeIOTimeout bounds each read and write of a short one-off check: a
// liveness probe, a credential proof, a publication toggle.
const ProbeIOTimeout = 10 * time.Second

// MigrationIOTimeout bounds each read and write of a migration. A migration
// runs in the background for at most service.MigrationBackgroundTimeout (15
// minutes; a script can lift its own statement limit), so this only ends the
// wait on a server that is gone. A longer operator limit raises the bound with it.
const MigrationIOTimeout = 30 * time.Minute

// poolIOMargin is how long a pooled read outlives the session's
// statement_timeout, so a slow statement ends with the server's own error
// rather than a dropped connection.
const poolIOMargin = 10 * time.Second

// OpenPostgres opens a lib/pq pool whose every read and write is bounded by
// ioTimeout. lib/pq has no read timeout and a cancelled context does not
// unblock a read, so without this a server that stops answering (its pod
// replaced by a restore or failover) holds the call forever (EXC-650).
func OpenPostgres(dsn string, ioTimeout time.Duration) (*sql.DB, error) {
	connector, err := boundedConnector(dsn, ioTimeout)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(connector), nil
}

// OpenPostgresRefreshing is OpenPostgres for a long-lived pool: a login the
// server refuses is retried once with the connection string reread returns, so
// a credential rotated elsewhere does not fail the pool until it is reopened.
func OpenPostgresRefreshing(dsn string, ioTimeout time.Duration, label string, reread func(context.Context) (string, error)) (*sql.DB, error) {
	build := func(next string) (driver.Connector, error) { return boundedConnector(next, ioTimeout) }
	inner, err := build(dsn)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(&reauthConnector{build: build, reread: reread, label: label, inner: inner, dsn: dsn}), nil
}

func boundedConnector(dsn string, ioTimeout time.Duration) (*pgonce.Connector, error) {
	connector, err := pgonce.NewConnector(dsn, boundedDialer{timeout: ioTimeout}, pgonce.ReadsOnce)
	if err != nil {
		// lib/pq can echo the connection string, password included.
		return nil, errors.New("project database connection string is not valid")
	}
	return connector, nil
}

// boundedDialer wraps every connection it opens in a deadlineConn. The socket
// underneath is the platform's own dead-peer dialer (EXC-1043): the deadline
// bounds how long a wait may last, the socket notices a server that is gone
// within 25 s, which a 30-minute migration bound alone would not.
type boundedDialer struct {
	timeout time.Duration
}

func (d boundedDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d boundedDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}

func (d boundedDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := pgkeepalive.NetDialer(0).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &deadlineConn{Conn: conn, timeout: d.timeout}, nil
}

// deadlineConn arms a fresh deadline before each read and write. A deadline
// the driver sets itself (its connect_timeout) wins while it is sooner.
type deadlineConn struct {
	net.Conn
	timeout time.Duration

	mu         sync.Mutex
	readLimit  time.Time
	writeLimit time.Time
}

// NetConn is the socket underneath.
func (c *deadlineConn) NetConn() net.Conn { return c.Conn }

func (c *deadlineConn) Read(b []byte) (int, error) {
	if err := c.arm(&c.readLimit, c.Conn.SetReadDeadline); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}

func (c *deadlineConn) Write(b []byte) (int, error) {
	if err := c.arm(&c.writeLimit, c.Conn.SetWriteDeadline); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

func (c *deadlineConn) arm(limit *time.Time, set func(time.Time) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	deadline := time.Now().Add(c.timeout)
	if !limit.IsZero() && limit.Before(deadline) {
		deadline = *limit
	}
	return set(deadline)
}

func (c *deadlineConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readLimit, c.writeLimit = t, t
	return c.Conn.SetDeadline(t)
}

func (c *deadlineConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readLimit = t
	return c.Conn.SetReadDeadline(t)
}

func (c *deadlineConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writeLimit = t
	return c.Conn.SetWriteDeadline(t)
}

// ioTimeout bounds each read and write on a pooled connection.
func (l PoolLimits) ioTimeout() time.Duration {
	return l.StatementTimeout + poolIOMargin
}
