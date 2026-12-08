package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// boundedPool stands in for a lock pool of fixed size: a lock holds one connection from Acquire to Release, and an
// Acquire with none free answers storage.ErrPoolBusy as the real pool does.
type boundedPool struct {
	mu      sync.Mutex
	free    int
	held    map[int64]bool
	maxUsed int
	size    int
}

func newBoundedPool(size int) *boundedPool {
	return &boundedPool{free: size, size: size, held: map[int64]bool{}}
}

func (p *boundedPool) lock(key int64) storage.LeaderLock { return &boundedLock{p: p, key: key} }

func (p *boundedPool) used() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.size - p.free
}

type boundedLock struct {
	p   *boundedPool
	key int64
}

func (l *boundedLock) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	l.p.mu.Lock()
	defer l.p.mu.Unlock()
	if l.p.free == 0 {
		return nil, false, storage.ErrPoolBusy
	}
	if l.p.held[l.key] {
		return nil, false, nil
	}
	l.p.free--
	l.p.held[l.key] = true
	if used := l.p.size - l.p.free; used > l.p.maxUsed {
		l.p.maxUsed = used
	}
	return &boundedLease{l: l}, true, nil
}

type boundedLease struct{ l *boundedLock }

func (b *boundedLease) Release(context.Context) error {
	b.l.p.mu.Lock()
	defer b.l.p.mu.Unlock()
	delete(b.l.p.held, b.l.key)
	b.l.p.free++
	return nil
}
func (b *boundedLease) Valid(context.Context) bool { return true }

// A full set of slow deploys, from one project or many, holds no more than the bound of connections; the rest wait
// without one. The pool the secrets and backups use is a different one, so it is never asked.
func TestDeployLock_SlowDeploysHoldABoundedNumberOfConnections(t *testing.T) {
	pool := newBoundedPool(10) // the one pool the deploys, the secrets and the backups share
	d := newDeployLocks()
	d.share(pool.lock, 2)
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := []string{"proj_a", "proj_b", "proj_c"}[i%3] + "/fn" + string(rune('a'+i))
			release, err := d.acquire(t.Context(), key)
			if err != nil {
				t.Errorf("acquire %s: %v", key, err)
				return
			}
			time.Sleep(60 * time.Millisecond)
			release()
		}()
	}
	time.Sleep(120 * time.Millisecond)
	if _, got, err := pool.lock(1).Acquire(t.Context()); err != nil || !got {
		t.Errorf("a secrets lock stalled behind the deploys: got=%v err=%v", got, err)
	}
	wg.Wait()
	if pool.maxUsed > 3 { // two deploys and the one secrets lock taken above
		t.Errorf("deploys and a secrets lock held %d connections at once", pool.maxUsed)
	}
	if n := pool.maxUsed; n == 0 {
		t.Error("the shared lock was never used")
	}
}

// One project cannot take every slot: with a project's slow deploys filling its share, another project's deploy
// still gets its turn at once.
func TestDeployLock_OneProjectCannotTakeEveryConnection(t *testing.T) {
	pool := newBoundedPool(10)
	d := newDeployLocks()
	d.share(pool.lock, 2)
	hold := make(chan struct{})
	var holding atomic.Int32
	for i := range 10 {
		go func() {
			release, err := d.acquire(t.Context(), "proj_hog/fn"+string(rune('a'+i)))
			if err == nil {
				holding.Add(1)
				<-hold
				release()
			}
		}()
	}
	defer close(hold)
	time.Sleep(300 * time.Millisecond)
	if n := holding.Load(); n > 1 {
		t.Errorf("one project holds %d turns at once; its share is 1", n)
	}
	got := make(chan struct{})
	go func() {
		release, err := d.acquire(t.Context(), "proj_other/fn")
		if err == nil {
			release()
		}
		close(got)
	}()
	select {
	case <-got:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("another project's deploy waited behind one project's")
	}
}

// coldRuntime does not hold the function until it is deployed. A deploy takes a while, as a worker boot does.
type coldRuntime struct {
	*httptest.Server
	deploys  atomic.Int32
	deployed atomic.Bool
}

func newColdRuntime(t *testing.T, boot time.Duration) *coldRuntime {
	t.Helper()
	c := &coldRuntime{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(sharedContentType, sharedMIMEJSON)
		switch {
		case r.URL.Path == "/deploy":
			_, _ = io.Copy(io.Discard, r.Body)
			c.deploys.Add(1)
			time.Sleep(boot)
			c.deployed.Store(true)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case strings.HasPrefix(r.URL.Path, "/invoke/"):
			if !c.deployed.Load() {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"not found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "body": "ok"})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{}"))
		}
	}))
	t.Cleanup(c.Close)
	return c
}

// After a runtime restart, twenty invokes of one function at once load it once, and none waits twenty boots.
func TestInvokeDeployed_ColdStartLoadsTheFunctionOnceForConcurrentInvokes(t *testing.T) {
	runtime := newColdRuntime(t, 250*time.Millisecond)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	router := functionCreateRouter(h)
	if w := deployFunction(router, "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d", w.Code)
	}
	runtime.deployed.Store(false) // the runtime restarted
	runtime.deploys.Store(0)
	fn, _ := h.store.Get("proj_p1", "hello")
	client, err := h.runtimeClientFor(t.Context(), "proj_p1")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := h.invokeDeployed(t.Context(), client, fn, edgefn.InvokeRequest{}); err != nil {
				t.Errorf("invoke: %v", err)
			}
		}()
	}
	wg.Wait()
	if n := runtime.deploys.Load(); n != 1 {
		t.Errorf("%d redeploys for twenty cold invokes, want 1", n)
	}
	if took := time.Since(start); took > 900*time.Millisecond {
		t.Errorf("the last invoke waited %v: they queued one boot after another", took)
	}
}

// A secret changed while invokes wait is not missed: the change's own redeploy takes the turn after the cold start
// and ships the new value, and a function loaded again after the change is loaded with it.
func TestInvokeDeployed_ASecretChangedDuringAColdStartStillLands(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	if w := deployFunction(functionCreateRouter(h), "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d", w.Code)
	}
	client, _ := h.runtimeClientFor(t.Context(), "proj_p1")
	fn, _ := h.store.Get("proj_p1", "hello")
	seen := h.loads.current("proj_p1/hello")
	if err := h.secrets.Set("proj_p1", "API_KEY", "rotated"); err != nil {
		t.Fatal(err)
	}
	if err := h.pushAllFunctions(httptest.NewRequest(http.MethodPost, "/", nil), "proj_p1"); err != nil {
		t.Fatal(err)
	}
	if err := h.redeployFunction(t.Context(), client, fn, seen); err != nil {
		t.Fatal(err)
	}
	if got := runtime.lastSecrets()["API_KEY"]; got != "rotated" {
		t.Errorf("the runtime holds API_KEY=%q", got)
	}
}

// The replay that meets cold-start invokes does not load a function the invokes have just loaded.
func TestReplayDeploy_SkipsAFunctionAColdInvokeJustLoaded(t *testing.T) {
	runtime := newColdRuntime(t, 50*time.Millisecond)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	if w := deployFunction(functionCreateRouter(h), "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d", w.Code)
	}
	runtime.deployed.Store(false)
	runtime.deploys.Store(0)
	requests, err := h.ReplayDeploys(t.Context(), "proj_p1")
	if err != nil || len(requests) != 1 {
		t.Fatalf("replay set: %v %v", requests, err)
	}
	fn, _ := h.store.Get("proj_p1", "hello")
	client, _ := h.runtimeClientFor(t.Context(), "proj_p1")
	if _, err := h.invokeDeployed(t.Context(), client, fn, edgefn.InvokeRequest{}); err != nil {
		t.Fatal(err)
	}
	target, _ := h.ReplayRuntimeFor(t.Context(), "proj_p1")
	if err := target.Deploy(t.Context(), requests[0]); err != nil {
		t.Fatal(err)
	}
	if n := runtime.deploys.Load(); n != 1 {
		t.Errorf("%d deploys: the replay loaded what the invoke had loaded", n)
	}
}
