//go:build integration

package pgonce_test

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"syscall"
	"testing"
	"time"
)

// endWhileKept holds n connections of db while end ends their sessions, and gives them back to the pool
// only once every one of them has heard of it. A server told to end a session may take any time over it,
// and its last words may still be on their way.
func endWhileKept(t *testing.T, db *sql.DB, n int, end func(kept []*sql.Conn)) {
	t.Helper()
	ctx := context.Background()
	kept := make([]*sql.Conn, n)
	if bad := atOnce(n, func(i int) (err error) {
		if kept[i], err = db.Conn(ctx); err != nil {
			return err
		}
		_, err = kept[i].ExecContext(ctx, "SELECT 1")
		return err
	}); len(bad) > 0 {
		t.Fatal(bad)
	}
	defer func() {
		for _, c := range kept {
			_ = c.Close()
		}
	}()
	for i, c := range kept {
		if hasNews(t, c) {
			t.Fatal("connection", i, "had something to read before its session was ended")
		}
	}
	end(kept)
	for _, c := range kept {
		waitFor(t, "a connection to hear that its session ended", func() bool { return hasNews(t, c) })
	}
}

// waitFor looks until done, and fails the test when that never comes.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("waited a minute for", what)
		}
	}
}

// hasNews reports whether the socket of c has something to read, its end included. Nothing is taken off it.
func hasNews(t *testing.T, c *sql.Conn) (news bool) {
	t.Helper()
	err := c.Raw(func(session any) error {
		var conn net.Conn
		for wrapped, ok := session.(interface{ NetConn() net.Conn }); ok; wrapped, ok = conn.(interface{ NetConn() net.Conn }) {
			conn = wrapped.NetConn()
		}
		socket, ok := conn.(syscall.Conn)
		if !ok {
			return errors.New("no socket under this connection")
		}
		raw, err := socket.SyscallConn()
		if err != nil {
			return err
		}
		return raw.Control(func(fd uintptr) {
			var b [1]byte
			_, _, peeked := syscall.Recvfrom(int(fd), b[:], syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
			news = !errors.Is(peeked, syscall.EAGAIN) && !errors.Is(peeked, syscall.EINTR)
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return news
}
