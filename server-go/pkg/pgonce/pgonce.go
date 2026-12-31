// Package pgonce makes a lib/pq connection that never lets a statement it sent be sent again.
//
// lib/pq answers driver.ErrBadConn when a connection ends, also after the statement was sent, and
// database/sql then runs the statement once more on another connection: one INSERT, two rows, no error.
// Here ErrBadConn is kept for a statement of which nothing was sent, and for a read where the caller
// says so. Any other is a LostError.
package pgonce

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/lib/pq"
)

// LostError is a connection that ended before the answer: the statement may have been carried out.
type LostError struct{}

func (LostError) Error() string {
	return "the connection to Postgres ended before the answer; the statement may have been carried out and was not sent again"
}

// Unwrap makes it a broken connection to code that looks for one, and never driver.ErrBadConn.
func (LostError) Unwrap() error { return io.ErrUnexpectedEOF }

// Dialer is what Connector dials through.
type Dialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// Connector opens connections for database/sql.
type Connector struct {
	inner  *pq.Connector
	dialer Dialer
	reads  Reads
}

// Reads says what happens to a read whose answer was lost.
type Reads int

const (
	// ReadsOnce never repeats: in a customer's database a SELECT may call a function that writes.
	ReadsOnce Reads = iota
	// ReadsAgain lets database/sql repeat a read (see IsRead): for our own database, whose statements we wrote.
	ReadsAgain
)

// NewConnector is pq.NewConnector for connections that send once.
func NewConnector(dsn string, dialer Dialer, reads Reads) (*Connector, error) {
	inner, err := pq.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	return &Connector{inner: inner, dialer: dialer, reads: reads}, nil
}

// Driver implements driver.Connector.
func (c *Connector) Driver() driver.Driver { return c.inner.Driver() }

// Connect implements driver.Connector.
func (c *Connector) Connect(ctx context.Context) (driver.Conn, error) {
	return c.ConnectThrough(ctx, c.dialer)
}

// ConnectThrough is Connect with a dialer of this one connection.
func (c *Connector) ConnectThrough(ctx context.Context, dialer Dialer) (*Conn, error) {
	counting := &countingDialer{Dialer: dialer}
	connector := *c.inner
	connector.Dialer(counting)
	conn, err := connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	full, ok := conn.(pqConn)
	socket := counting.last.Load()
	if !ok || socket == nil {
		_ = conn.Close()
		return nil, errors.New("pgonce: this lib/pq connection cannot be watched")
	}
	return &Conn{pqConn: full, socket: socket, reads: c.reads}, nil
}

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

// Conn is one session. database/sql uses it from one goroutine at a time.
type Conn struct {
	pqConn
	socket *countingSocket
	reads  Reads
}

// NetConn is the session's own socket, as the dialer gave it.
func (c *Conn) NetConn() net.Conn { return c.socket.Conn }

// ExecContext implements driver.ExecerContext.
func (c *Conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	before := c.socket.sent.Load()
	result, err := c.pqConn.ExecContext(ctx, query, args)
	return result, c.once(before, err)
}

// QueryContext implements driver.QueryerContext.
func (c *Conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	before := c.socket.sent.Load()
	rows, err := c.pqConn.QueryContext(ctx, query, args)
	if c.mayRepeat(query) {
		return rows, err
	}
	return rows, c.once(before, err)
}

func (c *Conn) mayRepeat(query string) bool { return c.reads == ReadsAgain && IsRead(query) }

// PrepareContext implements driver.ConnPrepareContext. Preparing changes nothing, so it may be repeated.
func (c *Conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	prepared, err := c.pqConn.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	// A COPY has no such methods; it only runs inside a transaction, which is never repeated.
	if full, ok := prepared.(pqStmt); ok {
		return &stmt{pqStmt: full, conn: c, repeat: c.mayRepeat(query)}, nil
	}
	return prepared, nil
}

// CheckNamedValue passes on what newer versions of lib/pq have.
func (c *Conn) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := c.pqConn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

// ResetSession runs when the pool hands out a connection it kept. One that ended meanwhile is found here,
// before anything is sent, so the pool takes another and nobody sees an error.
func (c *Conn) ResetSession(ctx context.Context) error {
	if err := c.pqConn.ResetSession(ctx); err != nil {
		return err
	}
	if !quiet(c.socket.Conn) {
		return driver.ErrBadConn
	}
	return nil
}

func (c *Conn) once(before uint64, err error) error {
	if errors.Is(err, driver.ErrBadConn) && c.socket.sent.Load() != before {
		return LostError{}
	}
	return err
}

type pqStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

type stmt struct {
	pqStmt
	conn   *Conn
	repeat bool
}

func (s *stmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	before := s.conn.socket.sent.Load()
	result, err := s.pqStmt.ExecContext(ctx, args)
	return result, s.conn.once(before, err)
}

func (s *stmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	before := s.conn.socket.sent.Load()
	rows, err := s.pqStmt.QueryContext(ctx, args)
	if s.repeat {
		return rows, err
	}
	return rows, s.conn.once(before, err)
}

// countingDialer remembers the last socket. When Connect returns, that is the session's: lib/pq from 1.11
// dials again within one login (sslmode prefer and allow, several hosts). A later one carries a cancel request.
type countingDialer struct {
	Dialer
	last atomic.Pointer[countingSocket]
}

func (d *countingDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := d.Dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	socket := &countingSocket{Conn: conn}
	d.last.Store(socket)
	return socket, nil
}

func (d *countingDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d *countingDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}

type countingSocket struct {
	net.Conn
	sent atomic.Uint64
}

func (s *countingSocket) Write(b []byte) (int, error) {
	n, err := s.Conn.Write(b)
	s.sent.Add(uint64(max(n, 0)))
	return n, err
}

// quiet reports whether the socket is open with nothing waiting to be read. A server that ended the session
// has closed it or left its reason there; anything else unasked for only costs a new connection.
func quiet(conn net.Conn) bool {
	for {
		wrapped, ok := conn.(interface{ NetConn() net.Conn })
		if !ok {
			break
		}
		conn = wrapped.NetConn()
	}
	raw, ok := conn.(syscall.Conn)
	if !ok {
		return false
	}
	control, err := raw.SyscallConn()
	if err != nil {
		return false
	}
	var peeked error
	// Control and not Read: a deadline of the last statement that has passed says nothing here.
	err = control.Control(func(fd uintptr) {
		var b [1]byte
		_, _, peeked = syscall.Recvfrom(int(fd), b[:], syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
	})
	return err == nil && (errors.Is(peeked, syscall.EAGAIN) || errors.Is(peeked, syscall.EINTR))
}

// commentLine is a line that is only a comment; a semicolon in it ends no statement.
var commentLine = regexp.MustCompile(`(?m)^\s*--.*$`)

// IsRead reports whether query only reads, so that giving up on it or sending it again changes nothing:
// one SELECT, or a WITH that writes nowhere. When in doubt it is not a read.
func IsRead(query string) bool {
	query = strings.TrimRight(commentLine.ReplaceAllString(query, ""), "; \t\r\n")
	words := strings.Fields(strings.ToUpper(strings.ReplaceAll(query, "(", " ( ")))
	if len(words) == 0 || strings.Contains(query, ";") {
		return false
	}
	if words[0] == "SELECT" {
		return true
	}
	if words[0] != "WITH" {
		return false
	}
	for _, word := range words {
		switch word {
		case "INSERT", "UPDATE", "DELETE", "MERGE":
			return false
		}
	}
	return true
}
