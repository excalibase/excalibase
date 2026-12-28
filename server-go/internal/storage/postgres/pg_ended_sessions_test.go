//go:build integration

package postgres

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func endedOf(t *testing.T, s *Store, now time.Time) []domain.EndedSession {
	t.Helper()
	rows, err := s.EndedSessions(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestEndedSessionsAreKeptOnceUntilTheyExpire(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	a, b := "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	record := func(project string, expires time.Time, at time.Time, ids ...string) {
		t.Helper()
		if err := s.RecordEndedSessions(ctx, project, ids, expires, at); err != nil {
			t.Fatal(err)
		}
	}
	record("p1", now.Add(time.Hour), now, b, a, a)
	record("p1", now.Add(time.Minute), now, a) // never shortens
	record("p2", now.Add(time.Minute), now, a)
	want := []domain.EndedSession{
		{ProjectID: "p1", SessionID: a, ExpiresAt: now.Add(time.Hour)},
		{ProjectID: "p2", SessionID: a, ExpiresAt: now.Add(time.Minute)},
		{ProjectID: "p1", SessionID: b, ExpiresAt: now.Add(time.Hour)},
	}
	if got := endedOf(t, s, now); !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	later := now.Add(2 * time.Minute)
	if got := endedOf(t, s, later); len(got) != 2 {
		t.Fatalf("an expired row is read: %+v", got)
	}
	record("p1", later.Add(time.Hour), later, b) // a write deletes what expired
	var held int
	if err := s.DB().QueryRowContext(ctx, `SELECT count(*) FROM ended_sessions`).Scan(&held); err != nil || held != 2 {
		t.Fatalf("%d rows %v", held, err)
	}
	if _, err := s.DB().ExecContext(ctx, deleteProjectOwnedSQL(t, "ended_sessions"), "p1"); err != nil {
		t.Fatal(err)
	}
	if got := endedOf(t, s, now); len(got) != 0 {
		t.Fatalf("a deleted project keeps rows: %+v", got)
	}
}

func deleteProjectOwnedSQL(t *testing.T, table string) string {
	t.Helper()
	for _, owned := range projectOwnedTables {
		if owned.name == table {
			return owned.deleteSQL
		}
	}
	t.Fatalf("%s does not go with its project", table)
	return ""
}

// Two copies ending the same sign-ins in opposite order must not deadlock.
func TestTheSameSessionsEndedAtTheSameMoment(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC()
	ids := make([]string, 500)
	for i := range ids {
		ids[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
	}
	reversed := slices.Clone(ids)
	slices.Reverse(reversed)
	var group sync.WaitGroup
	errs := make(chan error, 20)
	for i := range 20 {
		group.Add(1)
		go func() {
			defer group.Done()
			batch := ids
			if i%2 == 1 {
				batch = reversed
			}
			errs <- s.RecordEndedSessions(context.Background(), "p1", batch, now.Add(time.Hour), now)
		}()
	}
	group.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := endedOf(t, s, now); len(got) != len(ids) {
		t.Fatalf("%d rows", len(got))
	}
}

// A full disk or a read-only database lists nothing and says so.
func TestAReadOnlyDatabaseListsNoSessions(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC()
	s.DB().SetMaxOpenConns(1)
	if _, err := s.DB().Exec(`SET default_transaction_read_only = on`); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordEndedSessions(context.Background(), "p1", []string{"11111111-1111-4111-8111-111111111111"}, now.Add(time.Hour), now); err == nil {
		t.Fatal("reported as listed")
	}
}
