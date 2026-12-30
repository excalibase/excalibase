// Package querycount counts the statements a test's program sends to Postgres. It is a relay between
// the two, so the product code runs unchanged and no query is missed, whoever sends it.
package querycount

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The messages of the Postgres protocol that run a statement: a simple query, and an execute.
const (
	simpleQuery = 'Q'
	execute     = 'E'
)

// Counter is a running relay and what has passed through it.
type Counter struct {
	statements atomic.Int64
	// cutAt is the statement at which the database goes away; 0 is never.
	cutAt atomic.Int64
	away  atomic.Bool
	open  sync.Map
	// gate makes a cut, Heal and letting a connection in happen one at a time.
	gate   sync.Mutex
	heals  int
	loseAt atomic.Int64
	mute   atomic.Bool
	// losing ends the connections a moment after the answer was thrown away.
	losing atomic.Pointer[time.Timer]
}

// LoseAnswerAt lets the k-th statement reach the database and throws its answer away.
func (c *Counter) LoseAnswerAt(k int64) { c.loseAt.Store(c.statements.Load() + k) }

type mutedWriter struct {
	io.Writer
	c *Counter
}

func (m mutedWriter) Write(b []byte) (int, error) {
	if m.c.mute.Load() {
		return len(b), nil
	}
	return m.Writer.Write(b)
}

// CutAt makes the database go away as the k-th statement from here is sent: every connection ends and
// none is let in until Heal.
func (c *Counter) CutAt(k int64) { c.cutAt.Store(c.statements.Load() + k) }

// Cut reports whether the database is away.
func (c *Counter) Cut() bool { return c.away.Load() }

// Heal brings the database back.
func (c *Counter) Heal() {
	c.gate.Lock()
	defer c.gate.Unlock()
	c.heals++
	// A cut still to come must not land on what runs after this.
	if timer := c.losing.Swap(nil); timer != nil {
		timer.Stop()
	}
	c.cutAt.Store(0)
	c.loseAt.Store(0)
	c.mute.Store(false)
	c.away.Store(false)
}

// drop is called with gate held, so Heal returns only when every connection of the cut is closed.
func (c *Counter) drop() {
	c.away.Store(true)
	c.open.Range(func(conn, _ any) bool { _ = conn.(net.Conn).Close(); c.open.Delete(conn); return true })
}

// cutReached drops the database when statement n is the one to cut at, or a later one.
func (c *Counter) cutReached(n int64) bool {
	c.gate.Lock()
	defer c.gate.Unlock()
	if at := c.cutAt.Load(); at == 0 || n < at {
		return false
	}
	c.drop()
	return true
}

// loseSoon drops the database a moment from now, unless it is healed first.
func (c *Counter) loseSoon() {
	c.gate.Lock()
	defer c.gate.Unlock()
	heals := c.heals
	c.losing.Store(time.AfterFunc(200*time.Millisecond, func() {
		c.gate.Lock()
		defer c.gate.Unlock()
		if c.heals == heals {
			c.drop()
		}
	}))
}

// letIn passes client on to the server, unless the database is away.
func (c *Counter) letIn(client net.Conn, server string) {
	c.gate.Lock()
	defer c.gate.Unlock()
	if c.away.Load() {
		_ = client.Close()
		return
	}
	upstream, err := net.Dial("tcp", server)
	if err != nil {
		_ = client.Close()
		return
	}
	c.open.Store(client, true)
	c.open.Store(upstream, true)
	go func() { _, _ = io.Copy(mutedWriter{client, c}, upstream); _ = client.Close() }()
	go func() { _ = c.forward(upstream, client); _ = upstream.Close() }()
}

// Statements is how many statements have been run since the relay started.
func (c *Counter) Statements() int64 { return c.statements.Load() }

// Of is how many statements work ran.
func (c *Counter) Of(work func()) int64 {
	before := c.Statements()
	work()
	return c.Statements() - before
}

// Relay starts a relay in front of the database dsn names, a postgres:// address without TLS, and
// answers the address to use in its place. The test's end closes it.
func Relay(t testing.TB, dsn string) (string, *Counter) {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Host == "" || parsed.Query().Get("sslmode") != "disable" {
		t.Fatal("querycount: the database address must be a postgres:// address with sslmode=disable")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("querycount: listen: %v", err)
	}
	counter, server := &Counter{}, parsed.Host
	t.Cleanup(func() {
		_ = listener.Close()
		counter.open.Range(func(conn, _ any) bool { _ = conn.(net.Conn).Close(); return true })
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			counter.letIn(client, server)
		}
	}()
	parsed.Host = listener.Addr().String()
	return parsed.String(), counter
}

// forward passes the client's messages on, counting each before the server can answer it.
func (c *Counter) forward(server io.Writer, client io.Reader) error {
	// The first message has no type byte: a length, then the rest.
	if err := copyMessage(server, client, nil); err != nil {
		return err
	}
	kind := make([]byte, 1)
	for {
		if _, err := io.ReadFull(client, kind); err != nil {
			return err
		}
		if kind[0] == simpleQuery || kind[0] == execute {
			n := c.statements.Add(1)
			if c.cutReached(n) {
				return io.ErrClosedPipe
			}
			if at := c.loseAt.Load(); at != 0 && n == at {
				c.mute.Store(true)
				c.loseSoon()
			}
		}
		if err := copyMessage(server, client, kind); err != nil {
			return err
		}
	}
}

const maxMessage = 64 << 20

func copyMessage(server io.Writer, client io.Reader, kind []byte) error {
	length := make([]byte, 4)
	if _, err := io.ReadFull(client, length); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(length)
	if size < 4 || size > maxMessage {
		return fmt.Errorf("querycount: a message of %d bytes", size)
	}
	body := make([]byte, size-4)
	if _, err := io.ReadFull(client, body); err != nil {
		return err
	}
	_, err := server.Write(append(append(append([]byte{}, kind...), length...), body...))
	return err
}
