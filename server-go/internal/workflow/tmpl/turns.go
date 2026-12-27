package tmpl

import (
	"context"
	"slices"
	"sync"
)

// turns hands out the slots so that no project can hold the others back: a
// project has one job at a time, and those with something waiting are served one
// job each in a round.
type turns struct {
	mu      sync.Mutex
	free    int
	busy    map[string]bool // projects holding a slot
	order   []string        // projects with waiters, the next one first
	waiting map[string][]chan struct{}
}

func newTurns(slots int) *turns {
	return &turns{free: slots, busy: map[string]bool{}, waiting: map[string][]chan struct{}{}}
}

func (q *turns) acquire(ctx context.Context, project string) error {
	turn := make(chan struct{})
	q.mu.Lock()
	if len(q.waiting[project]) == 0 {
		q.order = append(q.order, project)
	}
	q.waiting[project] = append(q.waiting[project], turn)
	q.serve()
	q.mu.Unlock()
	select {
	case <-turn:
		return nil
	case <-ctx.Done():
		if !q.leave(project, turn) {
			q.release(project) // the turn came as we gave up: pass it on
		}
		return ctx.Err()
	}
}

// serve gives the free slots to the next projects that hold none. The lock is held.
func (q *turns) serve() {
	for i := 0; q.free > 0 && i < len(q.order); {
		project := q.order[i]
		if q.busy[project] {
			i++
			continue
		}
		q.order = slices.Delete(q.order, i, i+1)
		turn, rest := q.waiting[project][0], q.waiting[project][1:]
		if len(rest) > 0 {
			q.waiting[project] = rest
			q.order = append(q.order, project)
		} else {
			delete(q.waiting, project)
		}
		q.busy[project] = true
		q.free--
		close(turn)
	}
}

// leave takes a waiter out of the line; false when it was already served.
func (q *turns) leave(project string, turn chan struct{}) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := slices.Index(q.waiting[project], turn)
	if i < 0 {
		return false
	}
	q.waiting[project] = slices.Delete(q.waiting[project], i, i+1)
	if len(q.waiting[project]) == 0 {
		delete(q.waiting, project)
		q.order = slices.DeleteFunc(q.order, func(p string) bool { return p == project })
	}
	return true
}

func (q *turns) release(project string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.busy, project)
	q.free++
	q.serve()
}

func (q *turns) waiters() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := 0
	for _, w := range q.waiting {
		n += len(w)
	}
	return n
}
