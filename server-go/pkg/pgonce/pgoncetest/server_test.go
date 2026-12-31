package pgoncetest_test

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/pkg/pgonce/pgoncetest"
	"github.com/lib/pq"
)

func ping(t *testing.T, dsn string) error {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	return db.Ping()
}

func TestARefusedLoginIsTheServersOwnError(t *testing.T) {
	server := pgoncetest.Start(t, "marked")
	server.Refuse.Store(true)
	var refused *pq.Error
	if err := ping(t, pgoncetest.DSN("disable")(server)); !errors.As(err, &refused) || refused.Code != "28000" {
		t.Errorf("want code 28000, got %v", err)
	}
	if n := server.Logins.Load(); n != 0 {
		t.Errorf("%d logins, want none", n)
	}
}

func TestAClientThatInsistsOnTLSIsToldThereIsNone(t *testing.T) {
	server := pgoncetest.Start(t, "marked")
	if err := ping(t, pgoncetest.DSN("require")(server)); !errors.Is(err, pq.ErrSSLNotSupported) {
		t.Errorf("want %v, got %v", pq.ErrSSLNotSupported, err)
	}
}

// startup is the first message of a connection: its length, then content.
func startup(length uint32, content ...uint32) []byte {
	out := binary.BigEndian.AppendUint32(nil, length)
	for _, word := range content {
		out = binary.BigEndian.AppendUint32(out, word)
	}
	return out
}

// The server hangs up, without a word, on what opens no session.
func TestWhatOpensNoSessionIsHungUpOn(t *testing.T) {
	for name, first := range map[string][]byte{
		"a cancel request":         startup(16, 80877102, 1, 2),
		"a length below its own":   startup(2),
		"a length of over 1 MB":    startup(1<<20 + 1),
		"a message without a kind": startup(6, 0)[:6],
	} {
		t.Run(name, func(t *testing.T) {
			server := pgoncetest.Start(t, "marked")
			conn, err := net.Dial("tcp", server.Addr)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			if _, err := conn.Write(first); err != nil {
				t.Fatal(err)
			}
			if answer, err := io.ReadAll(conn); err != nil || len(answer) != 0 {
				t.Errorf("want a silent end, got %q and %v", answer, err)
			}
			if n := server.Logins.Load(); n != 0 {
				t.Errorf("%d logins, want none", n)
			}
		})
	}
}

func TestOnlyAMarkedStatementIsCountedAndLost(t *testing.T) {
	server := pgoncetest.Start(t, "marked")
	server.Lose.Store(1)
	db, err := sql.Open("postgres", pgoncetest.DSN("disable")(server))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var got string
	if err := db.QueryRow("SELECT other").Scan(&got); err != nil || got != "7" {
		t.Errorf("got %q and %v, want the answer 7", got, err)
	}
	if seen, lose := server.Seen.Load(), server.Lose.Load(); seen != 0 || lose != 1 {
		t.Errorf("counted %d, %d still to lose; want 0 and 1", seen, lose)
	}
}

func TestBehindNamesTheFirstHostBeforeTheServer(t *testing.T) {
	first, server := &pgoncetest.Server{Addr: "127.0.0.1:11"}, &pgoncetest.Server{Addr: "127.0.0.1:22"}
	want := "host=127.0.0.1,127.0.0.1 port=11,22 user=u password=p dbname=d sslmode=disable"
	if got := pgoncetest.Behind(first)(server); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
