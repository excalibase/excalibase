package duework

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// fakeRoutes keeps one job in memory; an error set here is the database's answer.
type fakeRoutes struct {
	storage.RouteStore
	mu   sync.Mutex
	job  storage.RouteJob
	rest time.Duration
	note string
	// back counts the times the job was put back, tried is how, also when it failed; over says its row is gone.
	back  int
	tried storage.RouteJob
	over  bool
	// lost: the row is somebody else's.
	lost                              bool
	endLost                           bool
	saveErr, endErr, backErr, askErr  error
	claimErr, noteErr                 error
	last, noted                       int64
	claims                            []storage.RouteClaim
	hand                              []storage.RouteJob
	freed                             []string
	accepted, backFails, extendedRows int
	// takenBack is the answer whether the customer took the job back; takenErr the database's error to that question.
	takenBack bool
	takenErr  error
}

func (f *fakeRoutes) TakenBack(context.Context, storage.RouteJob) (bool, error) {
	return f.takenBack, f.takenErr
}

func (f *fakeRoutes) ClaimRoutes(_ context.Context, claim storage.RouteClaim) ([]storage.RouteJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims = append(f.claims, claim)
	return f.hand, f.claimErr
}

func (f *fakeRoutes) FreeClaim(_ context.Context, owner string) error {
	f.freed = append(f.freed, owner)
	return nil
}

func (f *fakeRoutes) SaveRoute(_ context.Context, job storage.RouteJob, work func(tx *sql.Tx) error) (bool, error) {
	if f.saveErr != nil || f.lost {
		return false, f.saveErr
	}
	if work != nil {
		if err := work(nil); err != nil {
			return false, err
		}
	}
	job.Data, job.Done = maps.Clone(job.Data), slices.Clone(job.Done)
	f.job = job
	return true, nil
}

func (f *fakeRoutes) EndRoute(_ context.Context, _ storage.RouteJob, work func(tx *sql.Tx) error) (bool, error) {
	if f.endErr != nil {
		return false, f.endErr
	}
	if f.endLost {
		return false, nil
	}
	if err := work(nil); err != nil {
		return false, err
	}
	f.over = true
	return true, nil
}

func (f *fakeRoutes) PutBackRoute(_ context.Context, job storage.RouteJob, in time.Duration, note string) (bool, error) {
	f.back++
	f.tried = job
	if f.backFails > 0 {
		f.backFails--
		return false, errors.New("the database is away")
	}
	if f.backErr != nil {
		return false, f.backErr
	}
	f.job, f.rest, f.note = job, in, note
	return !f.lost, nil
}

func (f *fakeRoutes) ExtendRoute(context.Context, storage.RouteJob, time.Duration) (bool, error) {
	f.extendedRows++
	return !f.lost, nil
}

func (f *fakeRoutes) Numbers(context.Context) (int64, int64, error) { return f.last, f.noted, f.askErr }

func (f *fakeRoutes) NoteNumber(_ context.Context, n int64) error {
	if f.noteErr == nil {
		f.noted = n
	}
	return f.noteErr
}

func (f *fakeRoutes) Accepted(context.Context) error {
	f.accepted++
	f.noted += 1000
	return f.noteErr
}

// fakeNote is the note outside in memory.
type fakeNote struct {
	seen              int64
	seenErr, raiseErr error
}

func (n *fakeNote) Seen(context.Context) (int64, error) { return n.seen, n.seenErr }

func (n *fakeNote) Raise(_ context.Context, number int64) error {
	if n.raiseErr == nil {
		n.seen = max(n.seen, number)
	}
	return n.raiseErr
}
