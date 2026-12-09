// Package shadow checks each request against the IAM policy decision after the
// request has been answered, and counts where the two differ (EXC-978). It
// never takes part in the answer: it adds no work before the response, hands the
// rest to a small bounded pool, and drops a request, counting it, when the pool
// is full. A panic, a slow database or a down one is contained in that pool.
package shadow

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/iam/orgreport"
	chimw "github.com/go-chi/chi/v5/middleware"
)

const (
	defaultWorkers   = 2
	defaultQueueSize = 256
	// defaultTimeout bounds every database read one check makes.
	defaultTimeout = 2 * time.Second
	// policyCacheEntries is how many compiled custom policies the check keeps.
	policyCacheEntries = 512
)

// Options wires one Shadow. Flags, Directory and Grants are required; the rest
// have defaults.
type Options struct {
	Flags     features.Flags
	Directory decision.Directory
	Grants    iam.GrantSource
	Workers   int
	QueueSize int
	Timeout   time.Duration
	// PoolStats reads the platform pool the check shares with the requests; nil means never busy.
	PoolStats func() sql.DBStats
	// Observe is told each Result after it is counted; tests read it.
	Observe func(Result)
}

// Shadow is the middleware and the pool behind it.
type Shadow struct {
	flags     features.Flags
	directory decision.Directory
	grants    iam.GrantSource
	cache     *iam.Cache
	timeout   time.Duration
	observe   func(Result)
	poolStats func() sql.DBStats
	limiter   *lineLimiter
	workers   int

	queue   chan job
	gate    sync.Mutex
	closed  bool
	started atomic.Bool
	pending sync.WaitGroup
	stop    chan struct{}
	stopped sync.WaitGroup
}

// New builds a Shadow. No goroutine runs until the first request is queued, so
// one that is never switched on does nothing.
func New(options Options) *Shadow {
	shadow := &Shadow{
		flags: options.Flags, directory: options.Directory, grants: options.Grants,
		cache: iam.NewCache(policyCacheEntries), timeout: options.Timeout, observe: options.Observe,
		poolStats: options.PoolStats,
		limiter:   &lineLimiter{now: time.Now}, workers: options.Workers,
		queue: make(chan job, queueSizeOf(options.QueueSize)), stop: make(chan struct{}),
	}
	if shadow.timeout <= 0 {
		shadow.timeout = defaultTimeout
	}
	if shadow.workers <= 0 {
		shadow.workers = defaultWorkers
	}
	return shadow
}

func queueSizeOf(size int) int {
	if size <= 0 {
		return defaultQueueSize
	}
	return size
}

// Middleware answers the request exactly as next does. With the flag off it is
// next and nothing more. With it on, once next has returned, the credential and
// what the router matched are copied out and queued.
func (s *Shadow) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !features.Enabled(r.Context(), s.flags, features.IAMShadow) {
			next.ServeHTTP(w, r)
			return
		}
		recorder := chimw.NewWrapResponseWriter(w, r.ProtoMajor)
		ctx, report := orgreport.With(r.Context())
		next.ServeHTTP(recorder, r.WithContext(ctx))
		s.enqueue(r, recorder.Status(), report.Org())
	})
}

// enqueue never blocks and never fails the request: whatever goes wrong here
// is counted and the response has already been written.
func (s *Shadow) enqueue(r *http.Request, status int, bodyOrg string) {
	defer func() {
		if recover() != nil {
			s.emit(Result{Kind: KindPanic})
		}
	}()
	if !s.admit() {
		return
	}
	s.pending.Add(1)
	select {
	case s.queue <- jobOf(r, status, bodyOrg):
	default:
		s.pending.Done()
		s.emit(Result{Kind: KindDropped})
	}
}

// admit starts the workers on the first request, unless Close has run. It holds the same lock as
// Close, so no worker starts after Close returned.
func (s *Shadow) admit() bool {
	s.gate.Lock()
	defer s.gate.Unlock()
	if s.closed {
		return false
	}
	if !s.started.Load() {
		s.startWorkers()
	}
	return true
}

func (s *Shadow) startWorkers() {
	s.started.Store(true)
	for i := 0; i < s.workers; i++ {
		s.stopped.Add(1)
		go s.work()
	}
}

func (s *Shadow) work() {
	defer s.stopped.Done()
	for {
		select {
		case queued := <-s.queue:
			s.check(queued)
			s.pending.Done()
		case <-s.stop:
			return
		}
	}
}

// check runs one queued request under the timeout, and keeps a panic inside it.
func (s *Shadow) check(queued job) {
	defer func() {
		if recover() != nil {
			s.emit(Result{Kind: KindPanic})
		}
	}()
	if s.poolBusy() {
		s.emit(Result{Kind: KindSkippedPoolBusy})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	s.process(ctx, queued)
}

// Idle waits until every request queued so far has been checked. Tests use it.
func (s *Shadow) Idle() { s.pending.Wait() }

// Close stops the workers; a request still queued is not checked.
func (s *Shadow) Close() {
	s.gate.Lock()
	if !s.closed {
		s.closed = true
		close(s.stop)
	}
	s.gate.Unlock()
	s.stopped.Wait()
}

func (s *Shadow) emit(result Result) {
	count(result)
	if line := lineOf(result); line != "" && s.limiter.allow() {
		log.Print(line)
	}
	if s.observe != nil {
		s.observe(result)
	}
}

// poolBusy is whether half or more of the platform pool's connections are in
// use, when the check backs off so that it never takes a connection a request needs.
func (s *Shadow) poolBusy() bool {
	if s.poolStats == nil {
		return false
	}
	stats := s.poolStats()
	return stats.MaxOpenConnections > 0 && stats.InUse*2 >= stats.MaxOpenConnections
}
