package service

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/dbconn"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

func brokenConnection(op string) error {
	return &net.OpError{Op: op, Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP("10.0.0.9"), Port: 5432}, Err: errors.New("connection refused")}
}

// A database that cannot be reached is said in our words, on the record and in the history (EXC-1070).
func TestAMigrationOfAnUnreachableDatabaseNamesNoAddress(t *testing.T) {
	env := newAsyncEnv(t)
	env.svc.open = env.svc.openPostgresSession
	vault := newFakeVault()
	vault.data["projects/"+asyncProject+"/credentials/excalibase_app"] = map[string]string{"host": "127.0.0.1", "port": "1", "database": "app", "username": "u", "password": "p"}
	env.svc.vault = vault
	env.svc.overrides = dsnOverrides{host: "127.0.0.1", port: "1", sslmode: "disable"}
	logged := captureLog(t)

	rec, err := env.apply("V1", "CREATE TABLE a (id int)", false)
	if err != nil {
		t.Fatal(err)
	}
	stored := env.record(rec.ID)
	for _, text := range []string{rec.ErrorMessage, rec.Output, stored.ErrorMessage, stored.Output} {
		if text != dbconn.NotRun {
			t.Errorf("customer reads %q, want %q", text, dbconn.NotRun)
		}
	}
	if rec.Status != migrationStatusFailed {
		t.Errorf("status %q", rec.Status)
	}
	if !strings.Contains(logged(), "127.0.0.1:1") {
		t.Errorf("the server log lost the detail: %s", logged())
	}
}

// What a run's own failure reads as: a broken connection is our sentence, the customer's SQL error stays.
func TestAFailedRunsMessage(t *testing.T) {
	syntax := &pq.Error{Code: "42601", Message: `syntax error at or near "TABEL"`}
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"never connected":       {brokenConnection("dial"), dbconn.NotRun},
		"cut while running":     {brokenConnection("read"), dbconn.Lost},
		"server shut down":      {&pq.Error{Code: "57P01", Message: "terminating connection due to administrator command"}, dbconn.Lost},
		"certificate":           {errors.New("open connection: x509: certificate is valid for db.internal, not 10.0.0.9"), dbconn.Lost},
		"the customer's syntax": {syntax, syntax.Error()},
		"missing table":         {&pq.Error{Code: "42P01", Message: `relation "nope" does not exist`}, `pq: relation "nope" does not exist`},
		"their own address":     {&pq.Error{Code: "22P02", Message: `invalid input syntax for type integer: "10.1.2.3"`}, `pq: invalid input syntax for type integer: "10.1.2.3"`},
	} {
		t.Run(name, func(t *testing.T) {
			env := newAsyncEnv(t)
			logged := captureLog(t)
			sessions := make(chan *fakeSession, 1)
			go func() { s := env.session(t); s.finish <- tc.err; sessions <- s }()
			env.svc.syncWait = 5 * time.Second

			rec, err := env.apply("V1", "CREATE TABLE a (id int)", false)
			if err != nil {
				t.Fatal(err)
			}
			<-sessions
			if rec.ErrorMessage != tc.want || rec.Output != tc.want {
				t.Errorf("message %q output %q, want %q", rec.ErrorMessage, rec.Output, tc.want)
			}
			if tc.want != tc.err.Error() && !strings.Contains(logged(), tc.err.Error()) {
				t.Errorf("the server log lost the detail: %s", logged())
			}
		})
	}
}

// The history a customer lists answers an old row without its address.
func TestAListedOldRowNamesNoAddress(t *testing.T) {
	env := newAsyncEnv(t)
	old := domain.MigrationRecord{ID: "mig-1", ProjectID: asyncProject, Status: migrationStatusFailed,
		ErrorMessage: "open migration lock connection: dial tcp 10.0.0.9:5432: connect: connection refused"}
	if _, err := env.table.Insert(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	listed, err := env.svc.ListMigrations(context.Background(), asyncProject)
	if err != nil || len(listed) != 1 {
		t.Fatalf("%v %v", listed, err)
	}
	if got := listed[0].Public().ErrorMessage; got != dbconn.NotRun {
		t.Errorf("listed %q", got)
	}
}
