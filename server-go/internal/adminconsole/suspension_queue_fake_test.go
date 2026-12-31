package adminconsole

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

type workKey struct{ kind, user string }

type workRow struct {
	due, wake, keep, lease time.Time
	owner                  string
	attempts               int
}

// memQueue keeps the rules of the real table's account rows. down makes every call fail.
type memQueue struct {
	storage.DueWorkStore
	mu   sync.Mutex
	rows map[workKey]*workRow
	down func() error
}

func newMemQueue() *memQueue { return &memQueue{rows: map[workKey]*workRow{}} }

func (q *memQueue) note(kind, user string, in time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	due, keep := time.Now().Add(in), time.Now().Add(SettleAfter)
	for key, other := range q.rows {
		if key.user == user && key.kind != kind && other.owner == "" {
			delete(q.rows, key)
		}
	}
	row, ok := q.rows[workKey{kind, user}]
	switch {
	case !ok:
		q.rows[workKey{kind, user}] = &workRow{due: due, keep: keep}
		return
	case row.owner == "" && due.Before(row.due):
		row.due = due
	case row.owner != "" && (row.wake.IsZero() || due.Before(row.wake)):
		row.wake = due
	}
	row.keep = keep
}

func (q *memQueue) finish(kind, user, owner string) (bool, time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	row := q.rows[workKey{kind, user}]
	if row == nil || row.owner != owner || !row.wake.IsZero() || row.keep.After(time.Now()) {
		if row != nil && !row.keep.IsZero() {
			return false, row.keep
		}
		return false, time.Now()
	}
	delete(q.rows, workKey{kind, user})
	return true, time.Time{}
}

func (q *memQueue) opening(user string) (time.Time, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if row := q.rows[workKey{storage.DueAccountOpen, user}]; row != nil {
		return row.keep, true
	}
	return time.Time{}, false
}

func (q *memQueue) noted() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.rows)
}

// as is the table as one server sees it.
func (q *memQueue) as(alive func() error) storage.DueWorkStore {
	return serverQueue{memQueue: q, alive: alive}
}

type serverQueue struct {
	*memQueue
	alive func() error
}

func (q serverQueue) ClaimDueWork(_ context.Context, owner string, now time.Time, lease time.Duration, limit int, kinds []string) ([]storage.DueWork, error) {
	if err := q.alive(); err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	out := []storage.DueWork{}
	for key, row := range q.rows {
		if len(out) < limit && slices.Contains(kinds, key.kind) && !row.due.After(now) && !row.lease.After(now) {
			row.owner, row.lease, row.wake, row.attempts = owner, now.Add(lease), time.Time{}, row.attempts+1
			out = append(out, storage.DueWork{Kind: key.kind, ProjectID: key.user, Attempts: row.attempts, Owner: owner})
		}
	}
	return out, nil
}

func (q serverQueue) owned(kind, user, owner string, do func(*workRow)) (bool, error) {
	if err := q.alive(); err != nil {
		return false, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	row := q.rows[workKey{kind, user}]
	if row == nil || row.owner != owner {
		return false, nil
	}
	do(row)
	return true, nil
}

func (q serverQueue) ExtendDueWork(_ context.Context, kind, user, owner string, now time.Time, lease time.Duration) (bool, error) {
	return q.owned(kind, user, owner, func(row *workRow) { row.lease = now.Add(lease) })
}

func (q serverQueue) release(kind, user, owner string, next time.Time) (bool, error) {
	return q.owned(kind, user, owner, func(row *workRow) {
		if !row.wake.IsZero() && row.wake.Before(next) {
			next = row.wake
		}
		row.due, row.wake, row.owner, row.lease = next, time.Time{}, "", time.Time{}
	})
}

func (q serverQueue) CompleteDueWork(_ context.Context, kind, user, owner string, next, _ time.Time) (bool, error) {
	return q.release(kind, user, owner, next)
}

func (q serverQueue) FailDueWork(_ context.Context, kind, user, owner string, retry, _ time.Time, _ string) (bool, error) {
	return q.release(kind, user, owner, retry)
}

func (q serverQueue) RemoveDueWork(context.Context, string, string, string) (bool, error) {
	return false, nil
}

// listedQueue offers the accounts an older fake lists as unsettled, each once at a time.
type listedQueue struct {
	storage.DueWorkStore
	list interface {
		Unsettled(context.Context, time.Duration) ([]UnsettledAccount, error)
	}
	mu   sync.Mutex
	busy map[string]bool
}

// UnsettledAccount is an account such a fake lists.
type UnsettledAccount struct {
	UserID    string
	Suspended bool
}

func newListedQueue(list interface {
	Unsettled(context.Context, time.Duration) ([]UnsettledAccount, error)
}) *listedQueue {
	return &listedQueue{list: list, busy: map[string]bool{}}
}

func (q *listedQueue) ClaimDueWork(ctx context.Context, _ string, _ time.Time, _ time.Duration, limit int, kinds []string) ([]storage.DueWork, error) {
	accounts, err := q.list.Unsettled(ctx, 0)
	if err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	out := []storage.DueWork{}
	for _, account := range accounts {
		kind := storage.DueAccountOpen
		if account.Suspended {
			kind = storage.DueAccountClose
		}
		if len(out) < limit && slices.Contains(kinds, kind) && !q.busy[kind+account.UserID] {
			q.busy[kind+account.UserID] = true
			out = append(out, storage.DueWork{Kind: kind, ProjectID: account.UserID, Attempts: 1})
		}
	}
	return out, nil
}

func (q *listedQueue) end(kind, user string) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.busy, kind+user)
	return true, nil
}

func (q *listedQueue) ExtendDueWork(context.Context, string, string, string, time.Time, time.Duration) (bool, error) {
	return true, nil
}

func (q *listedQueue) CompleteDueWork(_ context.Context, kind, user, _ string, _, _ time.Time) (bool, error) {
	return q.end(kind, user)
}

func (q *listedQueue) FailDueWork(_ context.Context, kind, user, _ string, _, _ time.Time, _ string) (bool, error) {
	return q.end(kind, user)
}
