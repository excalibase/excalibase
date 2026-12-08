package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

// coldRuntime does not hold the function until it is deployed. A deploy takes a while, as a worker boot does.
type coldRuntime struct {
	*httptest.Server
	deploys  atomic.Int32
	deployed atomic.Bool
	// the first load is forgotten at once, as if the runtime restarted again right after it
	forgetAfterFirstLoad atomic.Bool
	forgot               atomic.Bool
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
			if c.forgetAfterFirstLoad.Load() && c.forgot.CompareAndSwap(false, true) {
				c.deployed.Store(false)
			}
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

// A runtime that restarts again right after a load is healed: the invoke that skipped a load because another had just
// made one finds the function missing once more and loads it itself.
func TestInvokeDeployed_ARuntimeThatRestartsAgainAfterALoadStillHeals(t *testing.T) {
	runtime := newColdRuntime(t, 150*time.Millisecond)
	runtime.forgetAfterFirstLoad.Store(true)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	if w := deployFunction(functionCreateRouter(h), "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d", w.Code)
	}
	runtime.deployed.Store(false)
	runtime.deploys.Store(0)
	runtime.forgot.Store(false)
	fn, _ := h.store.Get("proj_p1", "hello")
	client, _ := h.runtimeClientFor(t.Context(), "proj_p1")
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := h.invokeDeployed(t.Context(), client, fn, edgefn.InvokeRequest{}); err != nil {
				t.Errorf("invoke after a second restart: %v", err)
			}
		}()
	}
	wg.Wait()
}

func handlerWithBrokenTurns(t *testing.T, runtimeURL string) *FunctionHandler {
	t.Helper()
	h, _ := newFunctionHandlerFor(t, runtimeURL)
	turns := newFakeTurns()
	turns.failWith = errors.New("platform database unreachable")
	h.deploys = newTurnLocks(turns)
	return h
}

// With the lease table unreachable a deploy and a delete are refused with 503: a change that cannot be ordered
// against another replica's is not made.
func TestFunctionChanges_AnUnreachableLeaseTableAnswers503(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h := handlerWithBrokenTurns(t, runtime.URL)
	router := functionAdminRouter(h)
	if w := deployFunction(router, "export default () => new Response('v1')"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("deploy answered %d", w.Code)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/projects/proj_p1/functions/hello", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("delete answered %d", w.Code)
	}
}

// A cold-start invoke is no worse than before the turn existed: with the lease table unreachable it still loads the
// function (this replica's own queue keeps its order) rather than failing a request that main would have served.
func TestInvokeDeployed_AnUnreachableLeaseTableDoesNotStopAColdStart(t *testing.T) {
	runtime := newColdRuntime(t, 20*time.Millisecond)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	if w := deployFunction(functionCreateRouter(h), "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d", w.Code)
	}
	turns := newFakeTurns()
	turns.failWith = errors.New("platform database unreachable")
	h.deploys = newTurnLocks(turns)
	runtime.deployed.Store(false)
	fn, _ := h.store.Get("proj_p1", "hello")
	client, _ := h.runtimeClientFor(t.Context(), "proj_p1")
	if _, err := h.invokeDeployed(t.Context(), client, fn, edgefn.InvokeRequest{}); err != nil {
		t.Errorf("cold-start invoke failed with the lease table down: %v", err)
	}
}
