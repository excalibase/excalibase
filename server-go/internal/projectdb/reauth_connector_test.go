package projectdb

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

type stubConnector struct {
	err   error
	calls atomic.Int32
}

func (s *stubConnector) Connect(context.Context) (driver.Conn, error) {
	s.calls.Add(1)
	if s.err != nil {
		return nil, s.err
	}
	return nil, nil
}

func (s *stubConnector) Driver() driver.Driver { return &pq.Driver{} }

var errBadPassword = &pq.Error{Code: "28P01", Message: "password authentication failed"}

// builder returns the stub for each dsn it is asked to open.
func builder(byDSN map[string]*stubConnector) func(string) (driver.Connector, error) {
	return func(dsn string) (driver.Connector, error) {
		conn, ok := byDSN[dsn]
		if !ok {
			return nil, errors.New("unexpected dsn")
		}
		return conn, nil
	}
}

// Another replica rotated the credential: the pool's own connector still holds
// the old one, so a login refused for it must be retried once with what the
// vault holds now, and every later login must use the fresh one.
func TestReauthConnector_ARefusedLoginIsRetriedOnceWithFreshCredentials(t *testing.T) {
	old := &stubConnector{err: errBadPassword}
	fresh := &stubConnector{}
	reads := 0
	connector := &reauthConnector{
		inner: old, dsn: "old",
		build:  builder(map[string]*stubConnector{"new": fresh}),
		reread: func(context.Context) (string, error) { reads++; return "new", nil },
	}

	if _, err := connector.Connect(context.Background()); err != nil {
		t.Fatalf("connect with rotated credentials: %v", err)
	}
	if _, err := connector.Connect(context.Background()); err != nil {
		t.Fatalf("second connect: %v", err)
	}
	if old.calls.Load() != 1 || fresh.calls.Load() != 2 || reads != 1 {
		t.Fatalf("old=%d fresh=%d reads=%d, want the old credential tried once and the fresh one kept", old.calls.Load(), fresh.calls.Load(), reads)
	}
}

func TestReauthConnector_NeverRetriesWhatIsNotAnAuthFailure(t *testing.T) {
	down := &stubConnector{err: errors.New("connection refused")}
	connector := &reauthConnector{
		inner: down, dsn: "old",
		build: builder(nil),
		reread: func(context.Context) (string, error) {
			t.Fatal("re-read the vault for a network error")
			return "", nil
		},
	}
	if _, err := connector.Connect(context.Background()); err == nil {
		t.Fatal("a network error was swallowed")
	}
}

func TestReauthConnector_UnchangedCredentialsFailWithTheOriginalError(t *testing.T) {
	old := &stubConnector{err: errBadPassword}
	again := &stubConnector{}
	connector := &reauthConnector{
		inner: old, dsn: "same",
		build:  builder(map[string]*stubConnector{"same": again}),
		reread: func(context.Context) (string, error) { return "same", nil },
	}
	_, err := connector.Connect(context.Background())
	if !errors.Is(err, errBadPassword) || old.calls.Load() != 1 || again.calls.Load() != 0 {
		t.Fatalf("err=%v calls=%d/%d, want one try and the original refusal", err, old.calls.Load(), again.calls.Load())
	}
}

func TestReauthConnector_FreshCredentialsRefusedToo_RetriesOnlyOnce(t *testing.T) {
	old := &stubConnector{err: errBadPassword}
	fresh := &stubConnector{err: errBadPassword}
	connector := &reauthConnector{
		inner: old, dsn: "old",
		build:  builder(map[string]*stubConnector{"new": fresh}),
		reread: func(context.Context) (string, error) { return "new", nil },
	}
	if _, err := connector.Connect(context.Background()); !isAuthFailure(err) {
		t.Fatalf("err=%v, want the refusal", err)
	}
	if fresh.calls.Load() != 1 {
		t.Fatalf("fresh tried %d times, want once", fresh.calls.Load())
	}
}

func TestReauthConnector_AVaultReadFailureReturnsTheRefusal(t *testing.T) {
	connector := &reauthConnector{
		inner: &stubConnector{err: errBadPassword}, dsn: "old", build: builder(nil),
		reread: func(context.Context) (string, error) { return "", errors.New("vault sealed") },
	}
	if _, err := connector.Connect(context.Background()); !isAuthFailure(err) {
		t.Fatalf("err=%v, want the original refusal", err)
	}
}

func TestReauthConnector_AFailedRereadIsLoggedWithTheProjectAndRoleButNeverTheDSN(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	connector := &reauthConnector{
		inner: &stubConnector{err: errBadPassword}, dsn: "password='hunter2'", build: builder(nil),
		label:  "project p1 role excalibase_app",
		reread: func(context.Context) (string, error) { return "", errors.New("vault sealed") },
	}
	if _, err := connector.Connect(context.Background()); !isAuthFailure(err) {
		t.Fatalf("err=%v", err)
	}
	logged := out.String()
	if !strings.Contains(logged, "project p1 role excalibase_app") || !strings.Contains(logged, "vault sealed") {
		t.Fatalf("log = %q, want the project, role and cause", logged)
	}
	if strings.Contains(logged, "hunter2") {
		t.Fatalf("log = %q carries the connection string", logged)
	}
}

type slowVault struct{ fakeVault }

func (slowVault) Get(string) (map[string]string, error) {
	time.Sleep(2 * time.Second)
	return nil, nil
}

func TestVaultGetWithin_GivesUpWhenTheCallersDeadlinePasses(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := vaultGetWithin(ctx, slowVault{}, "p"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v, want the deadline", err)
	}
	if time.Since(started) > time.Second {
		t.Fatalf("held the caller for %s past its deadline", time.Since(started))
	}
}

// A burst of logins refused for one stale credential reads the vault once:
// the others wait for that read, so a slow vault holds one read per pool.
func TestReauthConnector_ConcurrentRefusalsShareOneReread(t *testing.T) {
	const logins = 8
	release := make(chan struct{})
	var reads atomic.Int32
	fresh := &stubConnector{}
	connector := &reauthConnector{
		inner: &stubConnector{err: errBadPassword}, dsn: "old",
		build: builder(map[string]*stubConnector{"new": fresh}),
		reread: func(context.Context) (string, error) {
			reads.Add(1)
			<-release
			return "new", nil
		},
	}
	var wg sync.WaitGroup
	failures := make(chan error, logins)
	for range logins {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := connector.Connect(context.Background())
			failures <- err
		}()
	}
	waitUntil(t, func() bool { return reads.Load() >= 1 })
	time.Sleep(50 * time.Millisecond) // let the others reach the wait
	close(release)
	wg.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatalf("a waiting login failed: %v", err)
		}
	}
	if reads.Load() != 1 {
		t.Fatalf("vault read %d times for one rotation, want once", reads.Load())
	}
}

// A login refused for an older credential, after a newer one was swapped in,
// must not read the vault again nor put the older one back.
func TestReauthConnector_AnOlderRefusalNeverOverwritesANewerCredential(t *testing.T) {
	newer := &stubConnector{}
	var reads atomic.Int32
	connector := &reauthConnector{
		inner: newer, dsn: "newer", build: builder(nil),
		reread: func(context.Context) (string, error) {
			reads.Add(1)
			return "older", nil
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, ok := connector.refreshed(ctx, "older")
	if reads.Load() != 0 {
		t.Fatalf("read the vault %d times for a credential already replaced", reads.Load())
	}
	if !ok || got != driver.Connector(newer) {
		t.Fatalf("got %v ok=%v, want the newer connector", got, ok)
	}
	connector.mu.Lock()
	dsn := connector.dsn
	connector.mu.Unlock()
	if dsn != "newer" {
		t.Fatalf("dsn = %q, want it left at newer", dsn)
	}
}

func TestReauthConnector_AWaitingLoginGivesUpAtItsOwnDeadline(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	connector := &reauthConnector{
		inner: &stubConnector{err: errBadPassword}, dsn: "old", build: builder(nil),
		reread: func(context.Context) (string, error) { <-block; return "new", nil },
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := connector.Connect(ctx)
		result <- err
	}()
	select {
	case err := <-result:
		if !isAuthFailure(err) {
			t.Fatalf("err=%v, want the refusal", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the login stayed held past its own deadline")
	}
}

func waitUntil(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition never held")
		}
		time.Sleep(time.Millisecond)
	}
}

// MySQL reports a refused login as error 1045; any other server error is not one.
func TestIsAuthFailure_MySQL(t *testing.T) {
	if !isAuthFailure(&mysql.MySQLError{Number: 1045, Message: "Access denied"}) {
		t.Error("access denied is a refused login")
	}
	if isAuthFailure(&mysql.MySQLError{Number: 1040, Message: "Too many connections"}) {
		t.Error("a busy server did not refuse the login")
	}
}
