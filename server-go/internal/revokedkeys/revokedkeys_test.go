package revokedkeys

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

var revokedAt = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

type memoryStore struct {
	rows      []domain.RevokedAPIKey
	since     time.Time
	swept     time.Time
	readErr   error
	recordErr error
}

func (s *memoryStore) RecordRevokedAPIKey(_ context.Context, row domain.RevokedAPIKey) error {
	if s.recordErr != nil {
		return s.recordErr
	}
	s.rows = append(s.rows, row)
	return nil
}

func (s *memoryStore) RevokedAPIKeys(_ context.Context, since time.Time) ([]domain.RevokedAPIKey, error) {
	s.since = since
	return s.rows, s.readErr
}

func (s *memoryStore) SweepRevokedAPIKeys(_ context.Context, before time.Time) error {
	s.swept = before
	return nil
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

func TestRowsLiveAsLongAsAToken(t *testing.T) {
	now := revokedAt.Add(10 * time.Hour)
	store := &memoryStore{}
	list := newList(store, &now)
	_ = list.Refresh(context.Background())
	list.sweep(context.Background())
	want := now.Add(-time.Hour - keptPast)
	if !store.since.Equal(want) || !store.swept.Equal(want) {
		t.Fatalf("since %v swept %v, want %v", store.since, store.swept, want)
	}
}

type fakeKeys struct {
	Manager
	err     error
	revoked []int64
}

func (f *fakeKeys) Revoke(_ context.Context, _, _ string, keyID int64) error {
	if f.err != nil {
		return f.err
	}
	f.revoked = append(f.revoked, keyID)
	return nil
}

func TestARevokeIsListedAfterAuthAndAppliesHereAtOnce(t *testing.T) {
	now := revokedAt
	store := &memoryStore{}
	list := newList(store, &now)
	auth := &fakeKeys{}
	if err := Recording(auth, list).Revoke(context.Background(), "acme", "p1", 4); err != nil {
		t.Fatal(err)
	}
	if len(store.rows) != 1 || store.rows[0] != (domain.RevokedAPIKey{ProjectID: "p1", KeyID: 4, RevokedAt: revokedAt}) {
		t.Fatalf("rows %+v", store.rows)
	}
	if !list.Revoked("p1", 4, revokedAt.Add(-time.Minute)) {
		t.Fatal("not applied on this copy")
	}
}

func TestAKeyAuthDidNotRevokeIsNeverListed(t *testing.T) {
	now := revokedAt
	store := &memoryStore{}
	refused := errors.New("auth down")
	err := Recording(&fakeKeys{err: refused}, newList(store, &now)).Revoke(context.Background(), "acme", "p1", 4)
	if !errors.Is(err, refused) || len(store.rows) != 0 {
		t.Fatalf("%v %+v", err, store.rows)
	}
}

func TestARowThatCannotBeWrittenIsSaidAndCanBeTriedAgain(t *testing.T) {
	now := revokedAt
	store := &memoryStore{recordErr: errors.New("down")}
	keys := Recording(&fakeKeys{}, newList(store, &now))
	if err := keys.Revoke(context.Background(), "acme", "p1", 4); !errors.Is(err, ErrNotListed) {
		t.Fatalf("%v", err)
	}
	store.recordErr = nil
	if err := keys.Revoke(context.Background(), "acme", "p1", 4); err != nil || len(store.rows) != 1 {
		t.Fatalf("%v %+v", err, store.rows)
	}
}

func TestNoAuthServiceStaysNoManager(t *testing.T) {
	if Recording(nil, nil) != nil {
		t.Fatal("a manager out of nothing")
	}
}
