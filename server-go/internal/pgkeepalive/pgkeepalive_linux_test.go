package pgkeepalive

import (
	"net"
	"net/url"
	"strings"
	"syscall"
	"testing"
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
