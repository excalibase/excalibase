package handler

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/go-chi/chi/v5"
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
	release     chan struct{}
	arrived     chan string
	mu          sync.Mutex
	taken       []string
	secrets     []map[string]string
	lostAnswer  string            // a bundle holding this is taken, then answered with an error
	afterAccept func(code string) // runs once a bundle was taken
	onDeploy    func()            // runs while the runtime holds a deploy, before it answers
	cronReport  string            // the cronJobs field of its answer; empty is a runtime that sends none
}

func newOrderedRuntime(t *testing.T) *orderedRuntime {
	t.Helper()
	o := &orderedRuntime{release: make(chan struct{}), arrived: make(chan string, 8)}
	o.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(sharedContentType, sharedMIMEJSON)
		if r.URL.Path != "/deploy" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{}"))
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Code    string            `json:"code"`
			Secrets map[string]string `json:"secrets"`
		}
		_ = json.Unmarshal(body, &req)
		if o.onDeploy != nil {
			o.onDeploy()
		}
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
		o.secrets = append(o.secrets, req.Secrets)
		o.mu.Unlock()
		if o.afterAccept != nil {
			o.afterAccept(req.Code)
		}
		if o.lostAnswer != "" && strings.Contains(req.Code, o.lostAnswer) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"lost"}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		answer := map[string]any{"status": "ok"}
		if o.cronReport != "" {
			answer["cronJobs"] = json.RawMessage(o.cronReport)
		}
		_ = json.NewEncoder(w).Encode(answer)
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
	_, release, err := h.deploys.acquire(t.Context(), "proj_p1/hello")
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

func (o *orderedRuntime) lastSecrets() map[string]string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.secrets) == 0 {
		return nil
	}
	return o.secrets[len(o.secrets)-1]
}

func functionAdminRouter(h *FunctionHandler) chi.Router {
	router := functionCreateRouter(h)
	router.Delete("/api/projects/{projectId}/functions/{fnId}", h.Delete)
	return router
}

// A delete asked while a deploy of the function is in its check waits for it. Otherwise the deploy that is then
// refused puts the record it saw back, and the deleted function comes back.
func TestDeleteFunction_WaitsForADeployInFlightAndStaysDeleted(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	router := functionAdminRouter(h)
	if w := deployFunction(router, "export default () => new Response('v0')"); w.Code != http.StatusCreated {
		t.Fatalf("first deploy: %d", w.Code)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		deployFunction(router, "export default () => new Response('slow-fail')")
	}()
	<-runtime.arrived
	deleted := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/projects/proj_p1/functions/hello", nil))
		deleted <- w.Code
	}()
	time.Sleep(200 * time.Millisecond)
	close(runtime.release)
	wg.Wait()
	if code := <-deleted; code != http.StatusOK {
		t.Fatalf("delete answered %d", code)
	}
	if fn, _ := h.store.Get("proj_p1", "hello"); fn != nil {
		t.Errorf("the deleted function came back with the refused deploy: %+v", fn.Files)
	}
}

// The runtime's metadata callback is another writer of the record: it takes the same turn, so it lands on the
// version a deploy kept and never on one it is about to undo.
func TestReceiveExportMetadata_WaitsForTheTurnOfTheFunction(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	h.runtimeSecret = "s3cret"
	router := functionCreateRouter(h)
	if w := deployFunction(router, "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d", w.Code)
	}
	_, release, err := h.deploys.acquire(t.Context(), "proj_p1/hello")
	if err != nil {
		t.Fatal(err)
	}
	callback := chi.NewRouter()
	callback.Post("/internal/runtime/functions/{fnId}/metadata", h.ReceiveExportMetadata)
	done := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/internal/runtime/functions/hello/metadata",
			strings.NewReader(`{"projectId":"proj_p1","exports":[{"name":"default","kind":"query"}]}`))
		req.Header.Set(runtimeTokenHeader, edgefn.DeriveRuntimeSecret("s3cret", "proj_p1"))
		w := httptest.NewRecorder()
		callback.ServeHTTP(w, req)
		done <- w.Code
	}()
	select {
	case code := <-done:
		t.Fatalf("the callback ran (%d) while a deploy held the function's turn", code)
	case <-time.After(200 * time.Millisecond):
	}
	release()
	if code := <-done; code != http.StatusOK {
		t.Errorf("callback answered %d after the turn", code)
	}
}

// What the platform restart's replay deploys is the record as it is when its turn comes.
func TestReplayDeploy_TakesTheTurnAndPushesTheRecordAsItIsThen(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	router := functionCreateRouter(h)
	if w := deployFunction(router, "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d", w.Code)
	}
	target, err := h.ReplayRuntimeFor(t.Context(), "proj_p1")
	if err != nil {
		t.Fatal(err)
	}
	stale := edgefn.DeployRequest{ID: "proj_p1__hello", Code: "stale-snapshot"}
	_, release, _ := h.deploys.acquire(t.Context(), "proj_p1/hello")
	done := make(chan error, 1)
	go func() { done <- target.Deploy(t.Context(), stale) }()
	select {
	case <-done:
		t.Fatal("the replay did not wait for the function's turn")
	case <-time.After(200 * time.Millisecond):
	}
	stored, _ := h.store.Get("proj_p1", "hello")
	stored.Files[0].Content = "export default () => new Response('v2')"
	if err := h.store.Save(stored); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := runtime.last(); strings.Contains(got, "stale-snapshot") || !strings.Contains(got, "v2") {
		t.Errorf("the replay pushed %q", got)
	}
}

type getFailingStore struct {
	edgefn.Store
	fail atomic.Bool
}

func (s *getFailingStore) Get(projectID, id string) (*edgefn.Function, error) {
	if s.fail.Load() {
		return nil, errors.New("platform store unavailable")
	}
	return s.Store.Get(projectID, id)
}

// A read that failed is not "nothing to push": the change is not applied, and the caller is told.
func TestPushAllFunctions_ReportsAStoreReadThatFailed(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	if w := deployFunction(functionCreateRouter(h), "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d", w.Code)
	}
	failing := &getFailingStore{Store: h.store}
	h.store = failing
	failing.fail.Store(true)
	if err := h.pushAllFunctions(httptest.NewRequest(http.MethodPost, "/", nil), "proj_p1"); err == nil {
		t.Fatal("a failed read was reported as applied")
	}
}

// The secrets a redeploy ships are read when its turn comes: a secret changed while it waited is the one that
// lands, so a rotated secret is never put back by an older push.
func TestPushAllFunctions_ShipsTheSecretsAsTheyAreWhenTheTurnComes(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	if err := h.secrets.Set("proj_p1", "API_KEY", "old-key"); err != nil {
		t.Fatal(err)
	}
	if w := deployFunction(functionCreateRouter(h), "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d", w.Code)
	}
	_, release, _ := h.deploys.acquire(t.Context(), "proj_p1/hello")
	pushed := make(chan error, 1)
	go func() { pushed <- h.pushAllFunctions(httptest.NewRequest(http.MethodPost, "/", nil), "proj_p1") }()
	time.Sleep(200 * time.Millisecond)
	if err := h.secrets.Set("proj_p1", "API_KEY", "rotated-key"); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-pushed; err != nil {
		t.Fatal(err)
	}
	if got := runtime.lastSecrets()["API_KEY"]; got != "rotated-key" {
		t.Errorf("the runtime holds API_KEY=%q after the rotation", got)
	}
}

// The runtime loads the new version first; the record is stored only once it has said yes. A restart between the two
// leaves the store on the version the caller was last told yes to, and a replay returns the runtime to it.
func TestCreateFunction_TheRecordIsStoredOnlyAfterTheRuntimeAccepted(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	router := functionCreateRouter(h)
	var seen []string
	runtime.onDeploy = func() {
		fn, _ := h.store.Get("proj_p1", "hello")
		if fn == nil {
			seen = append(seen, "")
			return
		}
		seen = append(seen, fn.Files[0].Content)
	}
	if w := deployFunction(router, "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("first deploy: %d %s", w.Code, w.Body.String())
	}
	if w := deployFunction(router, "export default () => new Response('v2')"); w.Code != http.StatusCreated {
		t.Fatalf("second deploy: %d %s", w.Code, w.Body.String())
	}
	if len(seen) != 2 || seen[0] != "" || !strings.Contains(seen[1], "v1") {
		t.Errorf("while the runtime was loading, the store held %q: want nothing, then v1", seen)
	}
	fn, _ := h.store.Get("proj_p1", "hello")
	if fn == nil || !strings.Contains(fn.Files[0].Content, "v2") {
		t.Errorf("after the yes the store does not hold v2: %+v", fn)
	}
}

type saveFailingStore struct {
	edgefn.Store
	fail atomic.Bool
}

func (s *saveFailingStore) Save(fn *edgefn.Function) error {
	if s.fail.Load() {
		return errors.New("platform store unavailable")
	}
	return s.Store.Save(fn)
}

// If the record cannot be stored after the runtime said yes, the caller is told no, and the runtime is put back on
// the version the store holds, so the two never disagree about what is live.
func TestCreateFunction_AStoreFailureAfterTheYesPutsTheRuntimeBack(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	router := functionCreateRouter(h)
	if w := deployFunction(router, "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("first deploy: %d", w.Code)
	}
	failing := &saveFailingStore{Store: h.store}
	h.store = failing
	failing.fail.Store(true)
	if w := deployFunction(router, "export default () => new Response('v2')"); w.Code < 500 {
		t.Fatalf("a record that could not be stored was answered %d", w.Code)
	}
	if got := runtime.last(); !strings.Contains(got, "v1") {
		t.Errorf("the runtime was left on %q after the store refused v2", got)
	}
}

// A deploy that fails in a way that does not say "refused" may still have been accepted (the answer was lost, or the
// caller went away). The caller is told no, so the runtime must go back to the stored version, holding the turn.
func TestCreateFunction_AnUnknownOutcomePutsTheRuntimeBack(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	router := functionCreateRouter(h)
	if w := deployFunction(router, "export default () => new Response('v1')"); w.Code != http.StatusCreated {
		t.Fatalf("first deploy: %d", w.Code)
	}
	runtime.lostAnswer = "lost-answer"
	if w := deployFunction(router, "export default () => new Response('lost-answer')"); w.Code < 500 {
		t.Fatalf("a lost answer was reported as %d", w.Code)
	}
	if got := runtime.last(); !strings.Contains(got, "v1") {
		t.Errorf("the runtime serves %q though the caller was told no", got)
	}
	if fn, _ := h.store.Get("proj_p1", "hello"); fn == nil || strings.Contains(fn.Files[0].Content, "lost-answer") {
		t.Errorf("the store moved: %+v", fn)
	}
}

// A plain refusal changed nothing in the runtime, so nothing is sent to put back.
func TestCreateFunction_ARefusalSendsNothingToTheRuntimeAfterwards(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	router := functionCreateRouter(h)
	deployFunction(router, "export default () => new Response('v1')")
	before := runtime.count()
	go func() { <-runtime.arrived; close(runtime.release) }()
	if w := deployFunction(router, "export default () => new Response('slow-fail')"); w.Code != http.StatusBadRequest {
		t.Fatalf("refusal answered %d", w.Code)
	}
	if runtime.count() != before {
		t.Errorf("the runtime was sent %d more deploys after a refusal", runtime.count()-before)
	}
}

// A caller who goes away after the work began changes nothing: the deploy, the save and the schedule finish on the
// turn's context, and the new version is the one both the store and the runtime hold.
func TestCreateFunction_ACallerGoneMidDeployStillFinishesTheDeploy(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	router := functionCreateRouter(h)
	deployFunction(router, "export default () => new Response('v1')")
	ctx, cancel := context.WithCancel(t.Context())
	runtime.afterAccept = func(code string) {
		if strings.Contains(code, "v2") {
			cancel()
		}
	}
	body := `{"id":"hello","name":"Hello","files":[{"path":"index.ts","content":"export default () => new Response('v2')"}]}`
	req := httptest.NewRequest("POST", "/api/projects/proj_p1/functions", strings.NewReader(body)).WithContext(ctx)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("the deploy of a caller who went away answered %d %s", w.Code, w.Body.String())
	}
	if got := runtime.last(); !strings.Contains(got, "v2") {
		t.Errorf("the runtime serves %q", got)
	}
	if fn, _ := h.store.Get("proj_p1", "hello"); fn == nil || !strings.Contains(fn.Files[0].Content, "v2") {
		t.Errorf("the store does not hold v2: %+v", fn)
	}
}

type lostAnswerStore struct {
	edgefn.Store
	saved bool // the write lands, the answer is an error
}

func (s *lostAnswerStore) Save(fn *edgefn.Function) error {
	if s.saved {
		if err := s.Store.Save(fn); err != nil {
			return err
		}
	}
	return errors.New("connection reset after the write")
}

// A save whose outcome is unknown is read back: if the new version is in the store the runtime keeps it, and if not the
// runtime is made to match what the store holds.
func TestCreateFunction_ASaveWithAnUnknownOutcomeIsReadBack(t *testing.T) {
	t.Run("the write landed", func(t *testing.T) { expectSaveReadBack(t, true, "v2", http.StatusCreated) })
	t.Run("the write did not land", func(t *testing.T) { expectSaveReadBack(t, false, "v1", http.StatusInternalServerError) })
}

// A deploy that changes only what is not in the files (here the schedule) is not read as landed when the save really
// failed: the caller is told no and nothing of it is kept.
func TestCreateFunction_AScheduleOnlyChangeWhoseSaveFailedIsNotReadAsLanded(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	router := functionCreateRouter(h)
	code := "export default () => new Response('v1')"
	if w := deployFunction(router, code); w.Code != http.StatusCreated {
		t.Fatalf("first deploy: %d", w.Code)
	}
	h.store = &lostAnswerStore{Store: h.store, saved: false}
	body := `{"id":"hello","name":"Hello","description":"now scheduled","files":[{"path":"index.ts","content":"` + code + `"}]}`
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("POST", "/api/projects/proj_p1/functions", strings.NewReader(body)))
	if w.Code < 500 {
		t.Errorf("a save that failed was answered %d", w.Code)
	}
	if stored, _ := h.store.Get("proj_p1", "hello"); stored == nil || stored.Description == "now scheduled" {
		t.Errorf("the change was kept: %+v", stored)
	}
}

func expectSaveReadBack(t *testing.T, landed bool, want string, wantCode int) {
	t.Helper()
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	router := functionCreateRouter(h)
	deployFunction(router, "export default () => new Response('v1')")
	h.store = &lostAnswerStore{Store: h.store, saved: landed}
	w := deployFunction(router, "export default () => new Response('v2')")
	stored, _ := h.store.Get("proj_p1", "hello")
	if got := runtime.last(); !strings.Contains(got, want) {
		t.Errorf("the runtime serves %q, want %s", got, want)
	}
	if !strings.Contains(stored.Files[0].Content, want) {
		t.Errorf("the store holds %q, want %s", stored.Files[0].Content, want)
	}
	if w.Code != wantCode {
		t.Errorf("answered %d, want %d", w.Code, wantCode)
	}
}

// Putting the runtime back holds the turn, so it is bounded: a runtime that hangs cannot hold a function forever.
func TestRestoreRuntime_IsBoundedByADeadline(t *testing.T) {
	hang := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-hang }))
	defer srv.Close()
	defer close(hang)
	h, _ := newFunctionHandlerFor(t, srv.URL)
	defer func(old time.Duration) { turnRestore = old }(turnRestore)
	turnRestore = 300 * time.Millisecond
	client, _ := h.runtimeClientFor(t.Context(), "proj_p1")
	previous := &edgefn.Function{ProjectID: "proj_p1", ID: "hello", Files: []edgefn.File{{Path: "index.ts", Content: "export default () => new Response('v1')"}}}
	start := time.Now()
	h.restoreRuntime(t.Context(), client, "proj_p1", "hello", previous)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("restoring waited %v on a hung runtime", took)
	}
}

func (o *orderedRuntime) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.taken)
}
