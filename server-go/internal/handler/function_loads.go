package handler

import "sync"

// loadGenerations counts, per function, the times it was loaded into the runtime by this process. A cold-start
// redeploy remembers the count from before its invoke failed: if the count moved while it waited for the turn,
// somebody loaded the function in the meantime and it need not be loaded again (EXC-31). The count is only ever
// compared for a change, so a lost count (a restart of this process) costs one more load and never skips one.
type loadGenerations struct {
	mu  sync.Mutex
	gen map[string]uint64
}

func newLoadGenerations() *loadGenerations { return &loadGenerations{gen: map[string]uint64{}} }

func (l *loadGenerations) current(key string) uint64 {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.gen[key]
}

func (l *loadGenerations) loaded(key string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gen[key]++
}

func (l *loadGenerations) forget(key string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.gen, key)
}

// replaySeen holds, per runtime id, the load count a replay's deploy set was built at.
type replaySeen struct {
	mu   sync.Mutex
	seen map[string]uint64
}

func (r *replaySeen) put(id string, gen uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = map[string]uint64{}
	}
	r.seen[id] = gen
}

func (r *replaySeen) take(id string) (uint64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	gen, ok := r.seen[id]
	delete(r.seen, id)
	return gen, ok
}
