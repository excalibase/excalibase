package service

import (
	"context"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakesql"
)

const (
	// silentDeadline is well past the bound of one read of a probe, and far under a migration's.
	silentDeadline = 25 * time.Second
	askQuery       = "SELECT /* excalibase:platform */ CASE"
	cancelRequest  = 80877102
)

// silentPostgres lets a client log in and then answers nothing, as a stuck server or proxy does.
func silentPostgres(t *testing.T) (host, port string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go logInAndFallSilent(conn)
		}
	}()
	host, port, err = net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

func logInAndFallSilent(conn net.Conn) {
	defer conn.Close()
	var head [8]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil || binary.BigEndian.Uint32(head[4:]) == cancelRequest {
		return
	}
	if _, err := io.CopyN(io.Discard, conn, int64(binary.BigEndian.Uint32(head[:4]))-int64(len(head))); err != nil {
		return
	}
	// AuthenticationOk, then ReadyForQuery.
	if _, err := conn.Write([]byte{'R', 0, 0, 0, 8, 0, 0, 0, 0, 'Z', 0, 0, 0, 5, 'I'}); err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, conn)
}

// againstSilentPostgres is a service whose project database never answers.
func againstSilentPostgres(t *testing.T) (*MigrationService, *domain.DatabaseInstance) {
	t.Helper()
	host, port := silentPostgres(t)
	vault := newFakeVault()
	vault.Put("projects/"+asyncProject+"/credentials/excalibase_app", map[string]string{
		"host": host, "port": port, "username": "excalibase_app", "password": "unused", "database": "app",
	})
	svc := NewMigrationService(nil, vault, nil)
	svc.overrides = dsnOverrides{host: host, port: port, sslmode: "disable"}
	return svc, &domain.DatabaseInstance{ProjectID: asyncProject, DBType: domain.PostgreSQL}
}

func answeredSoon[T any](t *testing.T, what func() T) T {
	t.Helper()
	done := make(chan T, 1)
	go func() { done <- what() }()
	select {
	case got := <-done:
		return got
	case <-time.After(silentDeadline):
		t.Fatalf("still waiting for a database that does not answer after %s", silentDeadline)
		panic("unreachable")
	}
}

// EXC-1297: lib/pq does not end a read when the context ends, so the question needs a connection with a short limit
// of its own, or a plan and a run holding the migration lock wait for as long as a migration may.
func TestAskPostgres_ADatabaseThatDoesNotAnswerIsGivenUpOnSoon(t *testing.T) {
	t.Parallel()
	svc, inst := againstSilentPostgres(t)

	got := answeredSoon(t, func() schema.TransactionOutcome { return svc.askPostgres(context.Background(), inst, lostRef) })

	if got != schema.TransactionUnknown {
		t.Errorf("outcome = %v", got)
	}
}

// The first question, right after the lost COMMIT, goes on such a connection too, not on the run's.
func TestPostgresSession_ALostCommitIsNotAskedAboutOnTheRunsConnection(t *testing.T) {
	t.Parallel()
	svc, inst := againstSilentPostgres(t)
	runServer := &fakesql.DB{
		Commit: func() error { return driver.ErrBadConn },
		Query: func(query string) ([]driver.Value, error) {
			if strings.Contains(query, "pg_current_xact_id") {
				return []driver.Value{lostRef.ID, lostRef.Database}, nil
			}
			return []driver.Value{"off"}, nil
		},
	}
	session := &postgresSession{svc: svc, inst: inst, runDB: runServer.Open()}
	defer session.runDB.Close()

	err := answeredSoon(t, func() error {
		return session.Exec(context.Background(), domain.MigrationRequest{Version: "V1", SQL: "SELECT 1"}, time.Minute, nil)
	})

	var unknown *schema.CommitUnknownError
	if !errors.As(err, &unknown) || runServer.Sent(askQuery) {
		t.Errorf("err = %v, the run's connection was sent %q", err, runServer.Calls())
	}
}
