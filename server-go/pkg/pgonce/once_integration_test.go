//go:build integration

package pgonce_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/dbconn"
	"github.com/excalibase/provisioning-poc/internal/pgkeepalive"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/testutil/answerlost"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
)

// unhurried is a time limit that no slow machine reaches: a pool that gives up on an honest 20 MB value says
// nothing about what is sent once. The limits are tested in internal/pgkeepalive and internal/projectdb.
const unhurried = time.Hour

var homes = map[string]func(string) (*sql.DB, error){
	"platform": func(dsn string) (*sql.DB, error) { return pgkeepalive.OpenDBWithReadLimit(dsn, unhurried) },
	"plain":    pgkeepalive.OpenDB,
	"customer": func(dsn string) (*sql.DB, error) { return projectdb.OpenPostgres(dsn, unhurried) },
}

func dsn(addr, app, ssl string) string {
	return "postgres://postgres:t@" + addr + "/postgres?application_name=" + app + "&sslmode=" + ssl
}

var serial atomic.Int64

func table(t testing.TB, admin *sql.DB) string {
	name := fmt.Sprintf("o_%d_%d", time.Now().UnixNano(), serial.Add(1))
	if _, err := admin.Exec("CREATE TABLE " + name + " (n int)"); err != nil {
		t.Fatal(err)
	}
	return name
}

// insert is an INSERT into a table of this file; rest is what follows the name.
func insert(tab, rest string) string { return "INSERT INTO " + tab + " " + rest }

func rowsOf(t testing.TB, db *sql.DB, tab string) int {
	t.Helper()
	return count(t, db, "SELECT count(*) FROM "+tab) //nolint:gosec // our own table name
}

func open(t testing.TB, home, d string) *sql.DB {
	db, err := homes[home](d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func count(t testing.TB, db *sql.DB, q string) (n int) {
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func eachHome(t *testing.T, run func(t *testing.T, home string, admin *sql.DB)) {
	needServer(t)
	for home := range homes {
		t.Run(home, func(t *testing.T) { run(t, home, open(t, "plain", dsn(address, "admin", "disable"))) })
	}
}

// writes is every way to write; arm loses the answer of the next statement.
var writes = map[string]func(db *sql.DB, tab string, arm func()) error{
	"Exec": func(db *sql.DB, tab string, arm func()) error {
		arm()
		_, e := db.Exec(insert(tab, "VALUES (1)"))
		return e
	},
	"ExecArgs": func(db *sql.DB, tab string, arm func()) error {
		arm()
		_, e := db.Exec(insert(tab, "VALUES ($1)"), 1)
		return e
	},
	"Query": func(db *sql.DB, tab string, arm func()) error {
		arm()
		rows, e := db.Query(insert(tab, "VALUES (1) RETURNING n"))
		if e == nil {
			rows.Next()
			e = rows.Err()
			_ = rows.Close()
		}
		return e
	},
	"QueryRow": func(db *sql.DB, tab string, arm func()) error {
		arm()
		var n int
		return db.QueryRow(insert(tab, "VALUES ($1) RETURNING n"), 1).Scan(&n)
	},
	"Prepared": func(db *sql.DB, tab string, arm func()) error {
		st, e := db.Prepare(insert(tab, "VALUES ($1)"))
		if e != nil {
			return e
		}
		arm()
		_, e = st.Exec(1)
		return e
	},
	"NewConnection": func(db *sql.DB, tab string, arm func()) error {
		db.SetMaxIdleConns(0)
		arm()
		_, e := db.Exec(insert(tab, "VALUES (1)"))
		return e
	},
}

func TestAWriteWhoseAnswerIsLostIsSentOnce(t *testing.T) {
	eachHome(t, func(t *testing.T, home string, admin *sql.DB) {
		for way, write := range writes {
			t.Run(way, func(t *testing.T) {
				tab := table(t, admin)
				r := answerlost.New(t, address, "INSERT")
				db := open(t, home, dsn(r.Addr, "x", "disable"))
				_ = db.Ping()
				err := write(db, tab, func() { r.Armed.Store(true) })
				if n := rowsOf(t, admin, tab); n != 1 || r.Lost.Load() != 1 {
					t.Errorf("%d rows, %d answers lost", n, r.Lost.Load())
				}
				if text, _ := dbconn.Connection(err); text != dbconn.Lost {
					t.Errorf("told %v", err)
				}
			})
		}
	})
}

// endOnceSaved ends the sessions of app as soon as their row is there, until the returned function is
// called; that one says how many sessions were ended.
func endOnceSaved(admin *sql.DB, app, tab string) (finish func() int) {
	done, stop := make(chan struct{}), make(chan struct{})
	// Only once the row is there, and each time it runs again.
	end := "SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE application_name = $1 AND state = 'active' AND EXISTS (SELECT 1 FROM " + tab + ")" //nolint:gosec // our own table name
	total := 0
	go func() {
		defer close(done)
		for {
			var ended int
			_ = admin.QueryRow(end, app).Scan(&ended)
			total += ended
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	return func() int { close(stop); <-done; return total }
}

// No relay: the server itself ends the session, as for an operator or a memory kill, with and without TLS.
func TestAScriptEndedByTheServerAfterItsCommitIsSentOnce(t *testing.T) {
	eachHome(t, func(t *testing.T, home string, admin *sql.DB) {
		for _, ssl := range []string{"disable", "require"} {
			tab, app := table(t, admin), fmt.Sprintf("v%d", time.Now().UnixNano())
			db := open(t, home, dsn(address, app, ssl))
			finish := endOnceSaved(admin, app, tab)
			// The script stays under way until it is ended; the sleep is never waited out.
			_, err := db.Exec("BEGIN; " + insert(tab, "VALUES (1)") + "; COMMIT; SELECT pg_sleep(60)")
			if finish() == 0 {
				t.Errorf("%s: no session was ended", ssl)
			}
			if n := rowsOf(t, admin, tab); n != 1 {
				t.Errorf("%s: %d rows, told %v", ssl, n, err)
			}
			if text, _ := dbconn.Connection(err); text != dbconn.Lost {
				t.Errorf("%s: told %v", ssl, err)
			}
		}
	})
}

func atOnce(n int, f func(i int) error) (failed []error) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f(i); err != nil {
				mu.Lock()
				failed = append(failed, err)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return failed
}

// endIdleThenWrite keeps 20 connections, has the server end them and writes on them, five times.
func endIdleThenWrite(t *testing.T, db, admin *sql.DB, app, tab, ssl string) {
	t.Helper()
	end := "SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE application_name='" + app + "'"
	left := "SELECT count(*) FROM pg_stat_activity WHERE application_name='" + app + "'"
	for round := 0; round < 5; round++ {
		endWhileKept(t, db, 20, func([]*sql.Conn) {
			if n := count(t, admin, end); n != 20 {
				t.Fatalf("%d of 20 kept connections ended", n)
			}
			// The server takes its time over it.
			waitFor(t, "the ended sessions to be gone", func() bool { return count(t, admin, left) == 0 })
		})
		if bad := atOnce(20, func(i int) error { _, e := db.Exec(insert(tab, "VALUES ($1)"), round*20+i); return e }); len(bad) > 0 {
			t.Errorf("%s: %d of 20 refused: %v", ssl, len(bad), bad[0])
		}
	}
}

func TestKeptConnectionsThatDiedWhileIdleAreNoticedByNobody(t *testing.T) {
	eachHome(t, func(t *testing.T, home string, admin *sql.DB) {
		for _, ssl := range []string{"disable", "require"} {
			tab, app := table(t, admin), fmt.Sprintf("i%d", time.Now().UnixNano())
			db := open(t, home, dsn(address, app, ssl))
			db.SetMaxIdleConns(20)
			db.SetMaxOpenConns(20)
			endIdleThenWrite(t, db, admin, app, tab, ssl)
			if n := rowsOf(t, admin, tab); n != 100 {
				t.Errorf("%s: %d rows, want 100", ssl, n)
			}
		}
	})
}

func TestAReadOfThePlatformWhoseAnswerIsLostIsStillAnswered(t *testing.T) {
	needServer(t)
	r := answerlost.New(t, address, "SELECT 7")
	db := open(t, "platform", dsn(r.Addr, "x", "disable"))
	r.Armed.Store(true)
	if n := count(t, db, "SELECT 7"); n != 7 || r.Lost.Load() != 1 {
		t.Error(n, r.Lost.Load())
	}
}

func TestTwoServersUnderABadLineSaveNothingTwice(t *testing.T) {
	eachHome(t, func(t *testing.T, home string, admin *sql.DB) {
		tab := table(t, admin)
		var pools []*sql.DB
		var relays []*answerlost.Relay
		for i := 0; i < 2; i++ {
			r := answerlost.New(t, address, "INSERT")
			r.Share.Store(100)
			db := open(t, home, dsn(r.Addr, "x", "disable"))
			db.SetMaxOpenConns(15)
			pools, relays = append(pools, db), append(relays, r)
		}
		var ok atomic.Int64
		bad := atOnce(1000, func(i int) error {
			_, err := pools[i%2].Exec(insert(tab, "VALUES ($1)"), i)
			if err == nil {
				ok.Add(1)
			} else if text, _ := dbconn.Connection(err); text == dbconn.Lost {
				return nil
			}
			return err
		})
		twice := count(t, admin, "SELECT count(*) FROM (SELECT n FROM "+tab+" GROUP BY n HAVING count(*) > 1) d")
		all := count(t, admin, "SELECT count(DISTINCT n) FROM "+tab)
		lost := relays[0].Lost.Load() + relays[1].Lost.Load()
		t.Logf("lost %d, saved twice %d, answered ok %d, saved %d", lost, twice, ok.Load(), all)
		if twice > 0 || len(bad) > 0 || all != 1000 || ok.Load()+lost != 1000 {
			t.Error("other errors", bad)
		}
	})
}

// twentyWriters is 20 people with 100 writes each, five of them also with a 20 MB value.
func twentyWriters(db *sql.DB, tab string) []error {
	big := strings.Repeat("x", 20<<20)
	return atOnce(20, func(i int) error {
		for j := 0; j < 100; j++ {
			if _, err := db.Exec(insert(tab, "VALUES ($1)"), i*100+j); err != nil {
				return err
			}
		}
		if i > 4 {
			return nil
		}
		var n int
		if err := db.QueryRow("SELECT length($1::text)", big).Scan(&n); err != nil || n != len(big) {
			return fmt.Errorf("big: %d %w", n, err)
		}
		return nil
	})
}

// errorsStayAsTheyWere checks an empty statement, a mistake and a time limit.
func errorsStayAsTheyWere(t *testing.T, db *sql.DB, tab string) {
	t.Helper()
	if _, err := db.Exec(""); err != nil {
		t.Error("empty", err)
	}
	_, err := db.Exec(insert(tab, "VALUES ('a')"))
	if e, ok := err.(*pq.Error); !ok || e.Code != "22P02" {
		t.Error("a mistake in the statement keeps the database's words:", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := db.ExecContext(ctx, "SELECT pg_sleep(5)"); err == nil {
		t.Error("no timeout")
	} else if text, broken := dbconn.Connection(err); broken {
		t.Error("a cancelled statement is told as", text, err)
	}
}

func copiesIn(t *testing.T, db *sql.DB, tab string) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	st, err := tx.Prepare(pq.CopyIn(tab, "n"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		if _, err := st.Exec(i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Exec(); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestHonestWorkKeepsItsConnections(t *testing.T) {
	eachHome(t, func(t *testing.T, home string, admin *sql.DB) {
		tab := table(t, admin)
		r := answerlost.New(t, address, "INSERT")
		db := open(t, home, dsn(r.Addr, "x", "disable"))
		db.SetMaxOpenConns(10)
		db.SetMaxIdleConns(10)
		if bad := twentyWriters(db, tab); len(bad) > 0 || r.Conns.Load() > 10 {
			t.Error(bad, r.Conns.Load(), "connections")
		}
		if n := rowsOf(t, admin, tab); n != 2000 {
			t.Error(n)
		}
		errorsStayAsTheyWere(t, db, tab)
		copiesIn(t, db, tab)
	})
}

func TestAWriteCutHalfwayUpIsNotSavedAndIsTold(t *testing.T) {
	eachHome(t, func(t *testing.T, home string, admin *sql.DB) {
		tab := table(t, admin)
		r := answerlost.New(t, address, "INSERT")
		db := open(t, home, dsn(r.Addr, "x", "disable"))
		_ = db.Ping()
		r.CutUpload.Store(true)
		r.Armed.Store(true)
		_, err := db.Exec(insert(tab, "VALUES (1)"))
		n := rowsOf(t, admin, tab)
		text, _ := dbconn.Connection(err)
		if n != 0 || text != dbconn.Lost {
			t.Error(n, err)
		}
	})
}

func TestADatabaseThatIsDownSaysNothingWasRun(t *testing.T) {
	eachHome(t, func(t *testing.T, home string, _ *sql.DB) {
		db := open(t, home, dsn("127.0.0.1:1", "x", "disable"))
		_, err := db.Exec("INSERT INTO x VALUES (1)")
		if text, _ := dbconn.Connection(err); text != dbconn.NotRun {
			t.Error(err)
		}
	})
}

// Postgres ends every session at once when one of its processes is killed, as in a restart; the address stays.
func TestAfterACrashOfTheServerNobodyIsRefused(t *testing.T) {
	eachHome(t, func(t *testing.T, home string, admin *sql.DB) {
		db := open(t, home, dsn(address, "x", "require"))
		db.SetMaxIdleConns(10)
		// The crash ends this one too: what follows it starts on new connections.
		admin.SetMaxIdleConns(0)
		endWhileKept(t, db, 10, func(kept []*sql.Conn) {
			var pid int
			if err := kept[0].QueryRowContext(context.Background(), "SELECT pg_backend_pid()").Scan(&pid); err != nil {
				t.Fatal(err)
			}
			containerexec.Must(context.Background(), t, server, []string{"kill", "-9", fmt.Sprint(pid)})
		})
		waitFor(t, "the server to answer again", func() bool { return admin.Ping() == nil })
		tab := table(t, admin)
		if bad := atOnce(10, func(i int) error { _, e := db.Exec(insert(tab, "VALUES ($1)"), i); return e }); len(bad) > 0 {
			t.Errorf("%d of 10 refused: %v", len(bad), bad[0])
		}
		if n := rowsOf(t, admin, tab); n != 10 {
			t.Error(n, "rows")
		}
	})
}
