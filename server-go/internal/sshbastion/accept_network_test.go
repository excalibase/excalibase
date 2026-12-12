package sshbastion

import (
	"context"
	"net"
	"strconv"
	"sync"
	"testing"
)

// addrConn plays a client address the loopback cannot: an IPv6 block.
type addrConn struct {
	net.Conn
	remote net.Addr
}

func (c addrConn) RemoteAddr() net.Addr { return c.remote }

// admitFrom offers the server one connection from ip and reports whether it
// was served rather than dropped. The client end is closed, so a served
// connection ends at once and frees its slots.
func admitFrom(t *testing.T, s *Server, ip string) bool {
	t.Helper()
	client, server := net.Pipe()
	_ = client.Close()
	before := s.Stats().DroppedConnections
	var conns sync.WaitGroup
	s.admit(context.Background(), &conns, addrConn{Conn: server, remote: &net.TCPAddr{IP: net.ParseIP(ip), Port: 40000}})
	conns.Wait()
	return s.Stats().DroppedConnections == before
}

func rateLimitedServer(t *testing.T) *Server {
	t.Helper()
	s, err := New(Config{HostKey: newHostKey(t), Keys: newFakeKeys(), Authorizer: allowAll(), Dialer: &fakeDialer{}, Reports: &fakeSink{}, DenyList: &fakeDeny{}, Events: &fakeEvents{}, Rechecker: &fakeRecheck{},
		AcceptPerSecond: 0.001, AcceptBurst: 1})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// EXC-966: a client that owns a whole block rotates through its addresses, a
// fresh host bucket each time. The block (an IPv6 /48, an IPv4 /24) has its own,
// larger bucket, so the rotation is bounded; another block is unaffected.
func TestTheAcceptRateHoldsAcrossAnAddressBlock(t *testing.T) {
	blocks := map[string]struct {
		host  func(n int) string
		other string
	}{
		"ipv6 /64s of one /48":  {func(n int) string { return "2001:db8:1:" + strconv.FormatInt(int64(n), 16) + "::1" }, "2001:db8:2::1"},
		"ipv4 hosts of one /24": {func(n int) string { return "198.51.100." + strconv.Itoa(n+1) }, "198.51.101.1"},
	}
	for name, block := range blocks {
		t.Run(name, func(t *testing.T) {
			s := rateLimitedServer(t)
			allowed := s.limits.acceptBurst * networkAcceptShare
			served := 0
			for n := range allowed + 10 {
				if admitFrom(t, s, block.host(n)) {
					served++
				}
			}
			if served != allowed {
				t.Fatalf("one block was served %d connections, want its bucket of %d", served, allowed)
			}
			if !admitFrom(t, s, block.other) {
				t.Fatal("another block was dropped")
			}
		})
	}
}

// The host bucket still applies inside a block with room.
func TestTheAcceptRateStillHoldsPerHost(t *testing.T) {
	s := rateLimitedServer(t)
	if !admitFrom(t, s, "2001:db8:1:1::1") {
		t.Fatal("the first connection was dropped")
	}
	if admitFrom(t, s, "2001:db8:1:1::2") {
		t.Fatal("a second address of one /64 got a fresh burst")
	}
}
