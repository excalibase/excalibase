package sshbastion

import (
	"bufio"
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// remoteAs makes an accepted connection appear to come from addr.
type remoteAs struct {
	net.Conn
	addr net.Addr
}

func (r remoteAs) RemoteAddr() net.Addr { return r.addr }

type listenerFrom struct {
	net.Listener
	addr     net.Addr
	accepted atomic.Int64
}

func (l *listenerFrom) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.accepted.Add(1)
	return remoteAs{Conn: conn, addr: l.addr}, nil
}

func serveFrom(t *testing.T, ip string) (*Server, *listenerFrom, func()) {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := &listenerFrom{Listener: inner, addr: &net.TCPAddr{IP: net.ParseIP(ip), Port: 40000}}
	server := newBareServer(t, func(cfg *Config) {
		cfg.AcceptPerSecond, cfg.AcceptBurst = 1000, 1000
		cfg.MaxPendingHandshakesPerSource, cfg.MaxPendingHandshakes, cfg.PendingDropStart = 100, 1000, 1000
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(ctx, ln) }()
	return server, ln, func() { cancel(); <-done }
}

// connectAndClose is a kubelet tcpSocket probe: it connects, sends nothing and hangs up.
func connectAndClose(t *testing.T, addr string) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _ = bufio.NewReader(conn).ReadString('\n')
	_ = conn.Close()
}

// The chart probes the SSH port with tcpSocket from the node: about 45 such
// connections in five minutes. They say nothing about what address a client has.
func TestProbesThatSendNothingDoNotRaiseTheNoClientAddressAlarm(t *testing.T) {
	server, ln, stop := serveFrom(t, "10.42.0.1")
	defer stop()
	for range defaultSourceWatchMinimum + 5 {
		connectAndClose(t, ln.Listener.Addr().String())
	}
	stop()
	if err := server.Ready(); err != nil {
		t.Fatalf("probes from the node turned the bastion unready: %v", err)
	}
}

// The control: the same connections, once they speak SSH, are clients whose
// address was lost on the way, and the alarm is real.
func TestConnectionsThatSpeakFromANodeAddressStillRaiseTheAlarm(t *testing.T) {
	server, ln, stop := serveFrom(t, "10.42.0.1")
	defer stop()
	for range defaultSourceWatchMinimum {
		conn, err := net.Dial("tcp", ln.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, _ = bufio.NewReader(conn).ReadString('\n')
		_, _ = conn.Write([]byte("SSH-2.0-test\r\n"))
		defer conn.Close()
	}
	deadline := time.Now().Add(5 * time.Second)
	for server.Ready() == nil {
		if time.Now().After(deadline) {
			t.Fatal("connections that sent data from a node address never turned the bastion unready")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A banned connection is closed before it can send anything. A ban on a node
// address (a public one is not spared) must not hide that the client address
// was lost: everyone behind it is being refused.
func TestBannedConnectionsFromANodeAddressStillRaiseTheAlarm(t *testing.T) {
	server, ln, stop := serveFrom(t, "10.42.0.1")
	defer stop()
	server.applyDenyPage(DenyPage{Cursor: "1", Snapshot: true, Entries: []DenyEntry{{CIDR: "10.42.0.1/32", ExpiresAt: time.Now().Add(time.Hour)}}})
	for range defaultSourceWatchMinimum {
		connectAndClose(t, ln.Listener.Addr().String())
	}
	stop()
	if server.Ready() == nil {
		t.Fatal("banned connections from a node address never turned the bastion unready")
	}
}
