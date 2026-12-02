package duework

import (
	"context"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// fakeStore records what the dispatcher does to the rows it claimed.
type fakeStore struct {
	storage.DueWorkStore
	mu        sync.Mutex
	queue     []storage.DueWork
	completed []call
	failed    []call
	released  []call
	deleted   []call
	extends   int
	// extendOK is what ExtendDueWork answers; extendErr, when set, is its error.
	extendOK  bool
	extendErr error
	// removeBusy makes RemoveDueWork refuse, as when a wake arrived during the run.
	removeBusy bool
	// extendBlock makes ExtendDueWork hang until its context ends, as a stalled connection does.
	extendBlock bool
	claimKinds  []string
}

type call struct {
	kind, project string
	at            time.Time
	err           string
}

func newFakeStore(rows ...storage.DueWork) *fakeStore {
	return &fakeStore{queue: rows, extendOK: true}
}

func (f *fakeStore) ClaimDueWork(_ context.Context, _ string, _ time.Time, _ time.Duration, limit int, kinds []string) ([]storage.DueWork, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimKinds = kinds
	n := min(limit, len(f.queue))
	out := f.queue[:n]
	f.queue = f.queue[n:]
	return out, nil
}

func (f *fakeStore) ExtendDueWork(ctx context.Context, _ string, _ string, _ string, _ time.Time, _ time.Duration) (bool, error) {
	f.mu.Lock()
	block := f.extendBlock
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return false, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.extends++
	return f.extendOK, f.extendErr
}

func (f *fakeStore) CompleteDueWork(_ context.Context, kind, project, _ string, next, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completed = append(f.completed, call{kind: kind, project: project, at: next})
	return true, nil
}

func (f *fakeStore) FailDueWork(_ context.Context, kind, project, _ string, retryAt, _ time.Time, errText string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed = append(f.failed, call{kind: kind, project: project, at: retryAt, err: errText})
	return true, nil
}

func (f *fakeStore) ReleaseDueWork(_ context.Context, kind, project, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = append(f.released, call{kind: kind, project: project})
	return true, nil
}

func (f *fakeStore) RemoveDueWork(_ context.Context, kind, project, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.removeBusy {
		return false, nil
	}
	f.deleted = append(f.deleted, call{kind: kind, project: project})
	return true, nil
}

func (f *fakeStore) snapshot() (completed, failed, released, deleted []call) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.completed...), append([]call(nil), f.failed...),
		append([]call(nil), f.released...), append([]call(nil), f.deleted...)
}
