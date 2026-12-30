//go:build integration

package pgkeepalive_test

import (
	"context"
	"database/sql"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/pgkeepalive"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgtemplate"
)

const limit = 500 * time.Millisecond

var databases = pgtemplate.New(func(string) error { return nil })

// limitedPool is one session with a read limit, and a second pool that can hold a lock against it.
func limitedPool(t *testing.T) (limited, other *sql.DB) {
	t.Helper()
	dsn := databases.Database(t)
	limited, err := pgkeepalive.OpenDBWithReadLimit(dsn, limit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = limited.Close() })
	limited.SetMaxOpenConns(1)
	other, err = pgkeepalive.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if _, err := limited.Exec(`CREATE TABLE held (id int)`); err != nil {
		t.Fatal(err)
	}
	return limited, other
}

func lock(t *testing.T, other *sql.DB) (release func()) {
	t.Helper()
	tx, err := other.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`LOCK TABLE held IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	return func() { _ = tx.Rollback() }
}

func count(q interface {
	QueryRow(query string, args ...any) *sql.Row
}) error {
	var n int
	return q.QueryRow(`SELECT count(*) FROM held`).Scan(&n)
}

func TestAReadOfALockedTableEndsAtTheLimitAndTheSessionGoesOn(t *testing.T) {
	limited, other := limitedPool(t)
	release := lock(t, other)
	defer release()
	started := time.Now()
	if err := count(limited); err == nil {
		t.Fatal("a locked table was read")
	}
	if took := time.Since(started); took < limit || took > 10*limit {
		t.Errorf("ended after %s, the limit is %s", took, limit)
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit/5)
	defer cancel()
	started = time.Now()
	if _, err := limited.ExecContext(ctx, `SELECT 1`); err != nil {
		t.Errorf("a statement that waits for nothing: %v", err)
	}
	var n int
	if err := limited.QueryRowContext(ctx, `SELECT count(*) FROM held`).Scan(&n); err == nil || time.Since(started) >= limit {
		t.Errorf("a caller with less time left waited %s: %v", time.Since(started), err)
	}
	release()
	if err := count(limited); err != nil {
		t.Errorf("after the lock is gone: %v", err)
	}
	if err := limited.Ping(); err != nil {
		t.Errorf("ping: %v", err)
	}
}

// Only a read outside a transaction is limited; the same wait is longer than the limit here.
func TestAWriteAndAReadInsideATransactionWaitLongerThanTheLimit(t *testing.T) {
	for name, work := range map[string]func(*sql.DB) error{
		"write": func(db *sql.DB) error { _, err := db.Exec(`INSERT INTO held VALUES (1)`); return err },
		"write that answers": func(db *sql.DB) error {
			var id int
			return db.QueryRow(`INSERT INTO held VALUES (2) RETURNING id`).Scan(&id)
		},
		"read in a committed transaction": func(db *sql.DB) error {
			tx, err := db.Begin()
			if err != nil {
				return err
			}
			if err := count(tx); err != nil {
				_ = tx.Rollback()
				return err
			}
			return tx.Commit()
		},
	} {
		t.Run(name, func(t *testing.T) {
			limited, other := limitedPool(t)
			release := lock(t, other)
			time.AfterFunc(3*limit, release)
			started := time.Now()
			if err := work(limited); err != nil {
				t.Fatalf("cut off after %s: %v", time.Since(started), err)
			}
			if took := time.Since(started); took < 2*limit {
				t.Errorf("nothing was waited for, %s", took)
			}
		})
	}
}

func TestAfterARolledBackTransactionReadsAreLimitedAgain(t *testing.T) {
	limited, other := limitedPool(t)
	tx, err := limited.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := count(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	defer lock(t, other)()
	if err := count(limited); err == nil {
		t.Fatal("a locked table was read")
	}
}

// A server that takes the connection and never says a word ends the login too, at the caller's own time if that is sooner.
func TestALoginAtASilentServerEnds(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	silent := url.URL{Scheme: "postgres", User: url.UserPassword("u", "p"), Host: listener.Addr().String(), Path: "/d", RawQuery: "sslmode=disable"}
	db, err := pgkeepalive.OpenDBWithReadLimit(silent.String(), limit)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	withDeadline := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		return db.PingContext(ctx)
	}
	for name, ping := range map[string]func() error{"no deadline": db.Ping, "a deadline": withDeadline} {
		started := time.Now()
		if err := ping(); err == nil {
			t.Errorf("%s: a silent server answered", name)
		}
		if took := time.Since(started); took > 15*limit {
			t.Errorf("%s: still waiting after %s", name, took)
		}
	}
	if _, err := pgkeepalive.OpenDBWithReadLimit("postgres://%zz", limit); err == nil {
		t.Error("an address that cannot be read was accepted")
	}
}
