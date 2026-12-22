package projectdb

import (
	"context"
	"net"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// socketOptions reads the dead-peer options back from the socket under a
// deadlineConn.
func socketOptions(t *testing.T, conn net.Conn) map[int]int {
	t.Helper()
	tcp, ok := conn.(*deadlineConn).Conn.(*net.TCPConn)
	if !ok {
		t.Fatal("the wrapped socket is not TCP")
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]int{}
	if err := raw.Control(func(fd uintptr) {
		for _, option := range []int{unix.TCP_USER_TIMEOUT, syscall.TCP_KEEPIDLE, syscall.TCP_KEEPINTVL, syscall.TCP_KEEPCNT} {
			got[option], _ = unix.GetsockoptInt(int(fd), unix.IPPROTO_TCP, option)
		}
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

// EXC-1043: probes stop while sent bytes are unacknowledged, so a migration
// socket needs the platform's own limit for those, or it waits about 16
// minutes on a server that vanished. Every way the driver dials gets it.
func TestBoundedDialer_SetsUnackedTimeoutAndProbes(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	address := ln.Addr().String()
	d := boundedDialer{timeout: MigrationIOTimeout}
	want := map[int]int{unix.TCP_USER_TIMEOUT: 25000, syscall.TCP_KEEPIDLE: 10, syscall.TCP_KEEPINTVL: 5, syscall.TCP_KEEPCNT: 3}
	for name, dial := range map[string]func() (net.Conn, error){
		"Dial":        func() (net.Conn, error) { return d.Dial("tcp", address) },
		"DialTimeout": func() (net.Conn, error) { return d.DialTimeout("tcp", address, time.Second) },
		"DialContext": func() (net.Conn, error) { return d.DialContext(context.Background(), "tcp", address) },
	} {
		conn, err := dial()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for option, value := range socketOptions(t, conn) {
			if value != want[option] {
				t.Errorf("%s: socket option %d = %d, want %d", name, option, value, want[option])
			}
		}
		_ = conn.Close()
	}
}
