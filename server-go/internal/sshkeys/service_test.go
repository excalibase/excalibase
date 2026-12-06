package sshkeys

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeStore struct {
	mu         sync.Mutex
	keys       []*Key
	revokeErr  error
	sweepCalls int
	sweepErr   error
	sweepCount int64
	revokedFor [2]string
}

func (f *fakeStore) Create(context.Context, *Key, time.Time) error { return nil }

func (f *fakeStore) ListByUser(_ context.Context, userID string) ([]*Key, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*Key
	for _, key := range f.keys {
		if key.UserID == userID {
			out = append(out, key)
		}
	}
	return out, nil
}

func (f *fakeStore) Revoke(_ context.Context, userID, id string, _ time.Time) (*Key, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revokedFor = [2]string{userID, id}
	if f.revokeErr != nil {
		return nil, f.revokeErr
	}
	return &Key{ID: id, UserID: userID}, nil
}

func (f *fakeStore) RevokeForDeletedUsers(context.Context, time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweepCalls++
	return f.sweepCount, f.sweepErr
}

func TestServiceListReturnsOnlyTheCallersKeys(t *testing.T) {
	store := &fakeStore{keys: []*Key{{ID: "a", UserID: "u1"}, {ID: "b", UserID: "u2"}}}
	got, err := NewService(store).List(context.Background(), "u1")
	if err != nil || len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestServiceListNeverReturnsNil(t *testing.T) {
	got, err := NewService(&fakeStore{}).List(context.Background(), "nobody")
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("got %#v %v", got, err)
	}
}

func TestServiceRevokePassesTheCallerAndMapsNotFound(t *testing.T) {
	store := &fakeStore{}
	service := NewService(store)
	if _, err := service.Revoke(context.Background(), "u1", "sshk_x"); err != nil {
		t.Fatal(err)
	}
	if store.revokedFor != [2]string{"u1", "sshk_x"} {
		t.Fatalf("revoked for %v", store.revokedFor)
	}
	store.revokeErr = ErrNotFound
	if _, err := service.Revoke(context.Background(), "u1", "sshk_x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestSweeperRevokesOnEveryTick(t *testing.T) {
	store := &fakeStore{sweepCount: 2}
	ticks := make(chan time.Time)
	done := make(chan struct{})
	sweeper := NewSweeper(store, time.Hour)
	sweeper.tick = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	ctx, cancel := context.WithCancel(context.Background())
	go func() { sweeper.Run(ctx); close(done) }()
	ticks <- time.Now()
	ticks <- time.Now()
	cancel()
	<-done
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.sweepCalls < 2 {
		t.Fatalf("sweeps = %d, want at least 2", store.sweepCalls)
	}
}

func TestSweeperSurvivesAFailedSweep(t *testing.T) {
	store := &fakeStore{sweepErr: errors.New("db down")}
	ticks := make(chan time.Time)
	done := make(chan struct{})
	sweeper := NewSweeper(store, time.Hour)
	sweeper.tick = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	ctx, cancel := context.WithCancel(context.Background())
	go func() { sweeper.Run(ctx); close(done) }()
	ticks <- time.Now()
	ticks <- time.Now()
	cancel()
	<-done
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.sweepCalls != 2 {
		t.Fatalf("sweeps = %d, want 2 even after an error", store.sweepCalls)
	}
}
