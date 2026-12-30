// Package answerlost is a relay in front of a real Postgres that throws one answer away and ends that one
// connection; the server stays up. testutil/querycount instead takes the whole database away.
package answerlost

import (
	"bytes"
	"math/rand"
	"net"
	"sync/atomic"
	"testing"
)

// Relay lets a statement that contains what reach the server, throws its answer away and ends that one
// connection; the server stays up. share of 1000 statements are treated so; or the next one when armed.
type Relay struct {
	Addr        string
	what        []byte
	Armed       atomic.Bool
	Share       atomic.Int64
	CutUpload   atomic.Bool
	Lost, Conns atomic.Int64
}

// New starts a relay in front of server for statements that contain what.
func New(t testing.TB, server, what string) *Relay {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	r := &Relay{Addr: ln.Addr().String(), what: []byte(what)}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s, err := net.Dial("tcp", server)
			if err != nil {
				_ = c.Close()
				continue
			}
			r.Conns.Add(1)
			go r.pump(c, s)
		}
	}()
	return r
}

func (r *Relay) pump(c, s net.Conn) {
	var mute atomic.Bool
	go func() {
		b := make([]byte, 1<<20)
		parsed := false // the write itself comes with the Bind after its Parse
		for {
			n, err := c.Read(b)
			if n > 0 {
				hit := bytes.Contains(b[:n], r.what)
				fire := (b[0] == 'Q' && hit) || (b[0] == 'B' && parsed)
				parsed = parsed || (b[0] == 'P' && hit)
				if fire {
					if r.Armed.CompareAndSwap(true, false) || rand.Int63n(1000) < r.Share.Load() {
						if r.CutUpload.Load() {
							_, _ = s.Write(b[:n/2])
							_ = c.(*net.TCPConn).CloseWrite()
							_ = s.Close()
							return
						}
						mute.Store(true)
					}
				}
				_, _ = s.Write(b[:n])
			}
			if err != nil {
				_ = s.Close()
				return
			}
		}
	}()
	b := make([]byte, 1<<16)
	for {
		n, err := s.Read(b)
		if n > 0 && mute.Load() {
			r.Lost.Add(1)
			_ = c.(*net.TCPConn).CloseWrite() // a clean end, as a server gives
			_ = s.Close()
			return
		}
		if n > 0 {
			_, _ = c.Write(b[:n])
		}
		if err != nil {
			_ = c.Close()
			return
		}
	}
}
