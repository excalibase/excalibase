//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"io"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A list a person waits for is answered within ten seconds (EXC-1412): the
// list routes give a request nine (internal/middleware, listDeadline).
const (
	answerWithin     = 10 * time.Second
	listRequestLimit = 9 * time.Second
)

// quietProxy stands between a store and Postgres and can stop passing bytes
// while every socket stays open: a database that has gone silent.
type quietProxy struct {
	listener net.Listener
	mu       sync.Mutex
	quiet    bool
	// left is how many more bytes of the server's pass before it goes silent; -1 is all.
	left  int
	conns []net.Conn
}

func startQuietProxy(t *testing.T, dsn string) (*quietProxy, string) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &quietProxy{listener: listener, left: -1}
	target := u.Host
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, client, server)
			p.mu.Unlock()
			// A client that hangs up reaches the server, so its session ends.
			go func() { p.pass(server, client, false); _ = server.Close() }()
			go p.pass(client, server, true)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, c := range p.conns {
			_ = c.Close()
		}
	})
	u.Host = listener.Addr().String()
	return p, u.String()
}

func (p *quietProxy) pass(dst io.Writer, src io.Reader, fromServer bool) {
	buf := make([]byte, 4096)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:p.allowed(n, fromServer)]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *quietProxy) allowed(n int, fromServer bool) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.quiet {
		return 0
	}
	if !fromServer || p.left < 0 {
		return n
	}
	if n >= p.left {
		n, p.quiet = p.left, true
	}
	p.left -= n
	return n
}

func (p *quietProxy) set(quiet bool, left int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.quiet, p.left = quiet, left
}

// ended runs read and returns its error, or fails when it is still waiting after limit.
func ended(t *testing.T, limit time.Duration, read func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- read() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Errorf("still waiting after %s", limit)
		return nil
	}
}

var listReads = []struct {
	name, table string
	read        func(*Store) error
}{
	{"databases of orgs", "database_instances", func(s *Store) error { _, err := s.FindByOrgs(context.Background(), []string{"o1"}); return err }},
	{"all databases", "database_instances", func(s *Store) error { _, err := s.FindAll(); return err }},
	{"places of databases", "database_instances", func(s *Store) error { _, err := s.DatabaseHomes(context.Background()); return err }},
	{"projects of an org", "projects", func(s *Store) error { _, err := s.ProjectsOfOrg(context.Background(), "o1"); return err }},
	{"services of an org", "projects", func(s *Store) error { _, err := s.ServicesOfOrg(context.Background(), "o1"); return err }},
	{"orgs of a person", "org_members", func(s *Store) error { _, err := s.FindOrgsByUser(context.Background(), "u1"); return err }},
	{"token of a request", "access_tokens", func(s *Store) error { _, err := s.FindByTokenHash(context.Background(), "h"); return err }},
}

func lockTable(t *testing.T, s *Store, table string) func() {
	t.Helper()
	other, err := sql.Open("postgres", s.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	tx, err := other.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`LOCK TABLE ` + table + ` IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release := func() { once.Do(func() { _ = tx.Rollback() }) }
	t.Cleanup(release)
	return release
}

func waitingOnLocks(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.probeDB.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAListReadOfALockedTableEndsWithAnErrorAndLeavesNothingWaiting(t *testing.T) {
	store := testStore(t)
	for _, c := range listReads {
		t.Run(c.name, func(t *testing.T) {
			release := lockTable(t, store, c.table)
			err := ended(t, answerWithin, func() error { return c.read(store) })
			if t.Failed() {
				return
			}
			if !storage.IsUnavailable(err) {
				t.Errorf("want an unavailable database, got %v", err)
			}
			time.Sleep(500 * time.Millisecond)
			if n := waitingOnLocks(t, store); n != 0 {
				t.Errorf("%d reads still wait on the server", n)
			}
			release()
			if err := c.read(store); err != nil {
				t.Errorf("after the lock is gone: %v", err)
			}
		})
	}
}

func TestFiftyListsAtOnceOfALockedTableAllEnd(t *testing.T) {
	store := testStore(t)
	release := lockTable(t, store, "database_instances")
	err := ended(t, answerWithin, func() error {
		var wg sync.WaitGroup
		for range 50 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), listRequestLimit)
				defer cancel()
				if _, err := store.FindByOrgs(ctx, []string{"o1"}); err == nil {
					t.Error("a locked table was read")
				}
			}()
		}
		wg.Wait()
		return nil
	})
	if err != nil || t.Failed() {
		return
	}
	release()
	if _, err := store.FindByOrgs(context.Background(), []string{"o1"}); err != nil {
		t.Fatalf("after the lock is gone: %v", err)
	}
}

func proxiedStore(t *testing.T) (*Store, *quietProxy) {
	t.Helper()
	direct := testStore(t)
	proxy, dsn := startQuietProxy(t, direct.databaseURL)
	store, err := New(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, proxy
}

func TestAListReadOfASilentDatabaseEndsAndTheNextOneWorksAgain(t *testing.T) {
	store, proxy := proxiedStore(t)
	read := func() error { _, err := store.FindByOrgs(context.Background(), []string{"o1"}); return err }
	if err := read(); err != nil {
		t.Fatal(err)
	}
	proxy.set(true, -1)
	// First on the pooled connection, then on new ones whose login is never answered.
	for range 3 {
		if err := ended(t, answerWithin, read); !t.Failed() && !storage.IsUnavailable(err) {
			t.Fatalf("want an unavailable database, got %v", err)
		}
		if t.Failed() {
			return
		}
	}
	proxy.set(false, -1)
	if err := ended(t, answerWithin, read); err != nil {
		t.Fatalf("after the database answers again: %v", err)
	}
}

func TestAListThatBreaksOffInTheMiddleIsAnErrorNotAShorterList(t *testing.T) {
	store, proxy := proxiedStore(t)
	if _, err := store.db.Exec(`ALTER TABLE orgs DROP CONSTRAINT orgs_owner_id_fkey`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO orgs (id, name, slug, tier, owner_id) SELECT 'o' || i, repeat('n', 200), 's' || i, 'FREE', 'u1' FROM generate_series(1, 200) i`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO projects (id, org_id, name, status) SELECT 'prj-' || translate(lpad(i::text, 12, '0'), '0189', 'abcd'), 'o1', repeat('n', 200) || i, 'ACTIVE' FROM generate_series(1, 500) i`); err != nil {
		t.Fatal(err)
	}
	proxy.set(false, 20000)
	err := ended(t, answerWithin, func() error {
		_, err := store.ProjectsOfOrg(context.Background(), "o1")
		return err
	})
	if !t.Failed() && !storage.IsUnavailable(err) {
		t.Fatalf("a list cut off answered with %v", err)
	}
}

func TestADatabaseThatRefusesConnectionsIsAnErrorAtOnce(t *testing.T) {
	store, proxy := proxiedStore(t)
	_ = proxy.listener.Close()
	proxy.mu.Lock()
	for _, c := range proxy.conns {
		_ = c.Close()
	}
	proxy.mu.Unlock()
	err := ended(t, answerWithin, func() error { _, err := store.FindByOrgs(context.Background(), []string{"o1"}); return err })
	if !t.Failed() && err == nil {
		t.Fatal("a refused connection listed databases")
	}
}

// Long work waits as long as it did: a write, a write that answers with rows,
// and a read inside a transaction.
func TestWritesAndTransactionsMayWaitLongerThanAListRead(t *testing.T) {
	store := testStore(t)
	if _, err := store.db.Exec(`CREATE TABLE long_job (id int)`); err != nil {
		t.Fatal(err)
	}
	release := lockTable(t, store, "long_job")
	jobs := []func() error{
		func() error { _, err := store.db.Exec(`INSERT INTO long_job VALUES (1)`); return err },
		func() error {
			var id int
			return store.db.QueryRow(`INSERT INTO long_job VALUES (2) RETURNING id`).Scan(&id)
		},
		func() error {
			tx, err := store.db.Begin()
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback() }()
			var n int
			return tx.QueryRow(`SELECT count(*) FROM long_job`).Scan(&n)
		},
	}
	done := make(chan error, len(jobs))
	for _, job := range jobs {
		go func() { done <- job() }()
	}
	select {
	case err := <-done:
		t.Fatalf("long work was cut off: %v", err)
	case <-time.After(answerWithin):
	}
	release()
	for range jobs {
		if err := <-done; err != nil {
			t.Fatalf("long work: %v", err)
		}
	}
}

// The limit is on silence, not on size: a big answer read slowly is read whole.
func TestAHugeListReadSlowlyIsReadWhole(t *testing.T) {
	store := testStore(t)
	rows, err := store.db.Query(`SELECT repeat('x', 1000) FROM generate_series(1, 20000)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		if n++; n%2000 == 0 {
			time.Sleep(time.Second)
		}
	}
	if err := rows.Err(); err != nil || n != 20000 {
		t.Fatalf("read %d rows: %v", n, err)
	}
}

// A caller who is gone, or out of time, ends the read before the limit does.
func TestAListReadOfASilentDatabaseEndsWithItsRequest(t *testing.T) {
	store, proxy := proxiedStore(t)
	proxy.set(true, -1)
	for range 2 { // the pooled connection, then a new one
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := ended(t, 3*time.Second, func() error { _, err := store.FindByOrgs(ctx, []string{"o1"}); return err })
		cancel()
		if !t.Failed() && !storage.IsUnavailable(err) {
			t.Fatalf("want an unavailable database, got %v", err)
		}
	}
}
