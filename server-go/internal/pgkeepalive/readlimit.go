package pgkeepalive

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"github.com/lib/pq"
)

// readGrace is how long the socket waits past the limit, so that a server that
// still answers ends the read with its own error.
const readGrace = time.Second

// OpenDBWithReadLimit is OpenDB for a pool whose reads end (EXC-1412). The
// keepalives notice a server that is gone, not one that is silent: a locked
// table or a frozen process holds a read without end. A SELECT outside a
// transaction that has no answer after limit is cancelled on the server, and a
// socket that stays silent is given up on. The limit is on silence, not on the
// size of an answer. Writes and statements inside a transaction are not limited.
func OpenDBWithReadLimit(dsn string, limit time.Duration) (*sql.DB, error) {
	connector, err := newConnector(dsn)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(readLimitConnector{inner: connector, limit: limit}), nil
}

type readLimitConnector struct {
	inner *pq.Connector
	limit time.Duration
}

func (c readLimitConnector) Driver() driver.Driver { return c.inner.Driver() }

func (c readLimitConnector) Connect(ctx context.Context) (driver.Conn, error) {
	dialer := &limitDialer{wait: c.limit + readGrace}
	if deadline, ok := ctx.Deadline(); ok {
		dialer.until = deadline.Add(readGrace)
	}
	connector := *c.inner
	connector.Dialer(dialer)
	conn, err := connector.Connect(ctx)
	if err != nil {
		noteBreak(err)
		return nil, err
	}
	// The login was bounded; from here only a read in flight is.
	socket := dialer.first.Load()
	socket.release()
	full, ok := conn.(pqConn)
	if !ok {
		_ = conn.Close()
		return nil, driver.ErrBadConn
	}
	return &readLimitConn{pqConn: full, socket: socket, limit: c.limit}, nil
}

// limitDialer opens sockets that start limited. The first is the session's; a
// later one carries lib/pq's cancel request and stays limited.
type limitDialer struct {
	Dialer
	wait  time.Duration
	until time.Time // the login's caller gives up here; zero is never
	first atomic.Pointer[limitedSocket]
}

func (d *limitDialer) wrap(conn net.Conn, err error) (net.Conn, error) {
	if err != nil {
		return nil, err
	}
	socket := &limitedSocket{Conn: conn, wait: d.wait}
	socket.limited.Store(true)
	if d.first.CompareAndSwap(nil, socket) {
		// A later socket ends with the server closing it, which is not a break.
		socket.session = true
		if !d.until.IsZero() {
			socket.until.Store(&d.until)
		}
	}
	return socket, nil
}

func (d *limitDialer) Dial(network, address string) (net.Conn, error) {
	return d.wrap(d.Dialer.Dial(network, address))
}

func (d *limitDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	return d.wrap(d.Dialer.DialTimeout(network, address, timeout))
}

func (d *limitDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return d.wrap(d.Dialer.DialContext(ctx, network, address))
}

// limitedSocket gives each read a deadline while it is limited.
type limitedSocket struct {
	net.Conn
	wait    time.Duration
	limited atomic.Bool
	until   atomic.Pointer[time.Time]
	session bool
}

// hold limits the reads from here on, and ends them when ctx has run out.
func (s *limitedSocket) hold(ctx context.Context) {
	if deadline, ok := ctx.Deadline(); ok {
		until := deadline.Add(readGrace)
		s.until.Store(&until)
	}
	s.limited.Store(true)
}

func (s *limitedSocket) release() {
	s.limited.Store(false)
	s.until.Store(nil)
	// A failure here means a closed socket, which the next read reports.
	_ = s.Conn.SetReadDeadline(time.Time{})
}

func (s *limitedSocket) Read(b []byte) (int, error) {
	if s.limited.Load() {
		deadline := time.Now().Add(s.wait)
		if until := s.until.Load(); until != nil && until.Before(deadline) {
			deadline = *until
		}
		if err := s.Conn.SetReadDeadline(deadline); err != nil {
			return 0, err
		}
	}
	n, err := s.Conn.Read(b)
	s.note(err)
	return n, err
}

func (s *limitedSocket) Write(b []byte) (int, error) {
	n, err := s.Conn.Write(b)
	s.note(err)
	return n, err
}

func (s *limitedSocket) note(err error) {
	if s.session {
		noteBreak(err)
	}
}

// pqConn is what a lib/pq connection does for database/sql.
type pqConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

// pqRows is what lib/pq's rows do for database/sql.
type pqRows interface {
	driver.RowsNextResultSet
	driver.RowsColumnTypeDatabaseTypeName
	driver.RowsColumnTypeLength
	driver.RowsColumnTypePrecisionScale
	driver.RowsColumnTypeScanType
}

// readLimitConn is one session. database/sql uses it from one goroutine at a time.
type readLimitConn struct {
	pqConn
	socket *limitedSocket
	limit  time.Duration
	inTx   bool
}

func (c *readLimitConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.inTx || !isRead(query) {
		return c.pqConn.QueryContext(ctx, query, args)
	}
	c.socket.hold(ctx)
	ctx, cancel := context.WithCancel(ctx)
	// Cancelling is what ends the statement on a server that still listens.
	timer := time.AfterFunc(c.limit, cancel)
	rows, err := c.pqConn.QueryContext(ctx, query, args)
	timer.Stop()
	done := func() { c.socket.release(); cancel() }
	if err != nil {
		done()
		return nil, err
	}
	full, ok := rows.(pqRows)
	if !ok {
		done()
		_ = rows.Close()
		return nil, driver.ErrBadConn
	}
	return &readLimitRows{pqRows: full, done: done}, nil
}

func (c *readLimitConn) Ping(ctx context.Context) error {
	if c.inTx {
		return c.pqConn.Ping(ctx)
	}
	c.socket.hold(ctx)
	defer c.socket.release()
	return c.pqConn.Ping(ctx)
}

func (c *readLimitConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.socket.hold(ctx)
	defer c.socket.release()
	tx, err := c.pqConn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	c.inTx = true
	return readLimitTx{Tx: tx, conn: c}, nil
}

type readLimitTx struct {
	driver.Tx
	conn *readLimitConn
}

func (t readLimitTx) Commit() error {
	defer func() { t.conn.inTx = false }()
	return t.Tx.Commit()
}

func (t readLimitTx) Rollback() error {
	defer func() { t.conn.inTx = false }()
	return t.Tx.Rollback()
}

type readLimitRows struct {
	pqRows
	done func()
}

func (r *readLimitRows) Close() error {
	defer r.done()
	return r.pqRows.Close()
}

// isRead reports whether query only reads, so that giving up on it changes
// nothing: a SELECT, or a WITH that writes nowhere.
func isRead(query string) bool {
	words := strings.Fields(strings.ToUpper(query))
	if len(words) == 0 {
		return false
	}
	if words[0] == "SELECT" {
		return true
	}
	if words[0] != "WITH" {
		return false
	}
	for _, word := range words {
		switch strings.TrimLeft(word, "(") {
		case "INSERT", "UPDATE", "DELETE":
			return false
		}
	}
	return true
}
