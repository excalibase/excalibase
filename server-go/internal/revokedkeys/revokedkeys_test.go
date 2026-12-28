package revokedkeys

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sdkkeys"
)

var revokedAt = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

type memoryStore struct {
	mu        sync.Mutex
	rows      []domain.RevokedAPIKey
	since     time.Time
	readErr   error
	recordErr error
	removeErr error
	hang      bool
	ended     []domain.EndedSession
	endedErr  error
}

func (s *memoryStore) RecordRevokedAPIKey(_ context.Context, row domain.RevokedAPIKey) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recordErr != nil {
		return false, s.recordErr
	}
	for i, held := range s.rows {
		if held.ProjectID == row.ProjectID && held.KeyID == row.KeyID {
			if row.RevokedAt.After(held.RevokedAt) {
				s.rows[i] = row
			}
			return false, nil
		}
	}
	s.rows = append(s.rows, row)
	return true, nil
}

func (s *memoryStore) RemoveRevokedAPIKey(_ context.Context, row domain.RevokedAPIKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.removeErr != nil {
		return s.removeErr
	}
	s.rows = slices.DeleteFunc(s.rows, func(held domain.RevokedAPIKey) bool { return held == row })
	return nil
}

func (s *memoryStore) RevokedAPIKeys(ctx context.Context, since time.Time) ([]domain.RevokedAPIKey, error) {
	if s.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.since = since
	return slices.Clone(s.rows), s.readErr
}

func newList(store *memoryStore, now *time.Time) *List {
	list := New(store, time.Hour)
	list.now = func() time.Time { return *now }
	list.startedAt = *now
	return list
}

func TestAListedKeyRefusesOnlyTokensIssuedBeforeTheRevoke(t *testing.T) {
	now := revokedAt
	list := newList(&memoryStore{rows: []domain.RevokedAPIKey{{ProjectID: "p1", KeyID: 4, RevokedAt: revokedAt}}}, &now)
	if list.Revoked("p1", 4, revokedAt.Add(-time.Minute)) {
		t.Fatal("refused before anything was read: no list must accept")
	}
	if err := list.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		project string
		keyID   int64
		issued  time.Time
		want    bool
	}{
		"issued before":            {"p1", 4, revokedAt.Add(-time.Minute), true},
		"clocks a little apart":    {"p1", 4, revokedAt.Add(20 * time.Second), true},
		"issued well after":        {"p1", 4, revokedAt.Add(time.Minute), false},
		"another key":              {"p1", 5, revokedAt.Add(-time.Minute), false},
		"another project same key": {"p2", 4, revokedAt.Add(-time.Minute), false},
	} {
		if got := list.Revoked(tc.project, tc.keyID, tc.issued); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestAListThatCannotBeReadKeepsItsRowsAndAges(t *testing.T) {
	now := revokedAt
	store := &memoryStore{rows: []domain.RevokedAPIKey{{ProjectID: "p1", KeyID: 4, RevokedAt: revokedAt}}}
	list := newList(store, &now)
	if err := list.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	store.readErr, store.rows = errors.New("down"), nil
	now = now.Add(2 * time.Minute)
	if err := list.Refresh(context.Background()); err == nil {
		t.Fatal("a failed read reported as read")
	}
	if !list.Revoked("p1", 4, revokedAt.Add(-time.Minute)) || list.Age() != 2*time.Minute {
		t.Fatalf("age %v", list.Age())
	}
}

// Rows are kept for the life of the project; a copy only reads the recent part.
func TestOnlyTheRecentPartOfTheListIsRead(t *testing.T) {
	now := revokedAt.Add(10 * time.Hour)
	store := &memoryStore{}
	list := newList(store, &now)
	_ = list.Refresh(context.Background())
	if want := now.Add(-time.Hour - keptPast); !store.since.Equal(want) {
		t.Fatalf("since %v, want %v", store.since, want)
	}
}

type fakeKeys struct {
	Manager
	err    error
	during func()
}

func (f *fakeKeys) Revoke(context.Context, string, string, int64) error {
	if f.during != nil {
		f.during()
	}
	return f.err
}

func oldToken() time.Time { return revokedAt.Add(-time.Minute) }

func TestARevokeIsListedBeforeAuthAndItsTimeMovesAfterwards(t *testing.T) {
	now := revokedAt
	store := &memoryStore{}
	list := newList(store, &now)
	auth := &fakeKeys{during: func() {
		if len(store.rows) != 1 || !list.Revoked("p1", 4, oldToken()) {
			t.Errorf("not listed while auth is asked: %+v", store.rows)
		}
		now = now.Add(2 * time.Second)
	}}
	if err := Recording(auth, list).Revoke(context.Background(), "acme", "p1", 4); err != nil {
		t.Fatal(err)
	}
	want := domain.RevokedAPIKey{ProjectID: "p1", KeyID: 4, RevokedAt: revokedAt.Add(2 * time.Second)}
	if len(store.rows) != 1 || store.rows[0] != want {
		t.Fatalf("rows %+v", store.rows)
	}
}

func TestAListThatCannotBeWrittenChangesNothing(t *testing.T) {
	now := revokedAt
	store := &memoryStore{recordErr: errors.New("down")}
	list := newList(store, &now)
	asked := false
	auth := &fakeKeys{during: func() { asked = true }}
	keys := Recording(auth, list)
	if err := keys.Revoke(context.Background(), "acme", "p1", 4); !errors.Is(err, ErrNotListed) {
		t.Fatalf("%v", err)
	}
	if asked || list.Revoked("p1", 4, oldToken()) {
		t.Fatal("something changed although the list was not written")
	}
	store.recordErr = nil
	if err := keys.Revoke(context.Background(), "acme", "p1", 4); err != nil || !asked || len(store.rows) != 1 {
		t.Fatalf("%v %+v", err, store.rows)
	}
}

func TestAnAuthThatFailsKeepsTheRow(t *testing.T) {
	now := revokedAt
	store := &memoryStore{}
	list := newList(store, &now)
	err := Recording(&fakeKeys{err: sdkkeys.ErrAuthUnavailable}, list).Revoke(context.Background(), "acme", "p1", 4)
	if !errors.Is(err, sdkkeys.ErrAuthUnavailable) || len(store.rows) != 1 || !list.Revoked("p1", 4, oldToken()) {
		t.Fatalf("%v %+v", err, store.rows)
	}
}

func TestAnAuthThatRefusesLeavesNoRow(t *testing.T) {
	now := revokedAt
	store := &memoryStore{}
	list := newList(store, &now)
	refused := &sdkkeys.RefusedError{Status: 403}
	err := Recording(&fakeKeys{err: refused}, list).Revoke(context.Background(), "acme", "p1", 4)
	if !errors.Is(err, refused) || len(store.rows) != 0 || list.Revoked("p1", 4, oldToken()) {
		t.Fatalf("%v %+v", err, store.rows)
	}
}

func TestAnAuthThatRefusesDoesNotTakeAnEarlierRevokeOffTheList(t *testing.T) {
	now := revokedAt
	earlier := domain.RevokedAPIKey{ProjectID: "p1", KeyID: 4, RevokedAt: revokedAt.Add(-time.Minute)}
	store := &memoryStore{rows: []domain.RevokedAPIKey{earlier}}
	err := Recording(&fakeKeys{err: &sdkkeys.RefusedError{Status: 404}}, newList(store, &now)).Revoke(context.Background(), "acme", "p1", 4)
	if err == nil || len(store.rows) != 1 {
		t.Fatalf("%v %+v", err, store.rows)
	}
}

// The server is gone between the row and auth: the key still works for new
// tokens and stays on the page, its earlier tokens are refused, and Revoke
// again finishes it.
func TestAServerThatDiesBetweenTheRowAndAuth(t *testing.T) {
	now := revokedAt
	store := &memoryStore{}
	func() {
		defer func() { _ = recover() }()
		auth := &fakeKeys{during: func() { panic("the server dies") }}
		_ = Recording(auth, newList(store, &now)).Revoke(context.Background(), "acme", "p1", 4)
	}()
	other := newList(store, &now)
	if err := other.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !other.Revoked("p1", 4, oldToken()) || other.Revoked("p1", 4, revokedAt.Add(time.Minute)) {
		t.Fatalf("rows %+v", store.rows)
	}
	now = now.Add(time.Minute)
	if err := Recording(&fakeKeys{}, other).Revoke(context.Background(), "acme", "p1", 4); err != nil {
		t.Fatal(err)
	}
	if !other.Revoked("p1", 4, revokedAt.Add(45*time.Second)) {
		t.Fatal("tokens made meanwhile still work")
	}
}

func TestANewCopyReadsTheListOnceBeforeItStarts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := revokedAt
	list := newList(&memoryStore{rows: []domain.RevokedAPIKey{{ProjectID: "p1", KeyID: 4, RevokedAt: revokedAt}}}, &now)
	list.Start(ctx, time.Second)
	if !list.Revoked("p1", 4, oldToken()) {
		t.Fatal("started without the list")
	}
}

func TestANewCopyStartsAnywayWhenTheListCannotBeRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := revokedAt
	list := newList(&memoryStore{hang: true}, &now)
	began := time.Now()
	list.Start(ctx, 50*time.Millisecond)
	if waited := time.Since(began); waited < 50*time.Millisecond || waited > 5*time.Second {
		t.Fatalf("waited %v", waited)
	}
}

func TestNoAuthServiceStaysNoManager(t *testing.T) {
	if Recording(nil, nil) != nil {
		t.Fatal("a manager out of nothing")
	}
}

// A key given a revoked number after a restore works at once.
func TestAKeyMadeAfterARevokeOfItsNumberWorksAtOnce(t *testing.T) {
	now := revokedAt.Add(10 * time.Minute)
	list := newList(&memoryStore{rows: []domain.RevokedAPIKey{{ProjectID: "p1", KeyID: 1, RevokedAt: revokedAt}}}, &now)
	if err := list.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if list.Revoked("p1", 1, now) || !list.Revoked("p1", 1, oldToken()) {
		t.Fatal("the new key's token is refused, or the old one's is not")
	}
}

// "Not found" is what auth says of a project it may not serve just now: the revoke stays listed.
func TestAnAuthThatDoesNotServeTheProjectLeavesTheRow(t *testing.T) {
	now := revokedAt
	store := &memoryStore{}
	list := newList(store, &now)
	err := Recording(&fakeKeys{err: &sdkkeys.RefusedError{Status: 404}}, list).Revoke(context.Background(), "acme", "p1", 4)
	if err == nil || len(store.rows) != 1 || !list.Revoked("p1", 4, oldToken()) {
		t.Fatalf("%v %+v", err, store.rows)
	}
}
