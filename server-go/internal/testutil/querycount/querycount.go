// Package querycount counts the statements a test's program sends to Postgres. It is a relay between
// the two, so the product code runs unchanged and no query is missed, whoever sends it.
package querycount

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
)

// The messages of the Postgres protocol that run a statement, a simple query and an execute, and the one
// that carries the text of what is executed.
const (
	simpleQuery = 'Q'
	execute     = 'E'
	parse       = 'P'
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
	loseAt atomic.Int64
	// loseSaveOf is the text whose COMMIT loses its answer; nil is none.
	loseSaveOf atomic.Pointer[string]
	// muted is the connection whose next answer is thrown away, and ends the database.
	muted atomic.Pointer[net.Conn]
}

// LoseAnswerAt lets the k-th statement reach the database and throws its answer away.
func (c *Counter) LoseAnswerAt(k int64) { c.loseAt.Store(c.statements.Load() + k) }

// LoseAnswerOfSave lets the COMMIT of the next transaction that runs statement reach the database and throws
// its answer away. It finds the save by what it is: how many statements run before it can change from one
// request to the next, when a cache in front of them expires.
func (c *Counter) LoseAnswerOfSave(statement string) { c.loseSaveOf.Store(&statement) }

type mutedWriter struct {
	client net.Conn
	c      *Counter
}

func (m mutedWriter) Write(b []byte) (int, error) {
	if m.c.answerLost(m.client) {
		return len(b), nil
	}
	return m.client.Write(b)
}

// answerLost drops the database when client's is the answer to lose. The server has given it, so what the
// statement did is done.
func (c *Counter) answerLost(client net.Conn) bool {
	c.gate.Lock()
	defer c.gate.Unlock()
	if at := c.muted.Load(); at == nil || *at != client {
		return false
	}
	c.drop()
	return true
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
	// A cut still to come must not land on what runs after this.
	c.cutAt.Store(0)
	c.loseAt.Store(0)
	c.loseSaveOf.Store(nil)
	c.muted.Store(nil)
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
	conn, _ := client.(net.Conn)
	// The first message has no type byte: a length, then the rest.
	first, err := readBody(client)
	if err != nil {
		return err
	}
	if err := writeMessage(server, nil, first); err != nil {
		return err
	}
	kind, saves := make([]byte, 1), false
	for {
		if _, err := io.ReadFull(client, kind); err != nil {
			return err
		}
		body, err := readBody(client)
		if err != nil {
			return err
		}
		if of := c.loseSaveOf.Load(); of != nil && (kind[0] == simpleQuery || kind[0] == parse) {
			if saves && bytes.HasPrefix(body, []byte("COMMIT")) {
				c.muted.Store(&conn)
			}
			// What a transaction ran is forgotten when the next one begins.
			saves = (saves && !bytes.HasPrefix(body, []byte("BEGIN"))) || bytes.Contains(body, []byte(*of))
		}
		if kind[0] == simpleQuery || kind[0] == execute {
			n := c.statements.Add(1)
			if c.cutReached(n) {
				return io.ErrClosedPipe
			}
			if at := c.loseAt.Load(); at != 0 && n == at {
				c.muted.Store(&conn)
			}
		}
		if err := writeMessage(server, kind, body); err != nil {
			return err
		}
	}
}

const maxMessage = 64 << 20

// readBody reads a message's length and what follows it.
func readBody(client io.Reader) ([]byte, error) {
	length := make([]byte, 4)
	if _, err := io.ReadFull(client, length); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(length)
	if size < 4 || size > maxMessage {
		return nil, fmt.Errorf("querycount: a message of %d bytes", size)
	}
	body := make([]byte, size-4)
	_, err := io.ReadFull(client, body)
	return body, err
}

func writeMessage(server io.Writer, kind, body []byte) error {
	message := binary.BigEndian.AppendUint32(append([]byte{}, kind...), uint32(len(body)+4))
	_, err := server.Write(append(message, body...))
	return err
}
