// Package pgoncetest is a server that speaks just enough of Postgres to lose an answer. It needs no
// container, and every module that opens Postgres runs it with the lib/pq version it is built with.
package pgoncetest

import (
	"encoding/binary"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	sslRequest    = 80877103
	cancelRequest = 80877102
)

// Server has no TLS. It counts the statements that contain Mark and ends the connection instead of
// answering while Lose is above zero.
type Server struct {
	Addr         string
	Mark         string
	Lose         atomic.Int64
	Refuse       atomic.Bool // the login is refused
	Seen, Logins atomic.Int64
}

// Start starts a server that ends with the test.
func Start(t testing.TB, mark string) *Server {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	s := &Server{Addr: listener.Addr().String(), Mark: mark}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { defer func() { _ = conn.Close() }(); s.serve(conn) }()
		}
	}()
	return s
}

// DSN answers a server's address with this sslmode.
func DSN(sslmode string) func(*Server) string {
	return func(s *Server) string { return "postgres://u:p@" + s.Addr + "/d?sslmode=" + sslmode }
}

// Behind answers an address of two hosts, first and then the server. lib/pq knows this from 1.11.
func Behind(first *Server) func(*Server) string {
	return func(s *Server) string {
		_, a, _ := net.SplitHostPort(first.Addr)
		_, b, _ := net.SplitHostPort(s.Addr)
		return "host=127.0.0.1,127.0.0.1 port=" + a + "," + b + " user=u password=p dbname=d sslmode=disable"
	}
}

func (s *Server) serve(conn net.Conn) {
	if !s.login(conn) {
		return
	}
	session := &session{server: s}
	kind := make([]byte, 1)
	for {
		if _, err := io.ReadFull(conn, kind); err != nil {
			return
		}
		text, err := body(conn)
		if err != nil {
			return
		}
		answer, end := session.answer(kind[0], string(text))
		if end {
			return
		}
		if session.losing {
			continue
		}
		if _, err := conn.Write(answer); err != nil {
			return
		}
	}
}

// login answers the start of a connection and reports whether a session follows.
func (s *Server) login(conn net.Conn) bool {
	for {
		first, err := body(conn)
		if err != nil || len(first) < 4 {
			return false
		}
		switch binary.BigEndian.Uint32(first) {
		case sslRequest:
			_, _ = conn.Write([]byte("N"))
			continue
		case cancelRequest:
			return false
		}
		break
	}
	if s.Refuse.Load() {
		_, _ = conn.Write(message('E', []byte("SFATAL\x00C28000\x00Mrefused\x00\x00")...))
		return false
	}
	s.Logins.Add(1)
	_, _ = conn.Write(append(message('R', 0, 0, 0, 0), ready()...))
	return true
}

type session struct {
	server   *Server
	prepared string
	losing   bool // ends at the Sync, with everything read: bytes left over would reset the connection
}

// answer is what one message gets; end says the connection is closed instead.
func (c *session) answer(kind byte, text string) (answer []byte, end bool) {
	switch kind {
	case 'Q':
		if c.server.lost(text) {
			return nil, true
		}
		answer = append(append(columns(), row()...), ready()...)
	case 'P':
		c.prepared, answer = text, message('1')
	case 'D':
		answer = append(parameters(strings.Count(c.prepared, "$")), columns()...)
	case 'B':
		c.losing = c.server.lost(c.prepared)
		answer = message('2')
	case 'E':
		answer = row()
	case 'C':
		answer = message('3')
	case 'S':
		return ready(), c.losing
	case 'X':
		return nil, true
	}
	return answer, false
}

func (s *Server) lost(statement string) bool {
	if !strings.Contains(statement, s.Mark) {
		return false
	}
	s.Seen.Add(1)
	return s.Lose.Add(-1) >= 0
}

func body(from io.Reader) ([]byte, error) {
	size := make([]byte, 4)
	if _, err := io.ReadFull(from, size); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(size)
	if n < 4 || n > 1<<20 {
		return nil, io.ErrUnexpectedEOF
	}
	out := make([]byte, n-4)
	_, err := io.ReadFull(from, out)
	return out, err
}

func message(kind byte, content ...byte) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{kind}, uint32(len(content)+4)), content...)
}

func ready() []byte { return message('Z', 'I') }

// columns and row are one text column with the value 7.
func columns() []byte {
	return message('T', 0, 1, 'n', 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 25, 255, 255, 255, 255, 255, 255, 0, 0)
}

func row() []byte {
	return append(message('D', 0, 1, 0, 0, 0, 1, '7'), message('C', append([]byte("SELECT 1"), 0)...)...)
}

func parameters(n int) []byte {
	content := []byte{0, byte(n)}
	for range n {
		content = append(content, 0, 0, 0, 25)
	}
	return message('t', content...)
}
