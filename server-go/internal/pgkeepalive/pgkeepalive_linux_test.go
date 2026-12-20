package pgkeepalive

import (
	"context"
	"net"
	"net/url"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestOptionsAreBuiltFromTheNumbersThePoolsUse(t *testing.T) {
	want := "-c tcp_keepalives_idle=10 -c tcp_keepalives_interval=5 -c tcp_keepalives_count=3"
	if Options != want {
		t.Errorf("Options = %q, want %q", Options, want)
	}
}

func TestWithSession_URLGainsTheOptions(t *testing.T) {
	got := WithSession("postgres://platform:pw@db:5432/platform?sslmode=disable")
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	if opts := u.Query().Get("options"); opts != Options {
		t.Errorf("options = %q, want %q", opts, Options)
	}
}

func TestWithSession_KeyValueGainsTheOptionsAndKeepsItsOwn(t *testing.T) {
	if got := WithSession("host=db user=platform"); !strings.Contains(got, "options='"+Options+"'") {
		t.Errorf("got %q", got)
	}
	in := "host=db options='-c statement_timeout=5000'"
	if got := WithSession(in); got != in {
		t.Errorf("a string that sets options must be left as it is, got %q", got)
	}
}

// The client side of the same bound: a socket the listener dials must probe an
// idle peer after 10s and give up after 3 probes 5s apart, as the server does.
func TestDialer_ProbesALosslessPeerLikeThePools(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	conn, err := (Dialer{}).Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	raw, err := conn.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var idle, interval, count int
	if err := raw.Control(func(fd uintptr) {
		idle, _ = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_KEEPIDLE)
		interval, _ = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_KEEPINTVL)
		count, _ = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_KEEPCNT)
	}); err != nil {
		t.Fatal(err)
	}
	if idle != 10 || interval != 5 || count != 3 {
		t.Errorf("socket keepalive idle/interval/count = %d/%d/%d, want 10/5/3", idle, interval, count)
	}
}

// EXC-1039: probes stop while bytes are unacknowledged, so the socket needs
// its own limit for those.
func TestDialer_LimitsHowLongSentBytesMayStayUnacknowledged(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	d := Dialer{}
	for name, dial := range map[string]func() (net.Conn, error){
		"Dial":        func() (net.Conn, error) { return d.Dial("tcp", ln.Addr().String()) },
		"DialTimeout": func() (net.Conn, error) { return d.DialTimeout("tcp", ln.Addr().String(), time.Second) },
		"DialContext": func() (net.Conn, error) { return d.DialContext(context.Background(), "tcp", ln.Addr().String()) },
	} {
		conn, err := dial()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := userTimeout(t, conn.(*net.TCPConn)); got != 25000 {
			t.Errorf("%s: TCP_USER_TIMEOUT = %d ms, want 25000", name, got)
		}
		_ = conn.Close()
	}
}

// A single host may reach its database over a Unix socket: it takes no TCP option.
func TestDialer_LeavesAUnixSocketAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	conn, err := (Dialer{}).Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
}

// A pool opened here dials through Dialer, and a dsn the driver refuses is an
// error at once.
func TestOpenDB_DialsThroughTheDialer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	db, err := OpenDB("postgres://u:p@" + ln.Addr().String() + "/d?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	pinged := make(chan error, 1)
	go func() { pinged <- db.Ping() }()
	server := <-accepted
	// The server never answers, so the pool's socket is open while it is read.
	if got := userTimeoutToPort(t, ln.Addr().(*net.TCPAddr).Port); got != 25000 {
		t.Errorf("the pool's socket has TCP_USER_TIMEOUT = %d ms, want 25000", got)
	}
	_ = server.Close()
	if err := <-pinged; err == nil {
		t.Error("a server that hangs up is not a database")
	}
	if _, err := OpenDB("postgres://%zz"); err == nil {
		t.Error("an unreadable dsn opened a pool")
	}
}

// userTimeoutToPort finds this process's socket connected to port.
func userTimeoutToPort(t *testing.T, port int) int {
	t.Helper()
	for fd := 3; fd < 1024; fd++ {
		peer, err := unix.Getpeername(fd)
		if in4, ok := peer.(*unix.SockaddrInet4); err == nil && ok && in4.Port == port {
			ms, err := unix.GetsockoptInt(fd, unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT)
			if err != nil {
				t.Fatal(err)
			}
			return ms
		}
	}
	t.Fatalf("no socket connected to port %d", port)
	return 0
}

func userTimeout(t *testing.T, conn *net.TCPConn) int {
	t.Helper()
	raw, err := conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var ms int
	var getErr error
	if err := raw.Control(func(fd uintptr) {
		ms, getErr = unix.GetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT)
	}); err != nil || getErr != nil {
		t.Fatal(err, getErr)
	}
	return ms
}
