package pgkeepalive_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/pgkeepalive"
)

// EXC-1447: a login the server never answers is a break, and the log can name it; a caller that had
// already left is not one.
func TestALoginToASilentServerIsCountedAsABreak(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	db, err := pgkeepalive.OpenDBWithReadLimit("postgres://u:p@"+listener.Addr().String()+"/d?sslmode=disable", 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	before := pgkeepalive.Breaks()
	if err := db.PingContext(gone); err == nil || pgkeepalive.Breaks() != before {
		t.Fatalf("a caller that left: err=%v, counted %d", err, pgkeepalive.Breaks()-before)
	}
	if err := db.Ping(); err == nil || pgkeepalive.Breaks() == before {
		t.Fatalf("a silent server: err=%v, counted %d", err, pgkeepalive.Breaks()-before)
	}
	if pgkeepalive.LastBreak() == "" {
		t.Fatal("the break has no words for the log")
	}
}
