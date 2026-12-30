package revokedkeys

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	signInA = "11111111-1111-4111-8111-111111111111"
	signInB = "22222222-2222-4222-8222-222222222222"
)

func (s *memoryStore) RecordEndedSessions(ctx context.Context, projectID string, ids []string, expiresAt, _ time.Time) error {
	if s.hang {
		<-ctx.Done()
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recordErr != nil {
		return s.recordErr
	}
	for _, id := range ids {
		s.ended = append(s.ended, domain.EndedSession{ProjectID: projectID, SessionID: id, ExpiresAt: expiresAt})
	}
	return nil
}

func (s *memoryStore) EndedSessions(ctx context.Context, now time.Time) ([]domain.EndedSession, error) {
	if s.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.endedErr != nil {
		return nil, s.endedErr
	}
	return slices.DeleteFunc(slices.Clone(s.ended), func(row domain.EndedSession) bool { return !row.ExpiresAt.After(now) }), nil
}

func TestAnEndedSessionIsRefusedAtOnceAndByTheOtherCopyAfterItsRead(t *testing.T) {
	now := revokedAt
	store := &memoryStore{}
	writer, other := newList(store, &now), newList(store, &now)
	if err := writer.EndSessions(context.Background(), "p1", []string{signInA}, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !writer.SessionEnded("p1", signInA) {
		t.Fatal("the copy that wrote does not refuse it at once")
	}
	if writer.SessionEnded("p1", signInB) || writer.SessionEnded("p2", signInA) {
		t.Fatal("another sign-in or another project is refused")
	}
	if other.SessionEnded("p1", signInA) {
		t.Fatal("the other copy knew before it read")
	}
	if err := other.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !other.SessionEnded("p1", signInA) {
		t.Fatal("the other copy does not refuse it after its read")
	}
}

func TestAnEndedSessionThatCannotBeWrittenIsNotHeld(t *testing.T) {
	now := revokedAt
	list := newList(&memoryStore{recordErr: errors.New("disk full")}, &now)
	if err := list.EndSessions(context.Background(), "p1", []string{signInA}, now.Add(time.Hour)); err == nil {
		t.Fatal("reported as listed")
	}
	if list.SessionEnded("p1", signInA) {
		t.Fatal("held although not written")
	}
}

func TestEndingASessionGivesUpOnASilentDatabase(t *testing.T) {
	now := revokedAt
	list := newList(&memoryStore{hang: true}, &now)
	list.timeLimit = 20 * time.Millisecond
	began := time.Now()
	err := list.EndSessions(context.Background(), "p1", []string{signInA}, now.Add(time.Hour))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 5*time.Second {
		t.Fatalf("%v after %v", err, time.Since(began))
	}
	if err := list.Refresh(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a reread of a silent database: %v", err)
	}
}

func TestOneUnreadableHalfDoesNotStopTheOtherAndKeepsWhatIsHeld(t *testing.T) {
	now := revokedAt
	store := &memoryStore{}
	list := newList(store, &now)
	if err := list.EndSessions(context.Background(), "p1", []string{signInA}, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	store.endedErr = errors.New("down")
	store.rows = []domain.RevokedAPIKey{{ProjectID: "p1", KeyID: 4, RevokedAt: revokedAt}}
	now = now.Add(time.Minute)
	if err := list.Refresh(context.Background()); err == nil {
		t.Fatal("half a read reported as read")
	}
	if !list.Revoked("p1", 4, oldToken()) || !list.SessionEnded("p1", signInA) || list.Age() != time.Minute {
		t.Fatalf("keys or sessions lost, age %v", list.Age())
	}
	store.endedErr, store.readErr = nil, errors.New("down")
	store.ended = append(store.ended, domain.EndedSession{ProjectID: "p1", SessionID: signInB, ExpiresAt: now.Add(time.Hour)})
	if err := list.Refresh(context.Background()); err == nil {
		t.Fatal("half a read reported as read")
	}
	if !list.Revoked("p1", 4, oldToken()) || !list.SessionEnded("p1", signInB) {
		t.Fatal("the unreadable keys stopped the sessions, or were dropped")
	}
}

// A reread that began before a write returns without it: it must stay held.
func TestARereadNeverDropsAnEndedSessionAndExpiredOnesLeave(t *testing.T) {
	now := revokedAt
	store := &memoryStore{}
	list := newList(store, &now)
	if err := list.EndSessions(context.Background(), "p1", []string{signInA}, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	store.ended = nil
	if err := list.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !list.SessionEnded("p1", signInA) {
		t.Fatal("an older read took an ended session off")
	}
	now = now.Add(2 * time.Hour)
	if err := list.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if list.SessionEnded("p1", signInA) {
		t.Fatal("an expired row stays")
	}
}

// A copy that starts while the database is down serves on, and accepts an ended sign-in until its first good read.
func TestANewCopyThatCannotReadAcceptsAnEndedSessionUntilItCan(t *testing.T) {
	now := revokedAt
	store := &memoryStore{endedErr: errors.New("down"),
		ended: []domain.EndedSession{{ProjectID: "p1", SessionID: signInA, ExpiresAt: now.Add(time.Hour)}}}
	list := newList(store, &now)
	if err := list.Refresh(context.Background()); err == nil || list.SessionEnded("p1", signInA) {
		t.Fatalf("refused without a read, or the failed read not said: %v", err)
	}
	store.endedErr = nil
	if err := list.Refresh(context.Background()); err != nil || !list.SessionEnded("p1", signInA) {
		t.Fatalf("not refused after the first good read: %v", err)
	}
}

func TestTheReadSessionsAreSortedAndOnce(t *testing.T) {
	now := revokedAt
	list := newList(&memoryStore{ended: []domain.EndedSession{
		{ProjectID: "p2", SessionID: signInB, ExpiresAt: now.Add(time.Hour)},
		{ProjectID: "p1", SessionID: signInA, ExpiresAt: now.Add(time.Hour)},
		{ProjectID: "p2", SessionID: signInA, ExpiresAt: now.Add(time.Hour)},
		{ProjectID: "p1", SessionID: signInA, ExpiresAt: now.Add(-time.Second)},
	}}, &now)
	ids, err := list.ReadSessions(context.Background())
	if err != nil || !slices.Equal(ids, []string{signInA, signInB}) {
		t.Fatalf("%v %v", ids, err)
	}
}
