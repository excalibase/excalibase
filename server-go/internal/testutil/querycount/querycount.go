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
)

// The messages of the Postgres protocol that run a statement: a simple query, and an execute.
const (
	simpleQuery = 'Q'
	execute     = 'E'
)

// Counter is a running relay and what has passed through it.
type Counter struct {
	statements atomic.Int64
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
	var open sync.Map
	t.Cleanup(func() {
		_ = listener.Close()
		open.Range(func(conn, _ any) bool { _ = conn.(net.Conn).Close(); return true })
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			upstream, err := net.Dial("tcp", server)
			if err != nil {
				_ = client.Close()
				continue
			}
			open.Store(client, true)
			open.Store(upstream, true)
			go func() { _, _ = io.Copy(client, upstream); _ = client.Close() }()
			go func() { _ = counter.forward(upstream, client); _ = upstream.Close() }()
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
			c.statements.Add(1)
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
