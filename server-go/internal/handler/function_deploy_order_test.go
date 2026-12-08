package handler

import (
	"encoding/json"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// orderedRuntime answers /deploy by what the bundle says: a bundle holding "slow-fail" is held until release and
// then refused, "slow-ok" is held and then accepted, any other is accepted at once. It records the bundles in the
// order the runtime took them.
type orderedRuntime struct {
	*httptest.Server
	release chan struct{}
	arrived chan string
	mu      sync.Mutex
	taken   []string
}

func newOrderedRuntime(t *testing.T) *orderedRuntime {
	t.Helper()
	o := &orderedRuntime{release: make(chan struct{}), arrived: make(chan string, 8)}
	o.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(body, &req)
		w.Header().Set(sharedContentType, sharedMIMEJSON)
		if strings.Contains(req.Code, "slow-") {
			o.arrived <- req.Code
			<-o.release
		}
		if strings.Contains(req.Code, "slow-fail") {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "the module does not load"})
			return
		}
		o.mu.Lock()
		o.taken = append(o.taken, req.Code)
		o.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	}))
	t.Cleanup(o.Close)
	return o
}

func (o *orderedRuntime) last() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.taken) == 0 {
		return ""
	}
	return o.taken[len(o.taken)-1]
}

// Two deploys of one function at once: the one that asked later is the one that stays, in the store and in the
// runtime, whatever happens to the slower one before it.
func TestCreateFunction_ALaterDeployWinsOverASlowerOlderThatIsRefused(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	router := functionCreateRouter(h)
	if w := deployFunction(router, "export default () => new Response('v0')"); w.Code != http.StatusCreated {
		t.Fatalf("first deploy: %d %s", w.Code, w.Body.String())
	}

	var wg sync.WaitGroup
	older := make(chan int, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		older <- deployFunction(router, "export default () => new Response('slow-fail')").Code
	}()
	<-runtime.arrived // the older one is in the runtime's check
	newer := make(chan int, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		newer <- deployFunction(router, "export default () => new Response('v2')").Code
	}()
	time.Sleep(200 * time.Millisecond) // the newer one has asked
	close(runtime.release)
	wg.Wait()

	if code := <-older; code != http.StatusBadRequest {
		t.Errorf("the refused older deploy answered %d", code)
	}
	if code := <-newer; code != http.StatusCreated {
		t.Fatalf("the later deploy answered %d", code)
	}
	fn, err := h.store.Get("proj_p1", "hello")
	if err != nil || fn == nil || !strings.Contains(fn.Files[0].Content, "v2") {
		t.Errorf("the store does not hold the later deploy: %+v (%v)", fn, err)
	}
	if got := runtime.last(); !strings.Contains(got, "v2") {
		t.Errorf("the runtime serves %q, not the later deploy", got)
	}
}

// A slow older check that is accepted must not land after, and replace, a newer accepted one.
func TestCreateFunction_ASlowerOlderAcceptedDeployDoesNotReplaceTheNewer(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	router := functionCreateRouter(h)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		deployFunction(router, "export default () => new Response('slow-ok')")
	}()
	<-runtime.arrived
	go func() {
		defer wg.Done()
		deployFunction(router, "export default () => new Response('v2')")
	}()
	time.Sleep(200 * time.Millisecond)
	close(runtime.release)
	wg.Wait()

	fn, _ := h.store.Get("proj_p1", "hello")
	if fn == nil || !strings.Contains(fn.Files[0].Content, "v2") {
		t.Errorf("the store does not hold the later deploy: %+v", fn)
	}
	if got := runtime.last(); !strings.Contains(got, "v2") {
		t.Errorf("the runtime serves %q, not the later deploy", got)
	}
}

// A secret or egress change redeploys every stored function. It takes the same turn as a deploy of that function, and
// pushes what the store holds once the turn comes, not what it held when the change began.
func TestPushAllFunctions_WaitsForADeployInFlightAndPushesTheNewVersion(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	router := functionCreateRouter(h)
	if w := deployFunction(router, "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d", w.Code)
	}
	release, err := h.deploys.acquire(t.Context(), "proj_p1/hello")
	if err != nil {
		t.Fatal(err)
	}
	pushed := make(chan error, 1)
	go func() { pushed <- h.pushAllFunctions(httptest.NewRequest(http.MethodPost, "/", nil), "proj_p1") }()

	select {
	case <-pushed:
		t.Fatal("the redeploy did not wait for the deploy in flight")
	case <-time.After(200 * time.Millisecond):
	}
	stored, _ := h.store.Get("proj_p1", "hello")
	stored.Files[0].Content = "export default () => new Response('v2')"
	if err := h.store.Save(stored); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-pushed; err != nil {
		t.Fatal(err)
	}
	if got := runtime.last(); !strings.Contains(got, "v2") {
		t.Errorf("the redeploy pushed %q, an older version than the store holds", got)
	}
}

// A runtime that is down is not the function's fault: the redeploy is not blamed on the code (no 400), and the
// version that was accepted stays the stored one.
func TestCreateFunction_ARuntimeThatIsDownIsNotBlamedOnTheCodeAndKeepsTheOldVersion(t *testing.T) {
	var failDeploys atomic.Bool
	runtime, _ := functionRuntimeServer(t, &failDeploys)
	client := edgefn.NewRuntimeClient(runtime.URL, "")
	client.SetRetryBudget(0)
	h := NewFunctionHandler(edgefn.NewFunctionStore(t.TempDir()), edgefn.NewSecretsStore(newFakeVault()), client,
		&inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{"proj_p1": {ProjectID: "proj_p1", OrgID: "default"}}}, nil, testAPIBase)
	router := functionCreateRouter(h)
	if w := deployFunction(router, "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("first deploy: %d", w.Code)
	}
	runtime.Close()

	w := deployFunction(router, "export default () => new Response('v2')")
	if w.Code == http.StatusBadRequest || w.Code < 500 {
		t.Fatalf("a down runtime answered %d %s: it is not the code's fault", w.Code, w.Body.String())
	}
	fn, _ := h.store.Get("proj_p1", "hello")
	if fn == nil || !strings.Contains(fn.Files[0].Content, "v1") {
		t.Errorf("the stored version is not the accepted one: %+v", fn)
	}
}
