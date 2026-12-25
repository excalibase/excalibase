// Package fakesql is a database/sql driver with no database behind it, for tests of who uses a connection and when:
// every call that reaches the session is recorded, and a test decides what each one does.
package fakesql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
)

// What a session records besides the text of each statement.
const (
	Commit   = "COMMIT"
	Rollback = "ROLLBACK"
	// AutomaticRollback is a ROLLBACK database/sql sent from a goroutine of its own because the context of the
	// transaction was cancelled: it can close a sql.Conn while its caller is still using it.
	AutomaticRollback = "ROLLBACK (by database/sql)"
)

// DB is the fake server. Set the hooks before the first call.
type DB struct {
	// Exec runs a statement; nil succeeds.
	Exec func(query string) error
	// Query answers a statement with one row of these values; nil answers no row.
	Query func(query string) ([]driver.Value, error)
	// Commit is what a COMMIT returns; nil succeeds.
	Commit func() error
	// Rollback is what a ROLLBACK returns; nil succeeds. driver.ErrBadConn is what lib/pq says after a cancel.
	Rollback func() error

	mu       sync.Mutex
	calls    []string
	connects int
}

// Connects is how many sessions were opened.
func (d *DB) Connects() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.connects
}

// Open is a pool on the fake server.
func (d *DB) Open() *sql.DB { return sql.OpenDB(connector{d}) }

// Calls is every statement the server was sent, in order.
func (d *DB) Calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

// Sent is whether a statement starting with prefix was sent.
func (d *DB) Sent(prefix string) bool {
	return slices.ContainsFunc(d.Calls(), func(call string) bool { return strings.HasPrefix(call, prefix) })
}

func (d *DB) record(call string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, call)
}

func (d *DB) exec(query string) error {
	d.record(query)
	if d.Exec == nil {
		return nil
	}
	return d.Exec(query)
}

func (d *DB) query(query string) (driver.Rows, error) {
	d.record(query)
	if d.Query == nil {
		return &rows{}, nil
	}
	values, err := d.Query(query)
	if err != nil {
		return nil, err
	}
	return &rows{values: values}, nil
}

type connector struct{ db *DB }

func (c connector) Connect(context.Context) (driver.Conn, error) {
	c.db.mu.Lock()
	defer c.db.mu.Unlock()
	c.db.connects++
	return &conn{db: c.db}, nil
}

func (c connector) Driver() driver.Driver { return c }
func (c connector) Open(string) (driver.Conn, error) {
	return c.Connect(context.Background())
}

// conn resets and validates itself, as lib/pq and the MySQL driver do, so database/sql keeps it after a rollback
// unless the rollback says it is bad.
type conn struct{ db *DB }

func (c *conn) Prepare(query string) (driver.Stmt, error)                    { return &stmt{db: c.db, query: query}, nil }
func (c *conn) Close() error                                                 { return nil }
func (c *conn) Begin() (driver.Tx, error)                                    { return &tx{c.db}, nil }
func (c *conn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) { return &tx{c.db}, nil }
func (c *conn) ResetSession(context.Context) error                           { return nil }
func (c *conn) IsValid() bool                                                { return true }

func (c *conn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if err := c.db.exec(query); err != nil {
		return nil, err
	}
	return driver.RowsAffected(1), nil
}

func (c *conn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	return c.db.query(query)
}

type stmt struct {
	db    *DB
	query string
}

func (s *stmt) Close() error  { return nil }
func (s *stmt) NumInput() int { return -1 }

func (s *stmt) Exec([]driver.Value) (driver.Result, error) {
	if err := s.db.exec(s.query); err != nil {
		return nil, err
	}
	return driver.RowsAffected(1), nil
}

func (s *stmt) Query([]driver.Value) (driver.Rows, error) { return s.db.query(s.query) }

type tx struct{ db *DB }

func (t *tx) Commit() error {
	t.db.record(Commit)
	if t.db.Commit == nil {
		return nil
	}
	return t.db.Commit()
}

func (t *tx) Rollback() error {
	call := Rollback
	if strings.Contains(string(debug.Stack()), "(*Tx).awaitDone") {
		call = AutomaticRollback
	}
	t.db.record(call)
	if t.db.Rollback == nil {
		return nil
	}
	return t.db.Rollback()
}

// rows is at most one row.
type rows struct {
	values []driver.Value
	read   bool
}

func (r *rows) Columns() []string { return make([]string, len(r.values)) }
func (r *rows) Close() error      { return nil }

func (r *rows) Next(dest []driver.Value) error {
	if r.values == nil || r.read {
		return io.EOF
	}
	copy(dest, r.values)
	r.read = true
	return nil
}
