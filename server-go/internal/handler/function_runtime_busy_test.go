package handler

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
)

// EXC-1298: a runtime with no free worker refuses a call before running it. The caller must be told that, and
// that they may try again, never that the platform failed.

// busyFixture is a deployed function whose runtime answers every invoke with answer.
func busyFixture(t *testing.T, answer http.HandlerFunc) (restartFixture, *atomic.Int32) {
	t.Helper()
	f := setupRestartHandler(t)
	received := &atomic.Int32{}
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, testInvokePath) {
			f.runtime.serve(w, r)
			return
		}
		received.Add(1)
		answer(w, r)
	}))
	t.Cleanup(runtime.Close)
	f.handler.SetRuntimeURLFn(func(string) string { return runtime.URL })
	if w := doJSON(f.router, http.MethodPost, testRestartBase+"/", restartFnBody("hello")); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d %s", w.Code, w.Body.String())
	}
	return f, received
}

func refuseBusy(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", "1")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `{"error":"runtime busy: too many requests waiting for a worker, try again"}`)
}

func TestInvoke_ABusyRuntimeIsA503TheCallerMayRetry(t *testing.T) {
	f, received := busyFixture(t, refuseBusy)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	w := doJSON(f.router, http.MethodPost, testRestartBase+"/hello/invoke", map[string]any{})

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d %s, want 503", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1", got)
	}
	if !strings.Contains(w.Body.String(), msgRuntimeBusy) {
		t.Errorf("body = %s", w.Body.String())
	}
	if w.Header().Get(custommw.FunctionResponseHeader) != "" {
		t.Error("the platform's refusal is marked as the function's own answer")
	}
	if got := received.Load(); got != 1 {
		t.Errorf("the runtime received %d calls for 1 made", got)
	}
	// A burst must not turn into one cluster read per refused call.
	if strings.Contains(logged.String(), "runtime pods:") {
		t.Errorf("a busy refusal read the pods:\n%s", logged.String())
	}
}

// The function's own 503 is its answer: status, body and headers stay what it wrote.
func TestInvoke_AFunctionsOwn503StaysItsOwn(t *testing.T) {
	f, _ := busyFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"status":503,"headers":{"Retry-After":"30"},"body":"my upstream is down"}`)
	})

	w := doJSON(f.router, http.MethodPost, testRestartBase+"/hello/invoke", map[string]any{})

	if w.Code != http.StatusServiceUnavailable || w.Body.String() != "my upstream is down" {
		t.Fatalf("answer = %d %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Retry-After"); got != "30" {
		t.Errorf("Retry-After = %q, want the function's 30", got)
	}
	if w.Header().Get(custommw.FunctionResponseHeader) != "1" {
		t.Error("the function's answer is not marked as its own")
	}
}

// A scheduled call that was refused fails, so the worker's retry policy runs it later; it is not sent twice here.
func TestScheduledCall_ABusyRuntimeIsAFailureThatSaysSo(t *testing.T) {
	f, received := busyFixture(t, refuseBusy)

	err := f.handler.SchedulerInvoker().Invoke(t.Context(), testRestartProject, "hello", "default", nil)

	if !errors.Is(err, edgefn.ErrRuntimeBusy) {
		t.Fatalf("err = %v, want ErrRuntimeBusy", err)
	}
	if got := received.Load(); got != 1 {
		t.Errorf("the runtime received %d calls for 1 made", got)
	}
}

// Every route that runs a function answers the same: the public, http, internal and studio ones.
func TestEveryInvokeRoute_ABusyRuntimeIsA503(t *testing.T) {
	f, received := busyFixture(t, refuseBusy)
	router := openInvokeRouter(t, f)

	for _, path := range invokeRoutePaths {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		req.Header.Set(runtimeTokenHeader, edgefn.DeriveRuntimeSecret(f.handler.runtimeSecret, testRestartProject))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" ||
			!strings.Contains(w.Body.String(), msgRuntimeBusy) {
			t.Errorf("%s = %d %q %s", path, w.Code, w.Header().Get("Retry-After"), w.Body.String())
		}
	}
	if got := received.Load(); got != 3 {
		t.Errorf("the runtime received %d calls for 3 made", got)
	}
}

var invokeRoutePaths = []string{
	"/functions/v1/" + testRestartProject + "/hello",
	"/functions/v1/" + testRestartProject + "/http/hello",
	"/internal/invoke/" + testRestartProject + "/hello",
}

// openInvokeRouter serves the deployed "hello" on the routes that need no Studio sign-in.
func openInvokeRouter(t *testing.T, f restartFixture) chi.Router {
	t.Helper()
	fn, err := f.handler.store.Get(testRestartProject, "hello")
	if err != nil || fn == nil {
		t.Fatalf("read the function: %v", err)
	}
	// The file store hands out the record itself; saving would read the kind off the code again.
	open := false
	fn.VerifyJwt, fn.Kind = &open, "httpAction"
	router := chi.NewRouter()
	router.Post("/functions/v1/{projectId}/{fnId}", f.handler.PublicInvoke)
	router.Post("/functions/v1/{projectId}/http/*", f.handler.PublicHttpInvoke)
	router.Post("/internal/invoke/{projectId}/{fnId}", f.handler.InternalInvoke)
	return router
}
