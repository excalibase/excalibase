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
	onSweep    func()

	challenges   map[string]*ChallengeRecord
	created      []*Key
	issueErr     error
	burnErr      error
	createErr    error
	purgeErr     error
	purgedBefore []time.Time

	pending         map[string]*PendingRecord
	pendingErr      error
	pendingPurged   []time.Time
	tombstonePurges []time.Time
	tombstoneErr    error
	reminders       []ExpiryReminder
	remindErr       error
	remindCalls     int
}

func (f *fakeStore) StorePending(_ context.Context, record PendingRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pendingErr != nil {
		return f.pendingErr
	}
	if f.pending == nil {
		f.pending = map[string]*PendingRecord{}
	}
	f.pending[record.Hash] = &record
	return nil
}

// ConfirmPending is single-use, scoped to the user and spends nothing when the
// key cannot be saved, as the transaction does.
func (f *fakeStore) ConfirmPending(ctx context.Context, userID, hash string, now time.Time) (*Key, error) {
	f.mu.Lock()
	record, pendingErr := f.pending[hash], f.pendingErr
	f.mu.Unlock()
	if pendingErr != nil {
		return nil, pendingErr
	}
	if record == nil || record.Key.UserID != userID {
		return nil, ErrNoPending
	}
	if now.Before(record.ConfirmBy) {
		key := record.Key
		key.CreatedAt = now
		if err := f.Create(ctx, &key, now); err != nil {
			return nil, err
		}
		f.forgetPending(hash)
		return &key, nil
	}
	f.forgetPending(hash)
	return nil, ErrCannotAdd
}

func (f *fakeStore) forgetPending(hash string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.pending, hash)
}

func (f *fakeStore) PurgePending(_ context.Context, before time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pendingPurged = append(f.pendingPurged, before)
	return 0, nil
}

func (f *fakeStore) ClaimExpiryReminders(context.Context, time.Time) ([]ExpiryReminder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.remindCalls++
	return f.reminders, f.remindErr
}

func (f *fakeStore) Create(_ context.Context, key *Key, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return f.createErr
	}
	f.created = append(f.created, key)
	return nil
}

func (f *fakeStore) IssueChallenge(_ context.Context, record ChallengeRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.issueErr != nil {
		return f.issueErr
	}
	if f.challenges == nil {
		f.challenges = map[string]*ChallengeRecord{}
	}
	f.challenges[record.Hash] = &record
	return nil
}

// BurnChallenge is single-use and scoped to the user, as the SQL is.
func (f *fakeStore) BurnChallenge(_ context.Context, userID, hash string, _ time.Time) (*ChallengeRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.burnErr != nil {
		return nil, f.burnErr
	}
	record := f.challenges[hash]
	if record == nil || record.UserID != userID {
		return nil, ErrNoChallenge
	}
	delete(f.challenges, hash)
	return record, nil
}

func (f *fakeStore) PurgeChallenges(_ context.Context, before time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.purgedBefore = append(f.purgedBefore, before)
	return 0, f.purgeErr
}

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

func (f *fakeStore) PurgeRevokedOfDeletedUsers(_ context.Context, before time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tombstonePurges = append(f.tombstonePurges, before)
	return 0, f.tombstoneErr
}

func (f *fakeStore) RevokeForDeletedUsers(context.Context, time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweepCalls++
	if f.onSweep != nil {
		f.onSweep()
	}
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
	if store.sweepCalls != 3 {
		t.Fatalf("sweeps = %d, want the start sweep and 2 ticks even after an error", store.sweepCalls)
	}
}

func TestSweeperSweepsOnceAtStartBeforeAnyTick(t *testing.T) {
	store := &fakeStore{}
	swept := make(chan struct{}, 1)
	store.onSweep = func() { swept <- struct{}{} }
	sweeper := NewSweeper(store, time.Hour)
	sweeper.tick = func(time.Duration) (<-chan time.Time, func()) { return make(chan time.Time), func() {} }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go sweeper.Run(ctx)
	select {
	case <-swept:
	case <-time.After(5 * time.Second):
		t.Fatal("no sweep at start; a restart would leave deleted users' keys active for a whole interval")
	}
}
